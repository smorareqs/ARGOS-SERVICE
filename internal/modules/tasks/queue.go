package tasks

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/smorareqs/argos-service/internal/core/apperr"
	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/core/events"
	"github.com/smorareqs/argos-service/internal/modules/audit"
	"github.com/smorareqs/argos-service/internal/modules/authz"
)

// Cola del dia por orden de salida (fase07.md §4.5).

// EventReady: la tarea ya se puede hacer (el huesped salio o alguien la marco
// lista). Destinatarios: el equipo, o quienes limpian la propiedad si no tiene.
const EventReady = "task.ready"

var (
	ErrQueueEmpty   = apperr.New(apperr.KindNotFound, "No hay limpiezas listas sin responsable en tus propiedades.")
	ErrAlreadyReady = apperr.New(apperr.KindValidation, "La tarea ya estaba lista.")
)

// QueueReservation es la reserva de la limpieza de salida.
type QueueReservation struct {
	ID           uuid.UUID  `json:"id" format:"uuid"`
	Code         string     `json:"code"`
	GuestName    *string    `json:"guest_name" nullable:"true"`
	CheckOutTime string     `json:"check_out_time" doc:"HH:MM prevista."`
	CheckedOutAt *time.Time `json:"checked_out_at" nullable:"true"`
}

// QueueArrival es la siguiente entrada en la propiedad ese dia.
type QueueArrival struct {
	Code        string `json:"code"`
	CheckInTime string `json:"check_in_time" doc:"HH:MM"`
}

// QueueItem es una tarea de la cola con su reserva y la siguiente llegada.
type QueueItem struct {
	TaskRead
	Reservation *QueueReservation `json:"reservation" doc:"Null si no viene de una reserva."`
	NextArrival *QueueArrival     `json:"next_arrival" doc:"Null si nadie llega ese dia."`
}

// TaskQueue es GET /tasks/queue.
type TaskQueue struct {
	Date       string      `json:"date" format:"date"`
	Waiting    []QueueItem `json:"waiting" doc:"Salidas del dia con el huesped aun en casa (por hora de salida prevista) y tareas sin marcar listas."`
	Ready      []QueueItem `json:"ready" doc:"Listas para limpiar, primero la que salio primero."`
	InProgress []QueueItem `json:"in_progress"`
	Done       []QueueItem `json:"done"`
}

type queueExtra struct {
	TaskID       uuid.UUID  `db:"task_id"`
	ResID        *uuid.UUID `db:"res_id"`
	ResCode      *string    `db:"res_code"`
	GuestName    *string    `db:"guest_name"`
	CheckOutTime *string    `db:"check_out_time"`
	CheckedOutAt *time.Time `db:"checked_out_at"`
	NextCode     *string    `db:"next_code"`
	NextTime     *string    `db:"next_time"`
}

// Queue arma la cola del dia del alcance de quien consulta (sin mantenimiento).
func (s *Service) Queue(ctx context.Context, actor authz.Actor, date string) (TaskQueue, error) {
	return database.InTxValue(ctx, s.db, func(q database.Querier) (TaskQueue, error) {
		if date == "" {
			d, err := s.today(ctx, q)
			if err != nil {
				return TaskQueue{}, err
			}
			date = d
		}
		if err := validDate(date, "query.date"); err != nil {
			return TaskQueue{}, err
		}
		scope, err := authz.ResolvePropertyScope(ctx, q, actor)
		if err != nil {
			return TaskQueue{}, err
		}
		all, ids := scope.SQLArgs()
		rows, err := q.Query(ctx, selectTask+`
			WHERE t.scheduled_date = $4 AND t.kind <> 'maintenance' AND t.status <> 'cancelled' AND `+taskScope+`
			ORDER BY t.ready_at NULLS LAST, coalesce(r.check_out_time, t.window_start), t.number`, all, ids, actor.UserID, date)
		if err != nil {
			return TaskQueue{}, err
		}
		list, err := pgx.CollectRows(rows, pgx.RowToStructByName[TaskRead])
		if err != nil {
			return TaskQueue{}, err
		}
		out := TaskQueue{Date: date, Waiting: []QueueItem{}, Ready: []QueueItem{}, InProgress: []QueueItem{}, Done: []QueueItem{}}
		if len(list) == 0 {
			return out, nil
		}
		taskIDs := make([]uuid.UUID, len(list))
		for i, t := range list {
			taskIDs[i] = t.ID
		}
		xrows, err := q.Query(ctx, `
			SELECT t.id AS task_id, r.id AS res_id, r.code AS res_code, g.full_name AS guest_name,
			       to_char(r.check_out_time, 'HH24:MI') AS check_out_time, r.checked_out_at,
			       n.code AS next_code, to_char(n.check_in_time, 'HH24:MI') AS next_time
			FROM tasks t
			LEFT JOIN reservations r ON r.id = t.reservation_id
			LEFT JOIN guests g ON g.id = r.primary_guest_id
			LEFT JOIN LATERAL (
			    SELECT n.code, n.check_in_time FROM reservations n
			    WHERE n.property_id = t.property_id AND n.check_in_date = t.scheduled_date
			      AND n.status NOT IN ('cancelled', 'no_show') AND n.id IS DISTINCT FROM t.reservation_id
			    ORDER BY n.check_in_time LIMIT 1) n ON true
			WHERE t.id = ANY($1)`, taskIDs)
		if err != nil {
			return TaskQueue{}, err
		}
		extras, err := pgx.CollectRows(xrows, pgx.RowToStructByName[queueExtra])
		if err != nil {
			return TaskQueue{}, err
		}
		byTask := map[uuid.UUID]queueExtra{}
		for _, x := range extras {
			byTask[x.TaskID] = x
		}
		for _, t := range list {
			it := QueueItem{TaskRead: t}
			if x, ok := byTask[t.ID]; ok {
				if x.ResID != nil {
					it.Reservation = &QueueReservation{ID: *x.ResID, Code: deref(x.ResCode), GuestName: x.GuestName,
						CheckOutTime: deref(x.CheckOutTime), CheckedOutAt: x.CheckedOutAt}
				}
				if x.NextCode != nil {
					it.NextArrival = &QueueArrival{Code: *x.NextCode, CheckInTime: deref(x.NextTime)}
				}
			}
			switch {
			case t.Status == "in_progress":
				out.InProgress = append(out.InProgress, it)
			case t.Status == "done" || t.Status == "validated":
				out.Done = append(out.Done, it)
			case t.ReadyAt != nil:
				out.Ready = append(out.Ready, it)
			default:
				out.Waiting = append(out.Waiting, it)
			}
		}
		return out, nil
	})
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// MarkReady pone lista una tarea a mano (tasks.assign o su equipo).
func (s *Service) MarkReady(ctx context.Context, actor authz.Actor, id uuid.UUID) (TaskRead, error) {
	return database.InTxValue(ctx, s.db, func(q database.Querier) (TaskRead, error) {
		cur, err := s.lockTask(ctx, q, actor, id)
		if err != nil {
			return TaskRead{}, err
		}
		if !actor.Permissions[authz.TasksAssign] && !actor.Permissions[authz.TasksManage] {
			if err := worker(actor, cur); err != nil {
				return TaskRead{}, err
			}
		}
		if cur.Status != "pending" && cur.Status != "returned" {
			return TaskRead{}, ErrTransition
		}
		if cur.ReadyAt != nil {
			return TaskRead{}, ErrAlreadyReady
		}
		return s.ready(ctx, q, actor.TenantID, &actor.UserID, id, s.now())
	})
}

// ready marca ready_at, lo audita y avisa.
func (s *Service) ready(ctx context.Context, q database.Querier, tenantID uuid.UUID, by *uuid.UUID, id uuid.UUID, at time.Time) (TaskRead, error) {
	if _, err := q.Exec(ctx, `UPDATE tasks SET ready_at = $2, updated_at = now() WHERE id = $1`, id, at); err != nil {
		return TaskRead{}, err
	}
	t, err := s.byID(ctx, q, id)
	if err != nil {
		return TaskRead{}, err
	}
	if err := audit.Record(ctx, q, audit.Entry{
		Actor: by, Action: "task.ready", Entity: "task", EntityID: &id, PropertyID: &t.PropertyID,
		After: map[string]any{"ready_at": at},
	}); err != nil {
		return TaskRead{}, err
	}
	if err := s.bus.Publish(ctx, q, events.Event{Type: EventReady, TenantID: tenantID, ActorID: by, Data: TaskEvent{Task: t}}); err != nil {
		return TaskRead{}, err
	}
	return t, nil
}

// TakeNext asigna a quien llama la limpieza lista mas antigua sin responsable
// de sus propiedades.
func (s *Service) TakeNext(ctx context.Context, actor authz.Actor) (TaskRead, error) {
	return database.InTxValue(ctx, s.db, func(q database.Querier) (TaskRead, error) {
		today, err := s.today(ctx, q)
		if err != nil {
			return TaskRead{}, err
		}
		scope, err := authz.ResolvePropertyScope(ctx, q, actor)
		if err != nil {
			return TaskRead{}, err
		}
		all, ids := scope.SQLArgs()
		var id uuid.UUID
		err = q.QueryRow(ctx, `
			SELECT t.id FROM tasks t
			WHERE t.scheduled_date <= $3 AND t.ready_at IS NOT NULL AND t.assigned_to IS NULL
			  AND t.status IN ('pending', 'returned') AND t.kind <> 'maintenance'
			  AND ($1::bool OR t.property_id = ANY($2::uuid[]))
			ORDER BY t.ready_at, t.number
			LIMIT 1 FOR UPDATE SKIP LOCKED`, all, ids, today).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return TaskRead{}, ErrQueueEmpty
		}
		if err != nil {
			return TaskRead{}, err
		}
		if _, err := q.Exec(ctx, `UPDATE tasks SET assigned_to = $2, assigned_by = $2, updated_at = now() WHERE id = $1`,
			id, actor.UserID); err != nil {
			return TaskRead{}, err
		}
		if err := dropHelper(ctx, q, id, actor.UserID); err != nil {
			return TaskRead{}, err
		}
		if err := addEvent(ctx, q, id, "assigned", &actor.UserID, map[string]any{
			"assignee_id": actor.UserID, "assignee_name": userName(ctx, q, &actor.UserID), "source": "queue",
		}); err != nil {
			return TaskRead{}, err
		}
		return s.byID(ctx, q, id)
	})
}

// onReservationCheckedOut pone lista la limpieza de salida (la crea si falta).
func (s *Service) onReservationCheckedOut(ctx context.Context, q database.Querier, e events.Event) error {
	r, ok := reservationOf(e)
	if !ok {
		return nil
	}
	if _, err := s.checkoutCleaning(ctx, q, e.TenantID, e.ActorID, r.ID); err != nil {
		return err
	}
	at := s.now()
	if r.CheckedOutAt != nil {
		at = *r.CheckedOutAt
	}
	rows, err := q.Query(ctx, `
		SELECT id FROM tasks WHERE reservation_id = $1 AND kind = 'checkout_cleaning'
		  AND status IN ('pending', 'returned') AND ready_at IS NULL`, r.ID)
	if err != nil {
		return err
	}
	list, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, id := range list {
		if _, err := s.ready(ctx, q, e.TenantID, e.ActorID, id, at); err != nil {
			return err
		}
	}
	return nil
}

// setDue pone due_at de una limpieza de salida: la siguiente entrada del dia en
// la propiedad o el fin del dia (hora local de la empresa).
func setDue(ctx context.Context, q database.Querier, taskID uuid.UUID) error {
	_, err := q.Exec(ctx, `
		UPDATE tasks t SET due_at = (t.scheduled_date + coalesce(
		    (SELECT min(n.check_in_time) FROM reservations n
		     WHERE n.property_id = t.property_id AND n.check_in_date = t.scheduled_date
		       AND n.status NOT IN ('cancelled', 'no_show') AND n.id IS DISTINCT FROM t.reservation_id),
		    '23:59'::time)) AT TIME ZONE `+tenantTZ+`
		WHERE t.id = $1`, taskID)
	return err
}
