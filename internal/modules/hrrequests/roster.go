package hrrequests

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/modules/authz"
	"github.com/smorareqs/argos-service/internal/modules/employees"
)

// MaxRosterDays es el rango maximo del cuadro de turnos.
const MaxRosterDays = 62

// Absence es una ausencia aprobada en un dia del cuadro.
type Absence struct {
	RequestID uuid.UUID `json:"request_id" format:"uuid"`
	Type      string    `json:"type" enum:"vacation,leave"`
	Reason    *string   `json:"reason" nullable:"true" enum:"medical,igss,personal,bereavement,marriage,birth,court,study,other"`
	StartTime *string   `json:"start_time" nullable:"true" doc:"Permiso por horas."`
	EndTime   *string   `json:"end_time" nullable:"true"`
}

// RosterDay es el turno de una persona en un dia.
type RosterDay struct {
	Date    string           `json:"date" format:"date"`
	Shift   *employees.Shift `json:"shift" doc:"null = no trabaja ese dia (ver kind)."`
	Kind    string           `json:"kind" enum:"shift,rest,leave,holiday" doc:"shift trabaja; rest descanso; leave permiso y holiday asueto (estos dos, solo si se armaron a mano)."`
	Note    *string          `json:"note" nullable:"true" doc:"Nota de la celda armada a mano (\"repone 3 horas\")."`
	Source  string           `json:"source" enum:"weekly,rotation,plan,swap" doc:"plan = armado a mano en el cuadro."`
	Absence *Absence         `json:"absence" doc:"null = sin ausencia aprobada."`
}

// RosterPerson es una fila del cuadro.
type RosterPerson struct {
	EmployeeID uuid.UUID   `json:"employee_id" format:"uuid"`
	UserID     uuid.UUID   `json:"user_id" format:"uuid"`
	FullName   string      `json:"full_name"`
	Position   string      `json:"position"`
	Area       string      `json:"area" enum:"housekeeping,maintenance,front_desk,security,admin,other"`
	Mode       string      `json:"mode" enum:"weekly,rotating"`
	CanPlan    bool        `json:"can_plan" doc:"Quien pide puede armar sus dias (hr.schedules.manage, o hr.schedules.team de su area)."`
	Days       []RosterDay `json:"days"`
}

// Roster es el cuadro de turnos.
type Roster struct {
	From   string         `json:"from" format:"date"`
	To     string         `json:"to" format:"date"`
	Today  string         `json:"today" format:"date"`
	People []RosterPerson `json:"people"`
}

// Coworker es un compañero con su turno de un dia (para pedir un cambio).
type Coworker struct {
	EmployeeID uuid.UUID        `json:"employee_id" format:"uuid"`
	FullName   string           `json:"full_name"`
	Position   string           `json:"position"`
	Shift      *employees.Shift `json:"shift" doc:"null = descansa o esta ausente todo el dia."`
}

func parseRange(from, to string) (time.Time, time.Time, error) {
	a, err := time.Parse(time.DateOnly, from)
	if err != nil {
		return a, a, ErrRosterDate.WithField("query.from")
	}
	b, err := time.Parse(time.DateOnly, to)
	if err != nil || b.Before(a) {
		return a, b, ErrRosterDate.WithField("query.to")
	}
	if b.Sub(a) >= MaxRosterDays*24*time.Hour {
		return a, b, ErrRosterRange.WithField("query.to")
	}
	return a, b, nil
}

// Roster arma el cuadro de turnos: todos con hr.schedules.manage o
// hr.requests.manage; su area (o todas, si es de administracion) con
// hr.requests.team o hr.schedules.team. area filtra.
func (s *Service) Roster(ctx context.Context, actor authz.Actor, from, to, area string) (Roster, error) {
	start, end, err := parseRange(from, to)
	if err != nil {
		return Roster{}, err
	}
	return database.InTxValue(ctx, s.db, func(q database.Querier) (Roster, error) {
		sc, err := s.scopeOf(ctx, q, actor)
		if err != nil {
			return Roster{}, err
		}
		areas := sc.areas
		for _, a := range sc.planAreas {
			if !slices.Contains(areas, a) {
				areas = append(areas, a)
			}
		}
		if sc.all || actor.Permissions[authz.HRSchedulesManage] {
			areas = employees.Areas
		}
		if area != "" {
			if !slices.Contains(areas, area) {
				areas = []string{}
			} else {
				areas = []string{area}
			}
		}
		people, err := rosterPeople(ctx, q, `e.area = ANY($3::text[])`, start, end, areas)
		if err != nil {
			return Roster{}, err
		}
		sc.markPlannable(people)
		return fill(ctx, q, people, start, end, sc.today)
	})
}

// RosterMe son los turnos del propio colaborador (app). Sin fechas, cuatro
// semanas desde hoy.
func (s *Service) RosterMe(ctx context.Context, actor authz.Actor, from, to string) (Roster, error) {
	return database.InTxValue(ctx, s.db, func(q database.Querier) (Roster, error) {
		today, err := s.today(ctx, q)
		if err != nil {
			return Roster{}, err
		}
		if from == "" {
			from = today
		}
		if to == "" {
			t, err := time.Parse(time.DateOnly, from)
			if err != nil {
				return Roster{}, ErrRosterDate.WithField("query.from")
			}
			to = t.AddDate(0, 0, 27).Format(time.DateOnly)
		}
		start, end, err := parseRange(from, to)
		if err != nil {
			return Roster{}, err
		}
		people, err := rosterPeople(ctx, q, `e.user_id = $3`, start, end, actor.UserID)
		if err != nil {
			return Roster{}, err
		}
		if len(people) == 0 {
			return Roster{}, ErrNotEmployee
		}
		return fill(ctx, q, people, start, end, today)
	})
}

// Coworkers son los compañeros de area con su turno de ese dia (para elegir
// con quien cambiar).
func (s *Service) Coworkers(ctx context.Context, actor authz.Actor, date string) ([]Coworker, error) {
	day, _, err := parseRange(date, date)
	if err != nil {
		return nil, ErrRosterDate.WithField("query.date")
	}
	return database.InTxValue(ctx, s.db, func(q database.Querier) ([]Coworker, error) {
		sc, err := s.scopeOf(ctx, q, actor)
		if err != nil {
			return nil, err
		}
		if sc.employee == nil {
			return nil, ErrNotEmployee
		}
		people, err := rosterPeople(ctx, q, `e.area = $3 AND e.id <> $4`, day, day, sc.area, *sc.employee)
		if err != nil {
			return nil, err
		}
		r, err := fill(ctx, q, people, day, day, sc.today)
		if err != nil {
			return nil, err
		}
		out := make([]Coworker, 0, len(r.People))
		for _, p := range r.People {
			d := p.Days[0]
			if d.Absence != nil && d.Absence.StartTime == nil {
				d.Shift = nil
			}
			out = append(out, Coworker{EmployeeID: p.EmployeeID, FullName: p.FullName, Position: p.Position, Shift: d.Shift})
		}
		return out, nil
	})
}

// rosterPeople lista los colaboradores activos en el rango ($1, $2) que
// cumplen where (desde $3).
func rosterPeople(ctx context.Context, q database.Querier, where string, from, to time.Time, args ...any) ([]RosterPerson, error) {
	rows, err := q.Query(ctx, `
		SELECT e.id, e.user_id, u.full_name, e.position, e.area
		FROM employees e JOIN shared.users u ON u.id = e.user_id
		WHERE e.hire_date <= $2 AND (e.termination_date IS NULL OR e.termination_date >= $1) AND `+where+`
		ORDER BY e.area, u.full_name`, append([]any{from, to}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RosterPerson{}
	for rows.Next() {
		var p RosterPerson
		if err := rows.Scan(&p.EmployeeID, &p.UserID, &p.FullName, &p.Position, &p.Area); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// fill pone a cada persona sus turnos base, los cambios de turno aprobados y
// las ausencias aprobadas.
func fill(ctx context.Context, q database.Querier, people []RosterPerson, from, to time.Time, today string) (Roster, error) {
	out := Roster{From: from.Format(time.DateOnly), To: to.Format(time.DateOnly), Today: today, People: people}
	if len(people) == 0 {
		return out, nil
	}
	ids := make([]uuid.UUID, len(people))
	index := map[uuid.UUID]int{}
	for i, p := range people {
		ids[i], index[p.EmployeeID] = p.EmployeeID, i
	}
	base, err := employees.BaseShifts(ctx, q, ids, from, to)
	if err != nil {
		return out, err
	}
	days := map[uuid.UUID]map[string]*RosterDay{}
	for i := range people {
		p := &people[i]
		ps := base[p.EmployeeID]
		p.Mode = ps.Mode
		source := map[string]string{"weekly": "weekly", "rotating": "rotation"}[ps.Mode]
		p.Days = make([]RosterDay, 0, int(to.Sub(from).Hours()/24)+1)
		for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
			key := d.Format(time.DateOnly)
			day := RosterDay{Date: key, Shift: ps.Days[key], Kind: kindOf(ps.Days[key]), Source: source}
			if plan, ok := ps.Plan[key]; ok {
				day.Kind, day.Note, day.Source = plan.Kind, plan.Note, "plan"
			}
			p.Days = append(p.Days, day)
		}
		days[p.EmployeeID] = map[string]*RosterDay{}
		for j := range p.Days {
			days[p.EmployeeID][p.Days[j].Date] = &p.Days[j]
		}
	}
	if err := applySwaps(ctx, q, days, from, to); err != nil {
		return out, err
	}
	return out, applyAbsences(ctx, q, days, ids, from, to)
}

// DaysOf son los turnos de un colaborador entre dos dias (inclusive) con sus
// cambios de turno y ausencias aprobadas. defined dice si tiene algun horario
// (semanal, rotacion o un dia armado o cambiado en el rango).
func DaysOf(ctx context.Context, q database.Querier, employeeID uuid.UUID, from, to time.Time) (days []RosterDay, defined bool, err error) {
	r, err := fill(ctx, q, []RosterPerson{{EmployeeID: employeeID}}, from, to, "")
	if err != nil {
		return nil, false, err
	}
	base, err := employees.BaseShifts(ctx, q, []uuid.UUID{employeeID}, from, to)
	if err != nil {
		return nil, false, err
	}
	days = r.People[0].Days
	defined = base[employeeID].Defined || slices.ContainsFunc(days, func(d RosterDay) bool { return d.Source == "plan" || d.Source == "swap" })
	return days, defined, nil
}

type swap struct {
	a, b       uuid.UUID
	give, take time.Time
}

// applySwaps: en un cambio aprobado, el compañero cubre el turno que da el
// colaborador y el colaborador el del compañero. Primero se quitan los turnos
// cedidos y despues se ponen los tomados (asi un cambio del mismo dia queda
// cruzado).
func applySwaps(ctx context.Context, q database.Querier, days map[uuid.UUID]map[string]*RosterDay, from, to time.Time) error {
	rows, err := q.Query(ctx, `
		SELECT employee_id, peer_employee_id, starts_on, peer_date FROM employee_requests
		WHERE type = 'shift_swap' AND status = 'approved'
		  AND (starts_on BETWEEN $1 AND $2 OR peer_date BETWEEN $1 AND $2)
		ORDER BY decided_at`, from, to)
	if err != nil {
		return err
	}
	var list []swap
	for rows.Next() {
		var sw swap
		if err := rows.Scan(&sw.a, &sw.b, &sw.give, &sw.take); err != nil {
			rows.Close()
			return err
		}
		list = append(list, sw)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	set := func(emp uuid.UUID, d time.Time, sh *employees.Shift) {
		if day, ok := days[emp][d.Format(time.DateOnly)]; ok {
			day.Shift, day.Kind, day.Note, day.Source = sh, kindOf(sh), nil, "swap"
		}
	}
	for _, sw := range list {
		a, err := employees.BaseShifts(ctx, q, []uuid.UUID{sw.a}, sw.give, sw.give)
		if err != nil {
			return err
		}
		b, err := employees.BaseShifts(ctx, q, []uuid.UUID{sw.b}, sw.take, sw.take)
		if err != nil {
			return err
		}
		given, taken := a[sw.a].Days[sw.give.Format(time.DateOnly)], b[sw.b].Days[sw.take.Format(time.DateOnly)]
		set(sw.a, sw.give, nil)
		set(sw.b, sw.take, nil)
		set(sw.b, sw.give, given)
		set(sw.a, sw.take, taken)
	}
	return nil
}

func applyAbsences(ctx context.Context, q database.Querier, days map[uuid.UUID]map[string]*RosterDay, ids []uuid.UUID, from, to time.Time) error {
	rows, err := q.Query(ctx, `
		SELECT id, employee_id, type, leave_reason, starts_on, ends_on, to_char(start_time, 'HH24:MI'), to_char(end_time, 'HH24:MI')
		FROM employee_requests
		WHERE type IN ('vacation', 'leave') AND status = 'approved' AND employee_id = ANY($1)
		  AND starts_on <= $3 AND ends_on >= $2`, ids, from, to)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			a        Absence
			emp      uuid.UUID
			start, e time.Time
		)
		if err := rows.Scan(&a.RequestID, &emp, &a.Type, &a.Reason, &start, &e, &a.StartTime, &a.EndTime); err != nil {
			return err
		}
		for d := start; !d.After(e); d = d.AddDate(0, 0, 1) {
			if day, ok := days[emp][d.Format(time.DateOnly)]; ok {
				abs := a
				day.Absence = &abs
			}
		}
	}
	return rows.Err()
}

// kindOf es la clase de un dia sin armar: trabaja o descansa.
func kindOf(sh *employees.Shift) string {
	if sh == nil {
		return employees.DayRest
	}
	return employees.DayShift
}
