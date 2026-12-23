package attendance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/smorareqs/argos-service/internal/core/apperr"
	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/core/jobs"
	"github.com/smorareqs/argos-service/internal/modules/authz"
	"github.com/smorareqs/argos-service/internal/modules/notifications"
	"github.com/smorareqs/argos-service/internal/modules/tasks"
)

// Desayuno y almuerzo: con la entrada abierta, el colaborador marca cuando
// empieza y cuando regresa. La empresa dice cuantos minutos da para cada uno
// (0 = no se marca) y al cumplirse se le avisa. No cambian las horas
// trabajadas ni la nomina.

// JobBreakOver avisa que se acabo la pausa; se programa al empezarla.
const JobBreakOver = "attendance_break_over"

// Tipos de pausa.
const (
	BreakBreakfast = "breakfast"
	BreakLunch     = "lunch"
)

// minBreak: una pausa mas corta fue un toque por error y se borra, para que
// se pueda marcar cuando toque.
const minBreak = time.Minute

// Errores de las pausas.
var (
	ErrBreakNotIn = apperr.New(apperr.KindAlreadyExists, "Marca tu entrada antes de salir a comer.")
	ErrBreakOpen  = apperr.New(apperr.KindAlreadyExists, "Ya tienes una pausa en curso. Marca tu regreso primero.")
	ErrBreakTaken = apperr.New(apperr.KindAlreadyExists, "Ya marcaste esta pausa hoy.")
	ErrBreakNone  = apperr.New(apperr.KindAlreadyExists, "No tienes una pausa en curso.")
	ErrBreakOff   = apperr.New(apperr.KindValidation, "Tu empresa no tiene activada esta pausa.")
)

// Break es un desayuno o almuerzo marcado.
type Break struct {
	ID             uuid.UUID  `json:"id" format:"uuid"`
	Kind           string     `json:"kind" enum:"breakfast,lunch"`
	StartedAt      time.Time  `json:"started_at"`
	EndedAt        *time.Time `json:"ended_at" nullable:"true" doc:"null = en curso."`
	AllowedMinutes int        `json:"allowed_minutes" doc:"Los que daba la empresa al empezarla."`
	Minutes        *int       `json:"minutes" nullable:"true" doc:"Lo que duro; null si esta en curso o no marco el regreso."`
	OverMinutes    int        `json:"over_minutes" doc:"Minutos completos de mas; 0 si esta en curso o no marco el regreso."`
	Unfinished     bool       `json:"unfinished" doc:"No marco el regreso: se cerro con la salida."`
}

// BreakStart es el cuerpo de POST /attendance/breaks/start.
type BreakStart struct {
	_    struct{} `additionalProperties:"true"`
	Kind string   `json:"kind" enum:"breakfast,lunch"`
}

// BreakRules son los minutos que da la empresa; 0 = no se marca.
type BreakRules struct {
	Breakfast int `json:"breakfast"`
	Lunch     int `json:"lunch"`
}

func (r BreakRules) of(kind string) int {
	if kind == BreakBreakfast {
		return r.Breakfast
	}
	return r.Lunch
}

// breaksSelect arma las pausas del marcaje a.id.
const breaksSelect = `coalesce((SELECT jsonb_agg(jsonb_build_object('id', b.id, 'kind', b.kind, 'started_at', b.started_at,
	            'ended_at', b.ended_at, 'allowed_minutes', b.allowed_minutes, 'unfinished', b.unfinished,
	            'minutes', CASE WHEN NOT b.unfinished THEN floor(extract(epoch FROM b.ended_at - b.started_at) / 60)::int END,
	            'over_minutes', CASE WHEN b.unfinished OR b.ended_at IS NULL THEN 0
	                 ELSE greatest(0, floor(extract(epoch FROM b.ended_at - b.started_at) / 60)::int - b.allowed_minutes) END)
	            ORDER BY b.started_at) FROM attendance_breaks b WHERE b.record_id = a.id), '[]'::jsonb) AS breaks`

func breakRules(ctx context.Context, q database.Querier) (BreakRules, error) {
	r := BreakRules{Breakfast: 30, Lunch: 30}
	err := q.QueryRow(ctx, `SELECT coalesce((settings->>'breakfast_minutes')::int, 30), coalesce((settings->>'lunch_minutes')::int, 30)
		FROM shared.tenants WHERE schema_name = current_schema()`).Scan(&r.Breakfast, &r.Lunch)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, nil
	}
	return r, err
}

// openRecord bloquea y lee el marcaje abierto del usuario.
func openRecord(ctx context.Context, q database.Querier, userID uuid.UUID, missing error) (RecordRead, error) {
	r, err := lockRecord(ctx, q, `e.user_id = $1 AND a.clock_out_at IS NULL`, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return RecordRead{}, missing
	}
	return r, err
}

func (r RecordRead) openBreak() *Break {
	for i := range r.Breaks {
		if r.Breaks[i].EndedAt == nil {
			return &r.Breaks[i]
		}
	}
	return nil
}

// StartBreak empieza el desayuno o el almuerzo del colaborador de la sesion.
func (s *Service) StartBreak(ctx context.Context, actor authz.Actor, in BreakStart) (RecordRead, error) {
	return s.own(ctx, func(q database.Querier) (RecordRead, error) {
		r, err := openRecord(ctx, q, actor.UserID, ErrBreakNotIn)
		if err != nil {
			return RecordRead{}, err
		}
		if r.openBreak() != nil {
			return RecordRead{}, ErrBreakOpen
		}
		rules, err := breakRules(ctx, q)
		if err != nil {
			return RecordRead{}, err
		}
		allowed := rules.of(in.Kind)
		if allowed == 0 {
			return RecordRead{}, ErrBreakOff.WithField("body.kind")
		}
		// Una por dia, aunque haya salido y vuelto a entrar.
		var taken bool
		if err := q.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM attendance_breaks b JOIN attendance_records a ON a.id = b.record_id
			               WHERE a.employee_id = $1 AND b.kind = $2
			                 AND (a.clock_in_at AT TIME ZONE `+tenantTZ+`)::date = $3::date)`,
			r.EmployeeID, in.Kind, r.Date).Scan(&taken); err != nil {
			return RecordRead{}, err
		}
		if taken {
			return RecordRead{}, ErrBreakTaken
		}
		at := s.now()
		var id uuid.UUID
		var started time.Time
		if err := q.QueryRow(ctx, `INSERT INTO attendance_breaks (record_id, kind, started_at, allowed_minutes)
			VALUES ($1, $2, greatest($3::timestamptz, $4::timestamptz), $5) RETURNING id, started_at`,
			r.ID, in.Kind, at, r.ClockInAt, allowed).Scan(&id, &started); err != nil {
			return RecordRead{}, err
		}
		// Mientras come no corre su tiempo en las tareas.
		if err := tasks.PauseWork(ctx, q, actor.UserID, started); err != nil {
			return RecordRead{}, err
		}
		if err := jobs.Enqueue(ctx, q, jobs.Job{
			Type: JobBreakOver, TenantID: &actor.TenantID, Payload: breakOver{BreakID: id},
			ScheduledAt: at.Add(time.Duration(allowed) * time.Minute), DedupeKey: JobBreakOver + ":" + id.String(), MaxAttempts: 3,
		}); err != nil {
			return RecordRead{}, err
		}
		return recordByID(ctx, q, r.ID)
	})
}

// EndBreak marca el regreso.
func (s *Service) EndBreak(ctx context.Context, actor authz.Actor) (RecordRead, error) {
	return s.own(ctx, func(q database.Querier) (RecordRead, error) {
		r, err := openRecord(ctx, q, actor.UserID, ErrBreakNone)
		if err != nil {
			return RecordRead{}, err
		}
		b := r.openBreak()
		if b == nil {
			return RecordRead{}, ErrBreakNone
		}
		at := s.now()
		if at.Sub(b.StartedAt) < minBreak {
			_, err = q.Exec(ctx, `DELETE FROM attendance_breaks WHERE id = $1`, b.ID)
		} else {
			_, err = q.Exec(ctx, `UPDATE attendance_breaks SET ended_at = $2, updated_at = now() WHERE id = $1`, b.ID, at)
		}
		if err != nil {
			return RecordRead{}, err
		}
		if err := tasks.ResumeWork(ctx, q, actor.UserID, b.StartedAt, at); err != nil {
			return RecordRead{}, err
		}
		return recordByID(ctx, q, r.ID)
	})
}

// settleBreaks ajusta las pausas a las horas del marcaje: cierra con la
// salida la que quedo en curso y quita las que quedaron fuera al corregirlo.
func settleBreaks(ctx context.Context, q database.Querier, recordID uuid.UUID) error {
	if _, err := q.Exec(ctx, `
		DELETE FROM attendance_breaks b USING attendance_records a
		WHERE a.id = $1 AND b.record_id = a.id AND (b.started_at < a.clock_in_at OR b.started_at > a.clock_out_at)`, recordID); err != nil {
		return err
	}
	_, err := q.Exec(ctx, `
		UPDATE attendance_breaks b SET ended_at = a.clock_out_at, unfinished = true, updated_at = now()
		FROM attendance_records a
		WHERE a.id = $1 AND b.record_id = a.id AND a.clock_out_at IS NOT NULL
		  AND (b.ended_at IS NULL OR b.ended_at > a.clock_out_at)`, recordID)
	return err
}

type breakOver struct {
	BreakID uuid.UUID `json:"break_id"`
}

// notifyBreakOver le avisa al colaborador que se acabo su pausa, si sigue en curso.
func (s *Service) notifyBreakOver(ctx context.Context, job jobs.Running) error {
	var in breakOver
	if err := json.Unmarshal(job.Payload, &in); err != nil {
		return fmt.Errorf("leyendo la pausa: %w", err)
	}
	if job.TenantID == nil || s.notif == nil {
		return nil
	}
	return s.db.InTx(ctx, func(q database.Querier) error {
		var user, record uuid.UUID
		var kind string
		var allowed int
		err := q.QueryRow(ctx, `SELECT e.user_id, a.id, b.kind, b.allowed_minutes FROM attendance_breaks b
			JOIN attendance_records a ON a.id = b.record_id JOIN employees e ON e.id = a.employee_id
			WHERE b.id = $1 AND b.ended_at IS NULL`, in.BreakID).Scan(&user, &record, &kind, &allowed)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		name := "almuerzo"
		if kind == BreakBreakfast {
			name = "desayuno"
		}
		return s.notif.Notify(ctx, q, *job.TenantID, notifications.Notice{
			Recipients: []uuid.UUID{user}, Type: notifications.TypeAttendanceBreakOver,
			Title: "Terminó tu " + name, Body: fmt.Sprintf("Ya pasaron tus %d minutos. Marca tu regreso.", allowed),
			AppRoute: "/attendance", Data: map[string]any{"attendance_id": record.String()},
			Channels: []string{notifications.ChannelInApp, notifications.ChannelPush},
		})
	})
}
