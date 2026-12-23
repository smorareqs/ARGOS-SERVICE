package tasks

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/smorareqs/argos-service/internal/core/database"
)

// Tiempo de cada integrante: un tramo por cada vez que trabaja en la tarea.
// Empieza al iniciar la tarea, al empezar su parte o al marcar su primer
// punto; termina con "Termine mi parte" o al cerrar la tarea. Tras una
// devolucion por area solo se le suma tiempo a quien le toca corregirla.

// maxClockLag es cuanto puede atrasarse la hora del telefono (acciones hechas
// sin conexion que llegan despues).
const maxClockLag = 24 * time.Hour

// moment es la hora en que paso la accion: la del telefono si es creible.
func (s *Service) moment(at *time.Time) time.Time {
	now := s.now()
	if at == nil || at.After(now) || now.Sub(*at) > maxClockLag {
		return now
	}
	return *at
}

// member dice si la persona es del equipo (encargado o subempleado).
func (t TaskRead) member(userID uuid.UUID) bool {
	_, ok := t.helper(userID)
	return ok || sameID(t.AssigneeID, &userID)
}

// partOf son las areas de la persona, para guardarlas con su tiempo. Al
// encargado de un equipo le tocan las secciones que nadie tiene.
func (t TaskRead) partOf(userID uuid.UUID) []string {
	if h, ok := t.helper(userID); ok {
		return h.Areas
	}
	taken := false
	free := []string{}
	for _, s := range t.Checklist {
		owned := slices.ContainsFunc(t.Helpers, func(h TaskHelper) bool {
			return slices.ContainsFunc(h.Areas, func(a string) bool { return strings.EqualFold(a, s.Name) })
		})
		if owned {
			taken = true
		} else {
			free = append(free, s.Name)
		}
	}
	if !taken {
		return []string{}
	}
	return free
}

// startWork abre el tramo de la persona si le toca y no tiene uno abierto.
func startWork(ctx context.Context, q database.Querier, t TaskRead, userID uuid.UUID, at time.Time) error {
	if !t.member(userID) || (len(t.ReturnedTo) > 0 && !slices.Contains(t.ReturnedTo, userID)) {
		return nil
	}
	areas := t.partOf(userID)
	if len(t.ReturnedAreas) > 0 {
		areas = t.ReturnedAreas
		if own := t.partOf(userID); len(own) > 0 {
			mine := []string{}
			for _, a := range t.ReturnedAreas {
				if slices.ContainsFunc(own, func(b string) bool { return strings.EqualFold(a, b) }) {
					mine = append(mine, a)
				}
			}
			if len(mine) > 0 {
				areas = mine
			}
		}
	}
	// No empieza antes de que termine su tramo anterior.
	_, err := q.Exec(ctx, `
		INSERT INTO task_work (task_id, user_id, areas, rework, started_at)
		SELECT $1, $2, $3, EXISTS (SELECT 1 FROM task_events WHERE task_id = $1 AND type = 'returned'),
		       greatest($4::timestamptz, (SELECT max(ended_at) FROM task_work WHERE task_id = $1 AND user_id = $2))
		ON CONFLICT (task_id, user_id) WHERE ended_at IS NULL DO NOTHING`, t.ID, userID, areas, at)
	return err
}

// stopWork cierra el tramo abierto de la persona.
func stopWork(ctx context.Context, q database.Querier, taskID, userID uuid.UUID, at time.Time) error {
	_, err := q.Exec(ctx, `
		UPDATE task_work SET ended_at = greatest(started_at, $3)
		WHERE task_id = $1 AND user_id = $2 AND ended_at IS NULL`, taskID, userID, at)
	return err
}

// stopAll cierra los tramos que queden abiertos. A quien olvido avisar que
// termino se le cuenta hasta el ultimo punto que marco. Con gone solo cierra
// los de quienes ya no estan en el equipo.
func stopAll(ctx context.Context, q database.Querier, taskID uuid.UUID, at time.Time, gone bool) error {
	_, err := q.Exec(ctx, `
		UPDATE task_work w SET ended_at = greatest(w.started_at, coalesce(
		       (SELECT max(ci.done_at) FROM task_checklist_items ci
		        WHERE ci.task_id = w.task_id AND ci.done_by = w.user_id AND ci.done_at >= w.started_at), $2))
		WHERE w.task_id = $1 AND w.ended_at IS NULL AND (NOT $3 OR NOT EXISTS (
		      SELECT 1 FROM tasks t LEFT JOIN task_helpers h ON h.task_id = t.id
		      WHERE t.id = w.task_id AND w.user_id IN (t.assigned_to, h.user_id)))`, taskID, at, gone)
	return err
}

// chargeReturn deja en returned_to a quienes les toca corregir las areas
// devueltas: quien tiene el area, si nadie la tiene quienes la marcaron, y si
// no el encargado. Sin areas le toca a todo el equipo.
func chargeReturn(ctx context.Context, q database.Querier, taskID uuid.UUID, areas []string) error {
	_, err := q.Exec(ctx, `
		UPDATE tasks t SET returned_areas = $2::text[], returned_to = coalesce((
			SELECT array_agg(DISTINCT p.user_id) FROM unnest($2::text[]) a(name)
			CROSS JOIN LATERAL (
				WITH own AS (
					SELECT h.user_id FROM task_helpers h
					WHERE h.task_id = t.id AND EXISTS (SELECT 1 FROM unnest(h.areas) x WHERE lower(x) = lower(a.name))),
				did AS (
					SELECT ci.done_by AS user_id FROM task_checklist_items ci
					WHERE ci.task_id = t.id AND ci.section = a.name AND (ci.done_by = t.assigned_to
					      OR EXISTS (SELECT 1 FROM task_helpers h WHERE h.task_id = t.id AND h.user_id = ci.done_by)))
				SELECT user_id FROM own
				UNION ALL SELECT user_id FROM did WHERE NOT EXISTS (SELECT 1 FROM own)
				UNION ALL SELECT t.assigned_to WHERE NOT EXISTS (SELECT 1 FROM own) AND NOT EXISTS (SELECT 1 FROM did)
			) p WHERE p.user_id IS NOT NULL), '{}')
		WHERE t.id = $1`, taskID, areas)
	return err
}

// teamChanged ajusta tiempos y devolucion cuando alguien entra o sale.
func (s *Service) teamChanged(ctx context.Context, q database.Querier, cur TaskRead) error {
	if len(cur.ReturnedAreas) > 0 {
		if err := chargeReturn(ctx, q, cur.ID, cur.ReturnedAreas); err != nil {
			return err
		}
	}
	return stopAll(ctx, q, cur.ID, s.now(), true)
}

// workOf suma el tiempo de cada persona en la tarea, en el orden del equipo.
func (s *Service) workOf(ctx context.Context, q database.Querier, t TaskRead) ([]TaskWork, error) {
	rows, err := q.Query(ctx, `
		SELECT w.user_id, coalesce(u.full_name, u.email) AS name,
		       (SELECT l.areas FROM task_work l WHERE l.task_id = $1 AND l.user_id = w.user_id
		        ORDER BY l.rework, l.started_at DESC LIMIT 1) AS areas,
		       coalesce(sum(extract(epoch FROM w.ended_at - w.started_at)), 0)::int AS seconds,
		       coalesce(sum(extract(epoch FROM w.ended_at - w.started_at)) FILTER (WHERE w.rework), 0)::int AS rework_seconds,
		       min(w.started_at) AS started_at,
		       max(w.started_at) FILTER (WHERE w.ended_at IS NULL) AS running_since
		FROM task_work w JOIN shared.users u ON u.id = w.user_id
		WHERE w.task_id = $1
		GROUP BY w.user_id, u.full_name, u.email
		ORDER BY (w.user_id = $2) DESC NULLS LAST, min(w.started_at)`, t.ID, t.AssigneeID)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByName[TaskWork])
	if list == nil {
		list = []TaskWork{}
	}
	return list, err
}

// sendBack prepara la devolucion: a quien le toca y que su parte vuelve a
// estar pendiente. Devuelve a quienes se les cuenta.
func (s *Service) sendBack(ctx context.Context, q database.Querier, t TaskRead, areas []string) ([]uuid.UUID, error) {
	for _, a := range areas {
		if !slices.ContainsFunc(t.Checklist, func(c TaskChecklistSection) bool { return c.Name == a }) {
			return nil, ErrUnknownArea.WithField("body.areas")
		}
	}
	if areas == nil {
		areas = []string{}
	}
	if err := chargeReturn(ctx, q, t.ID, areas); err != nil {
		return nil, err
	}
	people := []uuid.UUID{}
	err := q.QueryRow(ctx, `
		WITH who AS (
			SELECT CASE WHEN cardinality(t.returned_to) > 0 THEN t.returned_to
			       ELSE array_remove(array_append(ARRAY(SELECT user_id FROM task_helpers WHERE task_id = t.id), t.assigned_to), NULL)
			       END AS ids
			FROM tasks t WHERE t.id = $1),
		reopened AS (
			UPDATE task_helpers SET done_at = NULL WHERE task_id = $1 AND user_id = ANY((SELECT ids FROM who)::uuid[]))
		SELECT ids FROM who`, t.ID).Scan(&people)
	return people, err
}

// PauseWork detiene el tiempo de la persona en todas sus tareas (desayuno,
// almuerzo). La usa el marcaje, en su misma transaccion.
func PauseWork(ctx context.Context, q database.Querier, userID uuid.UUID, at time.Time) error {
	_, err := q.Exec(ctx, `
		UPDATE task_work SET ended_at = greatest(started_at, $2) WHERE user_id = $1 AND ended_at IS NULL`, userID, at)
	return err
}

// ResumeWork sigue contando las tareas que detuvo PauseWork en pausedAt, si
// aun estan en proceso.
func ResumeWork(ctx context.Context, q database.Querier, userID uuid.UUID, pausedAt, at time.Time) error {
	_, err := q.Exec(ctx, `
		INSERT INTO task_work (task_id, user_id, areas, rework, started_at)
		SELECT DISTINCT ON (w.task_id) w.task_id, w.user_id, w.areas, w.rework, greatest($3::timestamptz, w.ended_at)
		FROM task_work w JOIN tasks t ON t.id = w.task_id AND t.status = 'in_progress'
		LEFT JOIN task_helpers h ON h.task_id = w.task_id AND h.user_id = w.user_id
		WHERE w.user_id = $1 AND h.done_at IS NULL AND (t.assigned_to = w.user_id OR h.user_id IS NOT NULL)
		  AND w.ended_at = greatest(w.started_at, $2::timestamptz)
		ORDER BY w.task_id, w.started_at DESC
		ON CONFLICT (task_id, user_id) WHERE ended_at IS NULL DO NOTHING`, userID, pausedAt, at)
	return err
}
