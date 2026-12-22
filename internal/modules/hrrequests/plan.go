package hrrequests

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/smorareqs/argos-service/internal/core/apperr"
	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/core/events"
	"github.com/smorareqs/argos-service/internal/modules/audit"
	"github.com/smorareqs/argos-service/internal/modules/authz"
	"github.com/smorareqs/argos-service/internal/modules/employees"
)

// Cuadro armado dia por dia (fase07.md §4.7). El cliente arma cada semana en
// una hoja: una fila por colaborador y en cada dia un valor de su
// nomenclatura (dia completo, media jornada, oficina, garita, descanso,
// permiso, asueto...), a veces con otro horario o una nota. Aqui cada celda es
// una fila de roster_entries que manda sobre la rotacion o el horario semanal.

// EventRosterPlanned: alguien armo o cambio dias del cuadro (tambien al copiar
// una semana). Data es RosterPlannedEvent; B avisa en la app ("Tu horario de
// la semana cambio") y refresca Mis turnos.
const EventRosterPlanned = "roster.planned"

// RosterPlannedEvent es el Data de roster.planned.
type RosterPlannedEvent struct {
	From             string      // primer dia que cambio
	To               string      // ultimo dia que cambio
	EmployeeIDs      []uuid.UUID // fichas con dias cambiados
	RecipientUserIDs []uuid.UUID // sus usuarios, menos quien armo
}

// MaxPlanDays es cuantas celdas se mandan en una sola llamada.
const MaxPlanDays = 500

// PlanDay es una celda del cuadro.
type PlanDay struct {
	_               struct{}   `additionalProperties:"true"`
	EmployeeID      uuid.UUID  `json:"employee_id" format:"uuid"`
	Date            string     `json:"date" format:"date"`
	Kind            string     `json:"kind" enum:"shift,rest,leave,holiday,clear" doc:"shift trabaja; rest descanso; leave permiso; holiday asueto; clear quita lo armado y vuelve a su rotacion u horario semanal."`
	ShiftTemplateID *uuid.UUID `json:"shift_template_id,omitempty" format:"uuid" doc:"Turno de la leyenda (solo en shift)."`
	StartsAt        *string    `json:"starts_at,omitempty" pattern:"^([01][0-9]|2[0-3]):[0-5][0-9]$" doc:"Otro horario ese dia, HH:MM (solo en shift, junto con ends_at). Sin turno de la leyenda, es obligatorio."`
	EndsAt          *string    `json:"ends_at,omitempty" pattern:"^([01][0-9]|2[0-3]):[0-5][0-9]$" doc:"Menor o igual que la entrada = termina al dia siguiente."`
	Note            *string    `json:"note,omitempty" maxLength:"120" doc:"Nota corta de la celda (\"repone 3 horas\")."`
}

// PlanInput es el cuerpo de POST /roster/plan.
type PlanInput struct {
	_    struct{}  `additionalProperties:"true"`
	Days []PlanDay `json:"days" minItems:"1" maxItems:"500" doc:"Celdas que cambian (si se repite persona y dia, vale la ultima)."`
}

// CopyWeekInput es el cuerpo de POST /roster/plan/copy.
type CopyWeekInput struct {
	_    struct{} `additionalProperties:"true"`
	From string   `json:"from" format:"date" doc:"Primer dia de la semana que se copia (normalmente lunes)."`
	To   string   `json:"to" format:"date" doc:"Primer dia de la semana destino."`
	Area string   `json:"area,omitempty" enum:"housekeeping,maintenance,front_desk,security,admin,other" doc:"Solo esta area; sin ella, todas las que arma quien pide."`
}

// Errores del cuadro armado.
var (
	ErrPlanEmpty    = apperr.New(apperr.KindValidation, "Manda de 1 a 500 días.")
	ErrPlanKind     = apperr.New(apperr.KindValidation, "Descanso, permiso y asueto no llevan turno ni horario.")
	ErrPlanShift    = apperr.New(apperr.KindValidation, "Elige un turno de la leyenda o escribe el horario.")
	ErrPlanTimes    = apperr.New(apperr.KindValidation, "Indica la entrada y la salida (HH:MM).")
	ErrPlanTemplate = apperr.New(apperr.KindValidation, "Ese turno no existe o está apagado.")
	ErrPlanNote     = apperr.New(apperr.KindValidation, "La nota lleva hasta 120 caracteres.")
	ErrPlanHired    = apperr.New(apperr.KindValidation, "Ese día la persona no trabaja en la empresa.")
	ErrCopySame     = apperr.New(apperr.KindValidation, "Elige otra semana: es la misma que copias.")
	ErrCopyEmpty    = apperr.New(apperr.KindValidation, "La semana que quieres copiar no tiene nada armado.")
)

type cell struct {
	emp          uuid.UUID
	date         time.Time
	kind         string
	template     *uuid.UUID
	starts, ends *string
	note         *string
	index        int // posicion en el cuerpo, para el campo del error
}

func (c cell) field(name string) string {
	return fmt.Sprintf("body.days[%d].%s", c.index, name)
}

// parseCells valida cada celda sin ir a la base y deja la ultima de cada
// persona y dia.
func parseCells(days []PlanDay) ([]cell, time.Time, time.Time, error) {
	var lo, hi time.Time
	seen := map[string]int{}
	out := []cell{}
	for i, d := range days {
		c := cell{emp: d.EmployeeID, kind: d.Kind, index: i}
		date, err := time.Parse(time.DateOnly, d.Date)
		if err != nil {
			return nil, lo, hi, ErrRosterDate.WithField(c.field("date"))
		}
		c.date = date
		if c.kind != "clear" {
			if err := c.parseShift(d); err != nil {
				return nil, lo, hi, err
			}
		}
		if lo.IsZero() || date.Before(lo) {
			lo = date
		}
		if date.After(hi) {
			hi = date
		}
		key := d.EmployeeID.String() + d.Date
		if j, ok := seen[key]; ok {
			out[j] = c
			continue
		}
		seen[key] = len(out)
		out = append(out, c)
	}
	if hi.Sub(lo) >= MaxRosterDays*24*time.Hour {
		return nil, lo, hi, ErrRosterRange.WithField("body.days")
	}
	return out, lo, hi, nil
}

func (c *cell) parseShift(d PlanDay) error {
	if d.Note != nil {
		n := strings.Join(strings.Fields(*d.Note), " ")
		if utf8.RuneCountInString(n) > 120 {
			return ErrPlanNote.WithField(c.field("note"))
		}
		if n != "" {
			c.note = &n
		}
	}
	timed := d.StartsAt != nil || d.EndsAt != nil
	if c.kind != employees.DayShift {
		if d.ShiftTemplateID != nil || timed {
			return ErrPlanKind.WithField(c.field("kind"))
		}
		return nil
	}
	if timed {
		for name, v := range map[string]*string{"starts_at": d.StartsAt, "ends_at": d.EndsAt} {
			if v == nil {
				return ErrPlanTimes.WithField(c.field(name))
			}
			if _, err := time.Parse("15:04", *v); err != nil {
				return ErrPlanTimes.WithField(c.field(name))
			}
		}
		c.starts, c.ends = d.StartsAt, d.EndsAt
	}
	if d.ShiftTemplateID == nil && !timed {
		return ErrPlanShift.WithField(c.field("shift_template_id"))
	}
	c.template = d.ShiftTemplateID
	return nil
}

type planned struct {
	area       string
	userID     uuid.UUID
	hired      time.Time
	terminated *time.Time
}

// plannable carga las fichas de las celdas y revisa que el actor las arme:
// fuera de su alcance, 404 (igual que una persona que no existe).
func plannable(ctx context.Context, q database.Querier, sc scope, ids []uuid.UUID) (map[uuid.UUID]planned, error) {
	rows, err := q.Query(ctx, `SELECT id, area, user_id, hire_date, termination_date FROM employees WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]planned{}
	for rows.Next() {
		var (
			id uuid.UUID
			p  planned
		)
		if err := rows.Scan(&id, &p.area, &p.userID, &p.hired, &p.terminated); err != nil {
			return nil, err
		}
		if slices.Contains(sc.planAreas, p.area) {
			out[id] = p
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, id := range ids {
		if _, ok := out[id]; !ok {
			return nil, ErrPersonNotFound
		}
	}
	return out, nil
}

func (p planned) worksOn(d time.Time) bool {
	return !d.Before(p.hired) && (p.terminated == nil || !d.After(*p.terminated))
}

// Plan arma o cambia dias del cuadro y devuelve el cuadro de las personas
// tocadas entre el primer y el ultimo dia que cambio.
func (s *Service) Plan(ctx context.Context, actor authz.Actor, in PlanInput) (Roster, error) {
	if len(in.Days) == 0 || len(in.Days) > MaxPlanDays {
		return Roster{}, ErrPlanEmpty.WithField("body.days")
	}
	cells, lo, hi, err := parseCells(in.Days)
	if err != nil {
		return Roster{}, err
	}
	return database.InTxValue(ctx, s.db, func(q database.Querier) (Roster, error) {
		sc, err := s.scopeOf(ctx, q, actor)
		if err != nil {
			return Roster{}, err
		}
		ids := []uuid.UUID{}
		templates := []uuid.UUID{}
		for _, c := range cells {
			if !slices.Contains(ids, c.emp) {
				ids = append(ids, c.emp)
			}
			if c.template != nil && !slices.Contains(templates, *c.template) {
				templates = append(templates, *c.template)
			}
		}
		people, err := plannable(ctx, q, sc, ids)
		if err != nil {
			return Roster{}, err
		}
		active, err := activeTemplates(ctx, q, templates)
		if err != nil {
			return Roster{}, err
		}
		for _, c := range cells {
			if !people[c.emp].worksOn(c.date) {
				return Roster{}, ErrPlanHired.WithField(c.field("date"))
			}
			if c.template != nil && !active[*c.template] {
				return Roster{}, ErrPlanTemplate.WithField(c.field("shift_template_id"))
			}
		}
		if err := writeCells(ctx, q, actor, cells); err != nil {
			return Roster{}, err
		}
		if err := s.recordPlan(ctx, q, actor, "roster.planned", people, ids, lo, hi, map[string]any{"days": len(cells)}); err != nil {
			return Roster{}, err
		}
		rows, err := rosterPeople(ctx, q, `e.id = ANY($3)`, lo, hi, ids)
		if err != nil {
			return Roster{}, err
		}
		sc.markPlannable(rows)
		return s.fill(ctx, q, rows, lo, hi, sc.today)
	})
}

func activeTemplates(ctx context.Context, q database.Querier, ids []uuid.UUID) (map[uuid.UUID]bool, error) {
	out := map[uuid.UUID]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.Query(ctx, `SELECT id FROM shift_templates WHERE id = ANY($1) AND is_active`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// writeCells borra las celdas clear y guarda las demas (una sentencia cada una).
func writeCells(ctx context.Context, q database.Querier, actor authz.Actor, cells []cell) error {
	var (
		clearEmp, setEmp    []uuid.UUID
		clearDate, setDate  []time.Time
		kinds               []string
		templates           []*uuid.UUID
		starts, ends, notes []*string
	)
	for _, c := range cells {
		if c.kind == "clear" {
			clearEmp, clearDate = append(clearEmp, c.emp), append(clearDate, c.date)
			continue
		}
		setEmp, setDate, kinds = append(setEmp, c.emp), append(setDate, c.date), append(kinds, c.kind)
		templates, starts, ends, notes = append(templates, c.template), append(starts, c.starts), append(ends, c.ends), append(notes, c.note)
	}
	if len(clearEmp) > 0 {
		if _, err := q.Exec(ctx, `
			DELETE FROM roster_entries re USING unnest($1::uuid[], $2::date[]) AS x(e, d)
			WHERE re.employee_id = x.e AND re.date = x.d`, clearEmp, clearDate); err != nil {
			return err
		}
	}
	if len(setEmp) == 0 {
		return nil
	}
	_, err := q.Exec(ctx, `
		INSERT INTO roster_entries (employee_id, date, kind, shift_template_id, starts_at, ends_at, note, updated_by)
		SELECT e, d, k, t, s::time, f::time, n, $8
		FROM unnest($1::uuid[], $2::date[], $3::text[], $4::uuid[], $5::text[], $6::text[], $7::text[]) AS x(e, d, k, t, s, f, n)
		ON CONFLICT (employee_id, date) DO UPDATE SET kind = EXCLUDED.kind, shift_template_id = EXCLUDED.shift_template_id,
			starts_at = EXCLUDED.starts_at, ends_at = EXCLUDED.ends_at, note = EXCLUDED.note,
			updated_by = EXCLUDED.updated_by, updated_at = now()`,
		setEmp, setDate, kinds, templates, starts, ends, notes, actor.UserID)
	return err
}

// recordPlan deja el historial y avisa a las personas tocadas.
func (s *Service) recordPlan(ctx context.Context, q database.Querier, actor authz.Actor, action string, people map[uuid.UUID]planned,
	ids []uuid.UUID, lo, hi time.Time, extra map[string]any,
) error {
	after := map[string]any{"from": lo.Format(time.DateOnly), "to": hi.Format(time.DateOnly), "employees": len(ids)}
	for k, v := range extra {
		after[k] = v
	}
	if err := audit.Record(ctx, q, audit.Entry{Actor: &actor.UserID, Action: action, Entity: "roster", After: after}); err != nil {
		return err
	}
	to := []uuid.UUID{}
	for _, id := range ids {
		if u := people[id].userID; u != actor.UserID && !slices.Contains(to, u) {
			to = append(to, u)
		}
	}
	return s.bus.Publish(ctx, q, events.Event{
		Type: EventRosterPlanned, TenantID: actor.TenantID, ActorID: &actor.UserID,
		Data: RosterPlannedEvent{From: lo.Format(time.DateOnly), To: hi.Format(time.DateOnly), EmployeeIDs: ids, RecipientUserIDs: to},
	})
}

// CopyWeek copia lo armado en los siete dias desde From a los siete dias desde
// To, para las personas que arma quien pide (y del area, si viene). Lo que ya
// hubiera armado en la semana destino se reemplaza. Los permisos, los asuetos
// y las notas no se copian: son de ese dia; esos dias vuelven a su rotacion u
// horario semanal.
func (s *Service) CopyWeek(ctx context.Context, actor authz.Actor, in CopyWeekInput) (Roster, error) {
	from, err := time.Parse(time.DateOnly, in.From)
	if err != nil {
		return Roster{}, ErrRosterDate.WithField("body.from")
	}
	to, err := time.Parse(time.DateOnly, in.To)
	if err != nil {
		return Roster{}, ErrRosterDate.WithField("body.to")
	}
	if from.Equal(to) {
		return Roster{}, ErrCopySame.WithField("body.to")
	}
	offset := int(to.Sub(from).Hours() / 24)
	end := to.AddDate(0, 0, 6)
	return database.InTxValue(ctx, s.db, func(q database.Querier) (Roster, error) {
		sc, err := s.scopeOf(ctx, q, actor)
		if err != nil {
			return Roster{}, err
		}
		areas := sc.planAreas
		if in.Area != "" {
			areas = []string{}
			if slices.Contains(sc.planAreas, in.Area) {
				areas = []string{in.Area}
			}
		}
		rows, err := rosterPeople(ctx, q, `e.area = ANY($3::text[])`, to, end, areas)
		if err != nil {
			return Roster{}, err
		}
		ids := make([]uuid.UUID, len(rows))
		for i, p := range rows {
			ids[i] = p.EmployeeID
		}
		people, err := plannable(ctx, q, sc, ids)
		if err != nil {
			return Roster{}, err
		}
		var copied int
		if err := q.QueryRow(ctx, `
			SELECT count(*) FROM roster_entries
			WHERE employee_id = ANY($1) AND date BETWEEN $2 AND $3 AND kind IN ('shift', 'rest')`,
			ids, from, from.AddDate(0, 0, 6)).Scan(&copied); err != nil {
			return Roster{}, err
		}
		if copied == 0 {
			return Roster{}, ErrCopyEmpty.WithField("body.from")
		}
		if _, err := q.Exec(ctx, `DELETE FROM roster_entries WHERE employee_id = ANY($1) AND date BETWEEN $2 AND $3`, ids, to, end); err != nil {
			return Roster{}, err
		}
		if _, err := q.Exec(ctx, `
			INSERT INTO roster_entries (employee_id, date, kind, shift_template_id, starts_at, ends_at, updated_by)
			SELECT re.employee_id, re.date + $4::int, re.kind, re.shift_template_id, re.starts_at, re.ends_at, $5
			FROM roster_entries re
			JOIN employees e ON e.id = re.employee_id
			WHERE re.employee_id = ANY($1) AND re.date BETWEEN $2 AND $3 AND re.kind IN ('shift', 'rest')
			  AND e.hire_date <= re.date + $4::int AND (e.termination_date IS NULL OR e.termination_date >= re.date + $4::int)`,
			ids, from, from.AddDate(0, 0, 6), offset, actor.UserID); err != nil {
			return Roster{}, err
		}
		if err := s.recordPlan(ctx, q, actor, "roster.copied", people, ids, to, end, map[string]any{"source": from.Format(time.DateOnly)}); err != nil {
			return Roster{}, err
		}
		sc.markPlannable(rows)
		return s.fill(ctx, q, rows, to, end, sc.today)
	})
}
