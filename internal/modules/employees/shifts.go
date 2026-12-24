package employees

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/smorareqs/argos-service/internal/core/apperr"
	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/core/optional"
	"github.com/smorareqs/argos-service/internal/modules/audit"
	"github.com/smorareqs/argos-service/internal/modules/authz"
)

// Turnos y horario rotativo (fase07.md §4.3): el cliente trabaja con turnos
// que rotan (manana, tarde, noche; 24 x 48 en seguridad). Cada empresa define
// sus turnos y a cada colaborador se le puede poner un ciclo de N dias que se
// repite desde una fecha. Sin rotacion, vale su horario semanal.

// ShiftTemplate es un turno de la empresa.
type ShiftTemplate struct {
	ID              uuid.UUID `db:"id" json:"id" format:"uuid"`
	Name            string    `db:"name" json:"name"`
	Code            string    `db:"code" json:"code" doc:"Sigla corta para el cuadro (M, T, N, 24)."`
	StartsAt        string    `db:"starts_at" json:"starts_at" doc:"HH:MM."`
	EndsAt          string    `db:"ends_at" json:"ends_at" doc:"HH:MM; menor o igual que el inicio = cruza la medianoche."`
	Color           string    `db:"color" json:"color" enum:"sun,sky,night,teal,terracotta,sage,sand,aqua,olive,slate"`
	IsActive        bool      `db:"is_active" json:"is_active"`
	CrossesMidnight bool      `db:"crosses_midnight" json:"crosses_midnight"`
	Hours           float64   `db:"hours" json:"hours"`
	PeopleCount     int       `db:"people_count" json:"people_count" doc:"Colaboradores con este turno en su rotacion."`
}

// ShiftTemplateInput es el cuerpo de POST /shift-templates y PATCH.
type ShiftTemplateInput struct {
	_        struct{} `additionalProperties:"true"`
	Name     *string  `json:"name,omitempty" minLength:"2" maxLength:"48"`
	Code     *string  `json:"code,omitempty" minLength:"1" maxLength:"4"`
	StartsAt *string  `json:"starts_at,omitempty" pattern:"^([01][0-9]|2[0-3]):[0-5][0-9]$"`
	EndsAt   *string  `json:"ends_at,omitempty" pattern:"^([01][0-9]|2[0-3]):[0-5][0-9]$"`
	Color    *string  `json:"color,omitempty" enum:"sun,sky,night,teal,terracotta,sage,sand,aqua,olive,slate"`
	IsActive *bool    `json:"is_active,omitempty"`
}

// Rotation es el ciclo de turnos de un colaborador.
type Rotation struct {
	StartsOn  string                     `json:"starts_on" format:"date" doc:"Dia 1 del ciclo."`
	CycleDays int                        `json:"cycle_days"`
	Slots     []optional.Item[uuid.UUID] `json:"slots" doc:"Un turno por dia del ciclo; null = descanso."`
}

// RotationSet es el cuerpo de PUT /employees/{id}/rotation.
type RotationSet struct {
	_        struct{}                   `additionalProperties:"true"`
	StartsOn string                     `json:"starts_on" format:"date"`
	Slots    []optional.Item[uuid.UUID] `json:"slots" minItems:"1" maxItems:"56" doc:"El ciclo completo, un elemento por dia (null = descanso)."`
}

// Shift es el turno de una persona en un dia.
type Shift struct {
	TemplateID      *uuid.UUID `json:"template_id" format:"uuid" nullable:"true"`
	Label           string     `json:"label" i18n:"text"`
	Code            string     `json:"code"`
	Color           string     `json:"color"`
	StartsAt        string     `json:"starts_at"`
	EndsAt          string     `json:"ends_at"`
	CrossesMidnight bool       `json:"crosses_midnight"`
}

// PersonShifts son los turnos base (sin ausencias ni cambios) de una persona.
type PersonShifts struct {
	Mode    string             // weekly | rotating
	Defined bool               // tiene rotacion u horario semanal
	Days    map[string]*Shift  // AAAA-MM-DD -> turno (nil = no trabaja)
	Plan    map[string]DayPlan // AAAA-MM-DD -> lo armado a mano ese dia (fase07.md §4.7)
}

// DayPlan es lo que se armo a mano para una persona en un dia: manda sobre su
// rotacion o su horario semanal.
type DayPlan struct {
	Kind string  // shift | rest | leave | holiday
	Note *string // nota de la celda ("repone 3 horas")
}

// Clases de dia del cuadro armado (roster_entries.kind).
const (
	DayShift   = "shift"
	DayRest    = "rest"
	DayLeave   = "leave"
	DayHoliday = "holiday"
)

// Errores de turnos.
var (
	ErrShiftNotFound  = apperr.New(apperr.KindNotFound, "El turno no existe.")
	ErrShiftName      = apperr.New(apperr.KindValidation, "Ponle un nombre de 2 a 48 caracteres.")
	ErrShiftCode      = apperr.New(apperr.KindValidation, "La sigla usa de 1 a 4 letras o números.")
	ErrShiftCodeTaken = apperr.New(apperr.KindValidation, "Ya hay un turno con esa sigla.")
	ErrShiftTimes     = apperr.New(apperr.KindValidation, "Indica la hora de entrada y de salida (HH:MM).")
	ErrRotationSlots  = apperr.New(apperr.KindValidation, "El ciclo necesita al menos un día con turno y hasta 56 días.")
	ErrRotationShift  = apperr.New(apperr.KindValidation, "Algún turno del ciclo no existe o está inactivo.")
	ErrRotationStart  = apperr.New(apperr.KindValidation, "La fecha de inicio del ciclo no es válida.")
)

const selectShift = `SELECT st.id, st.name, st.code, to_char(st.starts_at, 'HH24:MI') AS starts_at,
       to_char(st.ends_at, 'HH24:MI') AS ends_at, st.color, st.is_active, st.ends_at <= st.starts_at AS crosses_midnight,
       round((extract(epoch FROM (st.ends_at - st.starts_at + CASE WHEN st.ends_at <= st.starts_at THEN interval '24 hours'
             ELSE interval '0' END)) / 3600)::numeric, 1)::float8 AS hours,
       (SELECT count(DISTINCT r.employee_id)::int FROM employee_rotation_slots sl JOIN employee_rotations r ON r.id = sl.rotation_id
        WHERE sl.shift_template_id = st.id) AS people_count
FROM shift_templates st`

// ShiftTemplates lista los turnos: activos primero, por hora de entrada.
func (s *Service) ShiftTemplates(ctx context.Context) ([]ShiftTemplate, error) {
	return database.InTxValue(ctx, s.db, func(q database.Querier) ([]ShiftTemplate, error) {
		rows, err := q.Query(ctx, selectShift+` ORDER BY st.is_active DESC, st.starts_at, st.name`)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowToStructByName[ShiftTemplate])
	})
}

// CreateShiftTemplate da de alta un turno.
func (s *Service) CreateShiftTemplate(ctx context.Context, actor authz.Actor, in ShiftTemplateInput) (ShiftTemplate, error) {
	d := shiftData{Color: "teal", IsActive: true}
	d.apply(in)
	if err := d.validate(); err != nil {
		return ShiftTemplate{}, err
	}
	return database.InTxValue(ctx, s.db, func(q database.Querier) (ShiftTemplate, error) {
		var id uuid.UUID
		err := q.QueryRow(ctx, `INSERT INTO shift_templates (name, code, starts_at, ends_at, color, is_active)
			VALUES ($1, $2, $3::time, $4::time, $5, $6) RETURNING id`, d.Name, d.Code, d.StartsAt, d.EndsAt, d.Color, d.IsActive).Scan(&id)
		if err != nil {
			return ShiftTemplate{}, uniqueCode(err)
		}
		t, err := shiftByID(ctx, q, id)
		if err != nil {
			return ShiftTemplate{}, err
		}
		return t, audit.Record(ctx, q, audit.Entry{
			Actor: &actor.UserID, Action: "shift_template.created", Entity: "shift_template", EntityID: &id,
			After: map[string]any{"name": t.Name, "code": t.Code, "starts_at": t.StartsAt, "ends_at": t.EndsAt},
		})
	})
}

// UpdateShiftTemplate cambia lo que viene. Desactivar no lo quita de las
// rotaciones que ya lo usan.
func (s *Service) UpdateShiftTemplate(ctx context.Context, actor authz.Actor, id uuid.UUID, in ShiftTemplateInput) (ShiftTemplate, error) {
	return database.InTxValue(ctx, s.db, func(q database.Querier) (ShiftTemplate, error) {
		cur, err := shiftByID(ctx, q, id)
		if err != nil {
			return ShiftTemplate{}, err
		}
		d := shiftData{Name: cur.Name, Code: cur.Code, StartsAt: cur.StartsAt, EndsAt: cur.EndsAt, Color: cur.Color, IsActive: cur.IsActive}
		d.apply(in)
		if err := d.validate(); err != nil {
			return ShiftTemplate{}, err
		}
		if _, err := q.Exec(ctx, `UPDATE shift_templates SET name = $2, code = $3, starts_at = $4::time, ends_at = $5::time,
			color = $6, is_active = $7, updated_at = now() WHERE id = $1`, id, d.Name, d.Code, d.StartsAt, d.EndsAt, d.Color, d.IsActive); err != nil {
			return ShiftTemplate{}, uniqueCode(err)
		}
		t, err := shiftByID(ctx, q, id)
		if err != nil {
			return ShiftTemplate{}, err
		}
		return t, audit.Record(ctx, q, audit.Entry{
			Actor: &actor.UserID, Action: "shift_template.updated", Entity: "shift_template", EntityID: &id,
			Before: map[string]any{"name": cur.Name, "code": cur.Code, "starts_at": cur.StartsAt, "ends_at": cur.EndsAt, "is_active": cur.IsActive},
			After:  map[string]any{"name": t.Name, "code": t.Code, "starts_at": t.StartsAt, "ends_at": t.EndsAt, "is_active": t.IsActive},
		})
	})
}

type shiftData struct {
	Name, Code, StartsAt, EndsAt, Color string
	IsActive                            bool
}

func (d *shiftData) apply(in ShiftTemplateInput) {
	d.Name = deref(in.Name, d.Name)
	d.Code = deref(in.Code, d.Code)
	d.StartsAt = deref(in.StartsAt, d.StartsAt)
	d.EndsAt = deref(in.EndsAt, d.EndsAt)
	d.Color = deref(in.Color, d.Color)
	d.IsActive = deref(in.IsActive, d.IsActive)
}

func (d *shiftData) validate() error {
	d.Name = strings.Join(strings.Fields(d.Name), " ")
	if n := utf8.RuneCountInString(d.Name); n < 2 || n > 48 {
		return ErrShiftName.WithField("body.name")
	}
	d.Code = strings.ToUpper(strings.TrimSpace(d.Code))
	if !shiftCodePattern(d.Code) {
		return ErrShiftCode.WithField("body.code")
	}
	if _, err := time.Parse("15:04", d.StartsAt); err != nil {
		return ErrShiftTimes.WithField("body.starts_at")
	}
	if _, err := time.Parse("15:04", d.EndsAt); err != nil {
		return ErrShiftTimes.WithField("body.ends_at")
	}
	return nil
}

func shiftCodePattern(code string) bool {
	n := utf8.RuneCountInString(code)
	if n < 1 || n > 4 {
		return false
	}
	for _, r := range code {
		if (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune("ÁÉÍÓÚÑ", r) {
			return false
		}
	}
	return true
}

func uniqueCode(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return ErrShiftCodeTaken.WithField("body.code")
	}
	return err
}

func shiftByID(ctx context.Context, q database.Querier, id uuid.UUID) (ShiftTemplate, error) {
	rows, err := q.Query(ctx, selectShift+` WHERE st.id = $1`, id)
	if err != nil {
		return ShiftTemplate{}, err
	}
	t, err := pgx.CollectOneRow(rows, pgx.RowToStructByName[ShiftTemplate])
	if errors.Is(err, pgx.ErrNoRows) {
		return ShiftTemplate{}, ErrShiftNotFound
	}
	return t, err
}

// SetRotation pone (o reemplaza) el ciclo de turnos del colaborador.
func (s *Service) SetRotation(ctx context.Context, actor authz.Actor, id uuid.UUID, in RotationSet) (EmployeeRead, error) {
	if _, err := time.Parse(time.DateOnly, in.StartsOn); err != nil {
		return EmployeeRead{}, ErrRotationStart.WithField("body.starts_on")
	}
	if len(in.Slots) == 0 || len(in.Slots) > 56 || !slices.ContainsFunc(in.Slots, func(p optional.Item[uuid.UUID]) bool { return p.Value != nil }) {
		return EmployeeRead{}, ErrRotationSlots.WithField("body.slots")
	}
	return database.InTxValue(ctx, s.db, func(q database.Querier) (EmployeeRead, error) {
		cur, err := byID(ctx, q, id)
		if err != nil {
			return EmployeeRead{}, err
		}
		ids := []uuid.UUID{}
		for _, p := range in.Slots {
			if p.Value != nil && !slices.Contains(ids, *p.Value) {
				ids = append(ids, *p.Value)
			}
		}
		var found int
		if err := q.QueryRow(ctx, `SELECT count(*) FROM shift_templates WHERE id = ANY($1) AND is_active`, ids).Scan(&found); err != nil {
			return EmployeeRead{}, err
		}
		if found != len(ids) {
			return EmployeeRead{}, ErrRotationShift.WithField("body.slots")
		}
		var rotationID uuid.UUID
		if err := q.QueryRow(ctx, `
			INSERT INTO employee_rotations (employee_id, starts_on, cycle_days) VALUES ($1, $2::date, $3)
			ON CONFLICT (employee_id) DO UPDATE SET starts_on = EXCLUDED.starts_on, cycle_days = EXCLUDED.cycle_days, updated_at = now()
			RETURNING id`, id, in.StartsOn, len(in.Slots)).Scan(&rotationID); err != nil {
			return EmployeeRead{}, err
		}
		if _, err := q.Exec(ctx, `DELETE FROM employee_rotation_slots WHERE rotation_id = $1`, rotationID); err != nil {
			return EmployeeRead{}, err
		}
		positions := make([]int, len(in.Slots))
		templates := make([]*uuid.UUID, len(in.Slots))
		for i, p := range in.Slots {
			positions[i], templates[i] = i, p.Value
		}
		if _, err := q.Exec(ctx, `
			INSERT INTO employee_rotation_slots (rotation_id, position, shift_template_id)
			SELECT $1, p, t FROM unnest($2::int[], $3::uuid[]) AS x(p, t)`, rotationID, positions, templates); err != nil {
			return EmployeeRead{}, err
		}
		e, err := byID(ctx, q, id)
		if err != nil {
			return EmployeeRead{}, err
		}
		return e, audit.Record(ctx, q, audit.Entry{
			Actor: &actor.UserID, Action: "employee.rotation_changed", Entity: "employee", EntityID: &id,
			Before: map[string]any{"rotation": cur.Rotation}, After: map[string]any{"rotation": e.Rotation},
		})
	})
}

// DeleteRotation quita la rotacion: vuelve a valer el horario semanal.
func (s *Service) DeleteRotation(ctx context.Context, actor authz.Actor, id uuid.UUID) (EmployeeRead, error) {
	return database.InTxValue(ctx, s.db, func(q database.Querier) (EmployeeRead, error) {
		cur, err := byID(ctx, q, id)
		if err != nil {
			return EmployeeRead{}, err
		}
		if _, err := q.Exec(ctx, `DELETE FROM employee_rotations WHERE employee_id = $1`, id); err != nil {
			return EmployeeRead{}, err
		}
		e, err := byID(ctx, q, id)
		if err != nil {
			return EmployeeRead{}, err
		}
		return e, audit.Record(ctx, q, audit.Entry{
			Actor: &actor.UserID, Action: "employee.rotation_removed", Entity: "employee", EntityID: &id,
			Before: map[string]any{"rotation": cur.Rotation},
		})
	})
}

// --- Turnos por dia ---------------------------------------------------------------

// BaseShifts resuelve el turno de cada colaborador entre dos dias (inclusive):
// el de su rotacion si tiene, o el de su horario semanal. No aplica ausencias
// ni cambios de turno (eso lo hace el modulo de solicitudes).
//
// Lo armado a mano (roster_entries) manda sobre los dos: ese dia el turno es
// el de la celda (o ninguno si es descanso, permiso o asueto).
func BaseShifts(ctx context.Context, q database.Querier, ids []uuid.UUID, from, to time.Time) (map[uuid.UUID]PersonShifts, error) {
	out := make(map[uuid.UUID]PersonShifts, len(ids))
	for _, id := range ids {
		out[id] = PersonShifts{Mode: "weekly", Days: map[string]*Shift{}, Plan: map[string]DayPlan{}}
	}
	rotations, err := loadRotations(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	weekly, err := loadWeekly(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		ps := out[id]
		rot, hasRot := rotations[id]
		if hasRot {
			ps.Mode = "rotating"
		}
		ps.Defined = hasRot || len(weekly[id]) > 0
		for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
			key := d.Format(time.DateOnly)
			if hasRot {
				ps.Days[key] = rot.on(d)
			} else {
				ps.Days[key] = weekly[id][int(d.Weekday())]
			}
		}
		out[id] = ps
	}
	return out, applyPlan(ctx, q, out, ids, from, to)
}

// applyPlan pone encima lo armado a mano en el rango.
func applyPlan(ctx context.Context, q database.Querier, out map[uuid.UUID]PersonShifts, ids []uuid.UUID, from, to time.Time) error {
	rows, err := q.Query(ctx, `
		SELECT re.employee_id, to_char(re.date, 'YYYY-MM-DD'), re.kind, re.note,
		       st.id, st.name, st.code, st.color,
		       to_char(coalesce(re.starts_at, st.starts_at), 'HH24:MI'), to_char(coalesce(re.ends_at, st.ends_at), 'HH24:MI'),
		       coalesce(coalesce(re.ends_at, st.ends_at) <= coalesce(re.starts_at, st.starts_at), false)
		FROM roster_entries re
		LEFT JOIN shift_templates st ON st.id = re.shift_template_id
		WHERE re.employee_id = ANY($1) AND re.date BETWEEN $2 AND $3`, ids, from, to)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			emp                     uuid.UUID
			key, kind               string
			note, name, code, color *string
			tid                     *uuid.UUID
			starts, ends            *string
			crosses                 bool
		)
		if err := rows.Scan(&emp, &key, &kind, &note, &tid, &name, &code, &color, &starts, &ends, &crosses); err != nil {
			return err
		}
		ps, ok := out[emp]
		if !ok {
			continue
		}
		ps.Plan[key] = DayPlan{Kind: kind, Note: note}
		ps.Days[key] = nil
		if kind == DayShift && starts != nil && ends != nil {
			sh := &Shift{TemplateID: tid, Label: *starts + "–" + *ends, Color: "teal", StartsAt: *starts, EndsAt: *ends, CrossesMidnight: crosses}
			if tid != nil {
				sh.Label, sh.Code, sh.Color = *name, *code, *color
			}
			ps.Days[key] = sh
		}
	}
	return rows.Err()
}

type rotation struct {
	start time.Time
	slots []*Shift
}

func (r rotation) on(d time.Time) *Shift {
	n := len(r.slots)
	if n == 0 {
		return nil
	}
	diff := int(d.Sub(r.start).Hours() / 24)
	idx := ((diff % n) + n) % n
	return r.slots[idx]
}

func loadRotations(ctx context.Context, q database.Querier, ids []uuid.UUID) (map[uuid.UUID]rotation, error) {
	rows, err := q.Query(ctx, `
		SELECT r.employee_id, to_char(r.starts_on, 'YYYY-MM-DD'), r.cycle_days, sl.position,
		       st.id, st.name, st.code, st.color, to_char(st.starts_at, 'HH24:MI'), to_char(st.ends_at, 'HH24:MI'),
		       coalesce(st.ends_at <= st.starts_at, false)
		FROM employee_rotations r
		JOIN employee_rotation_slots sl ON sl.rotation_id = r.id
		LEFT JOIN shift_templates st ON st.id = sl.shift_template_id
		WHERE r.employee_id = ANY($1)
		ORDER BY r.employee_id, sl.position`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]rotation{}
	for rows.Next() {
		var (
			emp                           uuid.UUID
			start                         string
			cycle, pos                    int
			tid                           *uuid.UUID
			name, code, color, from, till *string
			crosses                       bool
		)
		if err := rows.Scan(&emp, &start, &cycle, &pos, &tid, &name, &code, &color, &from, &till, &crosses); err != nil {
			return nil, err
		}
		r, ok := out[emp]
		if !ok {
			st, err := time.Parse(time.DateOnly, start)
			if err != nil {
				return nil, err
			}
			r = rotation{start: st, slots: make([]*Shift, cycle)}
		}
		if tid != nil && pos < len(r.slots) {
			r.slots[pos] = &Shift{TemplateID: tid, Label: *name, Code: *code, Color: *color, StartsAt: *from, EndsAt: *till, CrossesMidnight: crosses}
		}
		out[emp] = r
	}
	return out, rows.Err()
}

// loadWeekly devuelve por colaborador y dia de la semana su turno semanal (los
// bloques del dia se resumen de la primera entrada a la ultima salida).
func loadWeekly(ctx context.Context, q database.Querier, ids []uuid.UUID) (map[uuid.UUID]map[int]*Shift, error) {
	rows, err := q.Query(ctx, `
		SELECT employee_id, weekday, to_char(min(starts_at), 'HH24:MI'), to_char(max(ends_at), 'HH24:MI'), count(*)::int
		FROM employee_schedules WHERE employee_id = ANY($1) GROUP BY employee_id, weekday`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]map[int]*Shift{}
	for rows.Next() {
		var (
			emp         uuid.UUID
			day, blocks int
			from, till  string
		)
		if err := rows.Scan(&emp, &day, &from, &till, &blocks); err != nil {
			return nil, err
		}
		if out[emp] == nil {
			out[emp] = map[int]*Shift{}
		}
		label := from + "–" + till
		if blocks > 1 {
			label = fmt.Sprintf("%s (%d bloques)", label, blocks)
		}
		out[emp][day] = &Shift{Label: label, Color: "teal", StartsAt: from, EndsAt: till}
	}
	return out, rows.Err()
}
