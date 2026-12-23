package attendance

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/smorareqs/argos-service/internal/core/apperr"
	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/modules/audit"
	"github.com/smorareqs/argos-service/internal/modules/authz"
	"github.com/smorareqs/argos-service/internal/modules/hrrequests"
	"github.com/smorareqs/argos-service/internal/modules/notifications"
)

// Llegadas tarde: al marcar se compara con el turno de ese dia; si llego
// tarde, el colaborador puede decir por que y quien tiene hr.attendance.review
// decide si es valida. Una justificacion aceptada saca esa llegada del conteo
// de tardes; el marcaje y la nomina no cambian.

const (
	// earlyWindow: hasta cuanto antes de su hora un marcaje es de ese turno.
	earlyWindow = 3 * time.Hour
	// JustifyWindow es el plazo para justificar, desde la entrada.
	JustifyWindow = 7 * 24 * time.Hour
)

// Estados de una justificacion.
const (
	StatusPending  = "pending"
	StatusAccepted = "accepted"
	StatusRejected = "rejected"
)

// Errores de las justificaciones.
var (
	ErrNotLate         = apperr.New(apperr.KindValidation, "Este marcaje no cuenta como llegada tarde.")
	ErrJustifyLate     = apperr.New(apperr.KindValidation, "Ya pasó el plazo de 7 días para justificar esta llegada.")
	ErrJustifyNote     = apperr.New(apperr.KindValidation, "Cuenta en pocas palabras qué pasó.")
	ErrJustifyDecided  = apperr.New(apperr.KindAlreadyExists, "Esta justificación ya tiene respuesta.")
	ErrJustifyNotFound = apperr.New(apperr.KindNotFound, "La justificación no existe.")
	ErrJustifyOwn      = apperr.New(apperr.KindPermissionDenied, "No puedes decidir sobre tu propia justificación.")
	ErrDecisionNote    = apperr.New(apperr.KindValidation, "Escribe por qué no es válida. Lo verá el colaborador.")
)

// Justification es por que llego tarde y que se decidio.
type Justification struct {
	ID            uuid.UUID  `json:"id" format:"uuid"`
	Reason        string     `json:"reason" enum:"traffic,transport,medical,family,weather,work,other"`
	Note          string     `json:"note"`
	Status        string     `json:"status" enum:"pending,accepted,rejected"`
	DecidedByName *string    `json:"decided_by_name" nullable:"true"`
	DecidedAt     *time.Time `json:"decided_at" nullable:"true"`
	DecisionNote  *string    `json:"decision_note" nullable:"true"`
	CreatedAt     time.Time  `json:"created_at"`
}

// Justify es el cuerpo de PUT /attendance/{id}/justification.
type Justify struct {
	_      struct{} `additionalProperties:"true"`
	Reason string   `json:"reason" enum:"traffic,transport,medical,family,weather,work,other"`
	Note   string   `json:"note" maxLength:"500"`
}

// JustificationDecide es el cuerpo de POST /attendance/justifications/{id}/decide.
type JustificationDecide struct {
	_      struct{} `additionalProperties:"true"`
	Accept bool     `json:"accept"`
	Note   string   `json:"note,omitempty" maxLength:"500" doc:"Obligatoria si no es valida; la ve el colaborador."`
	Change bool     `json:"change,omitempty" doc:"true: cambia una decision ya tomada (sin esto, 409)."`
}

// JustificationList es GET /attendance/justifications.
type JustificationList struct {
	Items   []RecordRead `json:"items" doc:"Marcajes con su justificacion."`
	Pending int          `json:"pending" doc:"Total por revisar."`
}

// own corre fn en una transaccion y marca si el dueño puede justificar.
func (s *Service) own(ctx context.Context, fn func(q database.Querier) (RecordRead, error)) (RecordRead, error) {
	r, err := database.InTxValue(ctx, s.db, fn)
	if err != nil {
		return RecordRead{}, err
	}
	r.CanJustify = s.canJustify(r)
	return r, nil
}

func (s *Service) canJustify(r RecordRead) bool {
	return r.Late && r.ScheduledStartAt != nil && s.now().Sub(r.ClockInAt) <= JustifyWindow &&
		(r.Justification == nil || r.Justification.Status == StatusPending)
}

// graceMinutes es la tolerancia de la empresa (settings.late_grace_minutes).
func graceMinutes(ctx context.Context, q database.Querier) (int, error) {
	var n int
	err := q.QueryRow(ctx, `SELECT coalesce((SELECT (settings->>'late_grace_minutes')::int FROM shared.tenants
		WHERE schema_name = current_schema()), 10)`).Scan(&n)
	return n, err
}

// turn es un turno con sus horas reales. start ya descuenta un permiso por
// horas al inicio del turno.
type turn struct{ start, end time.Time }

// turnsOf convierte los dias del cuadro en turnos; los dias de descanso o con
// ausencia de todo el dia no dan ninguno.
func turnsOf(days []hrrequests.RosterDay, loc *time.Location) (map[string]turn, error) {
	out := map[string]turn{}
	for _, d := range days {
		if d.Shift == nil || (d.Absence != nil && d.Absence.StartTime == nil) {
			continue
		}
		at := func(hm string) (time.Time, error) {
			return time.ParseInLocation("2006-01-02 15:04", d.Date+" "+hm, loc)
		}
		start, err := at(d.Shift.StartsAt)
		if err != nil {
			return nil, err
		}
		end, err := at(d.Shift.EndsAt)
		if err != nil {
			return nil, err
		}
		if !end.After(start) {
			end = end.AddDate(0, 0, 1)
		}
		if a := d.Absence; a != nil && a.StartTime != nil && a.EndTime != nil {
			from, err := at(*a.StartTime)
			if err != nil {
				return nil, err
			}
			to, err := at(*a.EndTime)
			if err != nil {
				return nil, err
			}
			if !from.After(start) && to.After(start) {
				start = to
			}
		}
		if start.Before(end) {
			out[d.Date] = turn{start, end}
		}
	}
	return out, nil
}

// turnFor elige el turno al que corresponde una entrada: el que esta en curso
// o por empezar (manana, hoy o el de ayer que cruza la medianoche) o, si
// ninguno, el de hoy.
func turnFor(turns map[string]turn, in time.Time) *turn {
	for _, offset := range []int{1, 0, -1} {
		t, ok := turns[in.AddDate(0, 0, offset).Format(time.DateOnly)]
		if ok && !in.Before(t.start.Add(-earlyWindow)) && in.Before(t.end) {
			return &t
		}
	}
	if t, ok := turns[in.Format(time.DateOnly)]; ok {
		return &t
	}
	return nil
}

// markLate guarda en el marcaje la entrada que le tocaba y si llego tarde.
// Solo cuenta el primer marcaje del turno: volver del almuerzo no es tarde.
func markLate(ctx context.Context, q database.Querier, id uuid.UUID) error {
	var emp uuid.UUID
	var in time.Time
	var tz string
	if err := q.QueryRow(ctx, `SELECT employee_id, clock_in_at, `+tenantTZ+` FROM attendance_records WHERE id = $1`, id).
		Scan(&emp, &in, &tz); err != nil {
		return err
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		loc = time.UTC
	}
	in = in.In(loc)
	today := time.Date(in.Year(), in.Month(), in.Day(), 0, 0, 0, 0, time.UTC)
	days, defined, err := hrrequests.DaysOf(ctx, q, emp, today.AddDate(0, 0, -1), today.AddDate(0, 0, 1))
	if err != nil {
		return err
	}
	turns, err := turnsOf(days, loc)
	if err != nil {
		return err
	}
	t := turnFor(turns, in)
	if t == nil {
		_, err := q.Exec(ctx, `UPDATE attendance_records SET scheduled_start_at = NULL, late = false, off_schedule = $2 WHERE id = $1`, id, defined)
		return err
	}
	var first bool
	if err := q.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM attendance_records
		WHERE employee_id = $1 AND id <> $2 AND clock_in_at >= $3 AND clock_in_at < $4)`,
		emp, id, t.start.Add(-earlyWindow), in).Scan(&first); err != nil {
		return err
	}
	if !first {
		_, err := q.Exec(ctx, `UPDATE attendance_records SET scheduled_start_at = NULL, late = false, off_schedule = false WHERE id = $1`, id)
		return err
	}
	grace, err := graceMinutes(ctx, q)
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, `UPDATE attendance_records SET scheduled_start_at = $2, late = $3, off_schedule = false WHERE id = $1`,
		id, t.start, in.After(t.start.Add(time.Duration(grace)*time.Minute)))
	return err
}

// Justify guarda (o corrige, mientras nadie decida) por que llego tarde el
// colaborador de la sesion y avisa a quienes la revisan.
func (s *Service) Justify(ctx context.Context, actor authz.Actor, id uuid.UUID, in Justify) (RecordRead, error) {
	note := strings.TrimSpace(in.Note)
	if utf8.RuneCountInString(note) < 5 {
		return RecordRead{}, ErrJustifyNote.WithField("body.note")
	}
	return s.own(ctx, func(q database.Querier) (RecordRead, error) {
		r, err := lockRecord(ctx, q, `a.id = $1 AND e.user_id = $2`, id, actor.UserID)
		if errors.Is(err, pgx.ErrNoRows) {
			return RecordRead{}, ErrNotFound
		}
		if err != nil {
			return RecordRead{}, err
		}
		switch {
		case r.Justification != nil && r.Justification.Status != StatusPending:
			return RecordRead{}, ErrJustifyDecided
		case !r.Late || r.ScheduledStartAt == nil:
			return RecordRead{}, ErrNotLate
		case !s.canJustify(r):
			return RecordRead{}, ErrJustifyLate
		}
		if _, err := q.Exec(ctx, `INSERT INTO attendance_justifications (record_id, reason, note) VALUES ($1, $2, $3)
			ON CONFLICT (record_id) DO UPDATE SET reason = EXCLUDED.reason, note = EXCLUDED.note, updated_at = now()`,
			id, in.Reason, note); err != nil {
			return RecordRead{}, err
		}
		first := r.Justification == nil
		if r, err = recordByID(ctx, q, id); err != nil {
			return RecordRead{}, err
		}
		if err := audit.Record(ctx, q, audit.Entry{Actor: &actor.UserID, Action: "attendance.justified", Entity: "attendance_record",
			EntityID: &id, After: r.Justification}); err != nil {
			return RecordRead{}, err
		}
		if !first || s.notif == nil {
			return r, nil
		}
		reviewers, err := notifications.Holders(ctx, q, actor.TenantID, nil, authz.HRAttendanceReview)
		if err != nil {
			return RecordRead{}, err
		}
		// El motivo no va en el aviso: se ve en la pantalla bloqueada y puede
		// ser algo de salud o de familia.
		return r, s.notif.Notify(ctx, q, actor.TenantID, notifications.Notice{
			Recipients: reviewers, Except: &actor.UserID, Type: notifications.TypeAttendanceJustified,
			Title: r.EmployeeName + " justificó su llegada tarde",
			Body:  fmt.Sprintf("Entró %s tarde. Revisa si es válida.", lateLabel(r.MinutesLate)),
			Route: "/rrhh/asistencia", AppRoute: "/attendance/justifications",
			Data:     map[string]any{"attendance_id": id.String(), "justification_id": r.Justification.ID.String()},
			Channels: []string{notifications.ChannelInApp, notifications.ChannelPush},
		})
	})
}

// Justifications lista las llegadas tarde justificadas, las mas nuevas
// primero. status vacio = todas.
func (s *Service) Justifications(ctx context.Context, status string, limit int) (JustificationList, error) {
	return database.InTxValue(ctx, s.db, func(q database.Querier) (JustificationList, error) {
		var out JustificationList
		var err error
		if out.Items, err = collect(ctx, q, `WHERE j.id IS NOT NULL AND ($1 = '' OR j.status = $1)
			ORDER BY j.created_at DESC, j.id LIMIT $2`, status, limit); err != nil {
			return out, err
		}
		err = q.QueryRow(ctx, `SELECT count(*) FROM attendance_justifications WHERE status = 'pending'`).Scan(&out.Pending)
		return out, err
	})
}

// DecideJustification dice si la justificacion es valida y avisa al colaborador.
func (s *Service) DecideJustification(ctx context.Context, actor authz.Actor, id uuid.UUID, in JustificationDecide) (RecordRead, error) {
	note := strings.TrimSpace(in.Note)
	if !in.Accept && utf8.RuneCountInString(note) < 3 {
		return RecordRead{}, ErrDecisionNote.WithField("body.note")
	}
	return database.InTxValue(ctx, s.db, func(q database.Querier) (RecordRead, error) {
		before, err := lockRecord(ctx, q, `j.id = $1`, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return RecordRead{}, ErrJustifyNotFound
		}
		if err != nil {
			return RecordRead{}, err
		}
		if before.UserID == actor.UserID {
			return RecordRead{}, ErrJustifyOwn
		}
		if before.Justification.Status != StatusPending && !in.Change {
			return RecordRead{}, ErrJustifyDecided
		}
		status := StatusRejected
		if in.Accept {
			status = StatusAccepted
		}
		if _, err := q.Exec(ctx, `UPDATE attendance_justifications SET status = $2, decided_by = $3, decided_at = $4,
			decision_note = nullif($5, ''), updated_at = now() WHERE id = $1`, id, status, actor.UserID, s.now(), note); err != nil {
			return RecordRead{}, err
		}
		after, err := recordByID(ctx, q, before.ID)
		if err != nil {
			return RecordRead{}, err
		}
		if err := audit.Record(ctx, q, audit.Entry{Actor: &actor.UserID, Action: "attendance.justification_" + status,
			Entity: "attendance_record", EntityID: &before.ID, Before: before.Justification, After: after.Justification}); err != nil {
			return RecordRead{}, err
		}
		if s.notif == nil {
			return after, nil
		}
		title, body := "Aceptaron tu justificación", "Tu llegada tarde del "+after.Date+" quedó justificada."
		if !in.Accept {
			title, body = "No aceptaron tu justificación", "Tu llegada tarde del "+after.Date+" sigue contando. Abre para ver por qué."
		}
		return after, s.notif.Notify(ctx, q, actor.TenantID, notifications.Notice{
			Recipients: []uuid.UUID{after.UserID}, Type: notifications.TypeAttendanceDecided, Title: title, Body: body,
			AppRoute: "/attendance", Data: map[string]any{"attendance_id": after.ID.String()},
			Channels: []string{notifications.ChannelInApp, notifications.ChannelPush},
		})
	})
}

// lockRecord bloquea el marcaje que cumple where y lo lee.
func lockRecord(ctx context.Context, q database.Querier, where string, args ...any) (RecordRead, error) {
	var id uuid.UUID
	if err := q.QueryRow(ctx, `SELECT a.id FROM attendance_records a JOIN employees e ON e.id = a.employee_id
		LEFT JOIN attendance_justifications j ON j.record_id = a.id WHERE `+where+` FOR UPDATE OF a`, args...).Scan(&id); err != nil {
		return RecordRead{}, err
	}
	return recordByID(ctx, q, id)
}

func lateLabel(minutes *int) string {
	if minutes == nil {
		return ""
	}
	if h := *minutes / 60; h > 0 {
		return fmt.Sprintf("%d h %02d min", h, *minutes%60)
	}
	return fmt.Sprintf("%d min", *minutes)
}
