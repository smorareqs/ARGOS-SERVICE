package tasks

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/core/events"
	"github.com/smorareqs/argos-service/internal/modules/audit"
	"github.com/smorareqs/argos-service/internal/modules/authz"
)

// Tareas en equipo: el asignado es el encargado general (la inicia, la cierra
// y responde por la custodia) y los subempleados trabajan cada uno en sus
// areas. Un area con el nombre de una seccion del checklist le reparte esos
// puntos; las secciones de nadie son del encargado.

// helper devuelve el subempleado de la tarea, si lo es.
func (t TaskRead) helper(userID uuid.UUID) (TaskHelper, bool) {
	for _, h := range t.Helpers {
		if h.UserID == userID {
			return h, true
		}
	}
	return TaskHelper{}, false
}

// ownSections son las secciones del checklist que le tocan al subempleado.
// Vacio: sus areas no coinciden con ninguna seccion.
func (t TaskRead) ownSections(h TaskHelper) []string {
	out := []string{}
	for _, s := range t.Checklist {
		if slices.ContainsFunc(h.Areas, func(a string) bool { return strings.EqualFold(a, s.Name) }) {
			out = append(out, s.Name)
		}
	}
	return out
}

// worker exige que el actor sea del equipo de la tarea (o quien asigna).
func worker(actor authz.Actor, t TaskRead) error {
	if _, ok := t.helper(actor.UserID); ok {
		return nil
	}
	return executor(actor, t)
}

// canTouch: el subempleado con areas del checklist solo marca las suyas.
func canTouch(actor authz.Actor, t TaskRead, section string) error {
	h, ok := t.helper(actor.UserID)
	if !ok || actor.Permissions[authz.TasksAssign] {
		return nil
	}
	own := t.ownSections(h)
	if len(own) == 0 || slices.Contains(own, section) {
		return nil
	}
	return ErrNotYourArea
}

// cleanHelpers valida el equipo: personas distintas, distintas del encargado y
// que puedan atender la propiedad.
func cleanHelpers(ctx context.Context, q database.Querier, tenantID, propertyID uuid.UUID, lead *uuid.UUID,
	in []TaskHelperInput,
) ([]TaskHelperInput, error) {
	if len(in) > 0 && lead == nil {
		return nil, ErrLeadRequired.WithField("body.assignee_id")
	}
	out, err := tidyHelpers(lead, in)
	if err != nil {
		return nil, err
	}
	for i, h := range out {
		ok, err := canAssign(ctx, q, tenantID, h.UserID, propertyID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrInvalidAssignee.WithField(fmt.Sprintf("body.helpers[%d].user_id", i))
		}
	}
	return out, nil
}

// tidyHelpers revisa repetidos y recorta las areas.
func tidyHelpers(lead *uuid.UUID, in []TaskHelperInput) ([]TaskHelperInput, error) {
	out := make([]TaskHelperInput, 0, len(in))
	seen := map[uuid.UUID]bool{}
	for i, h := range in {
		if seen[h.UserID] || (lead != nil && *lead == h.UserID) {
			return nil, ErrHelperRepeated.WithField(fmt.Sprintf("body.helpers[%d].user_id", i))
		}
		seen[h.UserID] = true
		areas := []string{}
		for _, a := range h.Areas {
			a = strings.Join(strings.Fields(a), " ")
			if a != "" && !slices.ContainsFunc(areas, func(b string) bool { return strings.EqualFold(a, b) }) {
				areas = append(areas, a)
			}
		}
		out = append(out, TaskHelperInput{UserID: h.UserID, Areas: areas})
	}
	return out, nil
}

// saveHelpers deja exactamente ese equipo. Quien ya estaba con las mismas
// areas conserva su avance.
func saveHelpers(ctx context.Context, q database.Querier, taskID uuid.UUID, by *uuid.UUID, team []TaskHelperInput) error {
	ids := make([]uuid.UUID, len(team))
	for i, h := range team {
		ids[i] = h.UserID
	}
	if _, err := q.Exec(ctx, `DELETE FROM task_helpers WHERE task_id = $1 AND user_id <> ALL($2::uuid[])`, taskID, ids); err != nil {
		return err
	}
	for i, h := range team {
		if _, err := q.Exec(ctx, `
			INSERT INTO task_helpers (task_id, user_id, areas, position, added_by) VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (task_id, user_id) DO UPDATE SET position = excluded.position,
			    done_at = CASE WHEN task_helpers.areas = excluded.areas THEN task_helpers.done_at END,
			    areas = excluded.areas`, taskID, h.UserID, h.Areas, i+1, by); err != nil {
			return err
		}
	}
	return nil
}

// dropHelper saca de los subempleados a quien pasa a ser el encargado.
func dropHelper(ctx context.Context, q database.Querier, taskID, userID uuid.UUID) error {
	_, err := q.Exec(ctx, `DELETE FROM task_helpers WHERE task_id = $1 AND user_id = $2`, taskID, userID)
	return err
}

// teamSummary arma "Luis Perez (Baño, Cocina), Marta Diaz".
func teamSummary(helpers []TaskHelper) string {
	parts := make([]string, len(helpers))
	for i, h := range helpers {
		parts[i] = h.Name
		if len(h.Areas) > 0 {
			parts[i] += " (" + summary(h.Areas) + ")"
		}
	}
	if len(parts) == 0 {
		return "sin subempleados"
	}
	return summary(parts)
}

// publishTeam registra el equipo y avisa a quienes entraron, cambiaron de area
// o salieron.
func (s *Service) publishTeam(ctx context.Context, q database.Querier, tenantID uuid.UUID, by *uuid.UUID,
	before []TaskHelper, t TaskRead,
) error {
	if err := addEvent(ctx, q, t.ID, "team", by, map[string]any{"summary": teamSummary(t.Helpers)}); err != nil {
		return err
	}
	ev := TaskEvent{Task: t}
	old := map[uuid.UUID]TaskHelper{}
	for _, h := range before {
		old[h.UserID] = h
		if _, still := t.helper(h.UserID); !still && !sameID(&h.UserID, t.AssigneeID) {
			ev.HelpersRemoved = append(ev.HelpersRemoved, h.UserID)
		}
	}
	for _, h := range t.Helpers {
		if prev, was := old[h.UserID]; !was || !slices.Equal(prev.Areas, h.Areas) {
			ev.HelpersChanged = append(ev.HelpersChanged, h)
		}
	}
	return s.bus.Publish(ctx, q, events.Event{Type: EventTeam, TenantID: tenantID, ActorID: by, Data: ev})
}

// SetHelpers cambia los subempleados de una tarea abierta y sus areas.
func (s *Service) SetHelpers(ctx context.Context, actor authz.Actor, id uuid.UUID, in TaskHelpers) (TaskDetail, error) {
	return database.InTxValue(ctx, s.db, func(q database.Querier) (TaskDetail, error) {
		cur, err := s.lockTask(ctx, q, actor, id)
		if err != nil {
			return TaskDetail{}, err
		}
		if cur.Status != "pending" && cur.Status != "in_progress" && cur.Status != "returned" {
			return TaskDetail{}, ErrTransition
		}
		team, err := cleanHelpers(ctx, q, actor.TenantID, cur.PropertyID, cur.AssigneeID, in.Helpers)
		if err != nil {
			return TaskDetail{}, err
		}
		if err := saveHelpers(ctx, q, id, &actor.UserID, team); err != nil {
			return TaskDetail{}, err
		}
		if err := s.teamChanged(ctx, q, cur); err != nil {
			return TaskDetail{}, err
		}
		if _, err := q.Exec(ctx, `UPDATE tasks SET updated_at = now() WHERE id = $1`, id); err != nil {
			return TaskDetail{}, err
		}
		t, err := s.byID(ctx, q, id)
		if err != nil {
			return TaskDetail{}, err
		}
		if err := s.publishTeam(ctx, q, actor.TenantID, &actor.UserID, cur.Helpers, t); err != nil {
			return TaskDetail{}, err
		}
		if err := audit.Record(ctx, q, audit.Entry{
			Actor: &actor.UserID, Action: "task.team_changed", Entity: "task", EntityID: &id, PropertyID: &cur.PropertyID,
			Before: map[string]any{"team": teamSummary(cur.Helpers)}, After: map[string]any{"team": teamSummary(t.Helpers)},
		}); err != nil {
			return TaskDetail{}, err
		}
		return s.fresh(ctx, q, actor, id)
	})
}

// fresh relee la tarea con su detalle.
func (s *Service) fresh(ctx context.Context, q database.Querier, actor authz.Actor, id uuid.UUID) (TaskDetail, error) {
	t, err := s.byID(ctx, q, id)
	if err != nil {
		return TaskDetail{}, err
	}
	return s.detail(ctx, q, actor, t)
}

// MyPart empieza o termina la parte de quien consulta y con eso mide su
// tiempo. Terminarla exige sus puntos y sus fotos. El encargado de un equipo
// tambien la usa, para que no se le cuente la espera por los demas.
func (s *Service) MyPart(ctx context.Context, actor authz.Actor, id uuid.UUID, in TaskPart) (TaskDetail, error) {
	return database.InTxValue(ctx, s.db, func(q database.Querier) (TaskDetail, error) {
		cur, err := s.lockTask(ctx, q, actor, id)
		if err != nil {
			return TaskDetail{}, err
		}
		h, ok := cur.helper(actor.UserID)
		if !ok && (len(cur.Helpers) == 0 || !sameID(cur.AssigneeID, &actor.UserID)) {
			return TaskDetail{}, ErrNotHelper
		}
		if cur.Status != "in_progress" {
			return TaskDetail{}, ErrTransition
		}
		at := s.moment(in.At)
		if !ok {
			// El encargado: solo su tiempo; la tarea la termina al cerrarla.
			if in.Done {
				err = stopWork(ctx, q, id, actor.UserID, at)
			} else {
				err = startWork(ctx, q, cur, actor.UserID, at)
			}
			if err != nil {
				return TaskDetail{}, err
			}
			return s.fresh(ctx, q, actor, id)
		}
		if !in.Done {
			if err := startWork(ctx, q, cur, actor.UserID, at); err != nil {
				return TaskDetail{}, err
			}
		}
		if (h.DoneAt != nil) == in.Done {
			return s.detail(ctx, q, actor, cur)
		}
		if in.Done {
			if own := cur.ownSections(h); len(own) > 0 {
				if err := checklistReady(ctx, q, id, own); err != nil {
					return TaskDetail{}, err
				}
			}
		}
		if _, err := q.Exec(ctx, `
			UPDATE task_helpers SET done_at = CASE WHEN $3 THEN now() END WHERE task_id = $1 AND user_id = $2`,
			id, actor.UserID, in.Done); err != nil {
			return TaskDetail{}, err
		}
		if _, err := q.Exec(ctx, `UPDATE tasks SET updated_at = now() WHERE id = $1`, id); err != nil {
			return TaskDetail{}, err
		}
		if !in.Done {
			return s.fresh(ctx, q, actor, id)
		}
		if err := stopWork(ctx, q, id, actor.UserID, at); err != nil {
			return TaskDetail{}, err
		}
		if err := addEvent(ctx, q, id, "part_done", &actor.UserID, map[string]any{"areas": summary(h.Areas)}); err != nil {
			return TaskDetail{}, err
		}
		t, err := s.byID(ctx, q, id)
		if err != nil {
			return TaskDetail{}, err
		}
		if err := s.bus.Publish(ctx, q, events.Event{Type: EventPartDone, TenantID: actor.TenantID, ActorID: &actor.UserID,
			Data: TaskEvent{Task: t, Helper: &h}}); err != nil {
			return TaskDetail{}, err
		}
		return s.detail(ctx, q, actor, t)
	})
}

// --- Checklist propio de la tarea ------------------------------------------------------

// cleanItems recorta los puntos; antes y despues implica foto.
func cleanItems(in []TaskItemInput) ([]TaskItemInput, error) {
	out := make([]TaskItemInput, 0, len(in))
	for i, it := range in {
		section := strings.Join(strings.Fields(it.Section), " ")
		text := strings.Join(strings.Fields(it.Text), " ")
		if section == "" || text == "" {
			return nil, ErrInvalidItem.WithField(fmt.Sprintf("body.items[%d]", i))
		}
		out = append(out, TaskItemInput{Section: section, Text: text,
			RequiresPhoto: it.RequiresPhoto || it.RequiresBeforeAfter, RequiresBeforeAfter: it.RequiresBeforeAfter})
	}
	return out, nil
}

func insertItems(ctx context.Context, q database.Querier, taskID uuid.UUID, items []TaskItemInput) error {
	for i, it := range items {
		if _, err := q.Exec(ctx, `
			INSERT INTO task_checklist_items (task_id, section, position, text, requires_photo, requires_before_after)
			VALUES ($1, $2, $3, $4, $5, $6)`, taskID, it.Section, i+1, it.Text, it.RequiresPhoto, it.RequiresBeforeAfter); err != nil {
			return err
		}
	}
	return nil
}

// SetChecklist reemplaza los puntos de una tarea que aun no empieza: que se
// revisa y que puntos piden foto.
func (s *Service) SetChecklist(ctx context.Context, actor authz.Actor, id uuid.UUID, in TaskChecklist) (TaskDetail, error) {
	items, err := cleanItems(in.Items)
	if err != nil {
		return TaskDetail{}, err
	}
	return database.InTxValue(ctx, s.db, func(q database.Querier) (TaskDetail, error) {
		cur, err := s.lockTask(ctx, q, actor, id)
		if err != nil {
			return TaskDetail{}, err
		}
		if cur.Status != "pending" {
			return TaskDetail{}, ErrChecklistStarted
		}
		if _, err := q.Exec(ctx, `DELETE FROM task_checklist_items WHERE task_id = $1`, id); err != nil {
			return TaskDetail{}, err
		}
		if err := insertItems(ctx, q, id, items); err != nil {
			return TaskDetail{}, err
		}
		if _, err := q.Exec(ctx, `UPDATE tasks SET own_checklist = true, updated_at = now() WHERE id = $1`, id); err != nil {
			return TaskDetail{}, err
		}
		if err := addEvent(ctx, q, id, "checklist", &actor.UserID, map[string]any{"count": len(items)}); err != nil {
			return TaskDetail{}, err
		}
		if err := audit.Record(ctx, q, audit.Entry{
			Actor: &actor.UserID, Action: "task.checklist_changed", Entity: "task", EntityID: &id, PropertyID: &cur.PropertyID,
			After: map[string]any{"items": len(items)},
		}); err != nil {
			return TaskDetail{}, err
		}
		return s.fresh(ctx, q, actor, id)
	})
}

// DefaultChecklist son los puntos que copiaria una limpieza de la propiedad,
// para ajustarlos antes de crear la tarea.
func (s *Service) DefaultChecklist(ctx context.Context, actor authz.Actor, propertyID uuid.UUID) (TaskChecklist, error) {
	return database.InTxValue(ctx, s.db, func(q database.Querier) (TaskChecklist, error) {
		scope, err := authz.ResolvePropertyScope(ctx, q, actor)
		if err != nil {
			return TaskChecklist{}, err
		}
		if !scope.Allows(propertyID) {
			return TaskChecklist{}, ErrPropertyNotFound
		}
		rows, err := q.Query(ctx, `
			SELECT i.section, i.text, i.requires_photo, i.requires_before_after
			FROM checklist_template_items i
			WHERE i.template_id = (SELECT coalesce(p.checklist_template_id, (SELECT id FROM checklist_templates WHERE is_default LIMIT 1))
			                       FROM properties p WHERE p.id = $1 AND p.deleted_at IS NULL)
			ORDER BY i.position`, propertyID)
		if err != nil {
			return TaskChecklist{}, err
		}
		items, err := pgx.CollectRows(rows, pgx.RowToStructByName[TaskItemInput])
		if items == nil {
			items = []TaskItemInput{}
		}
		return TaskChecklist{Items: items}, err
	})
}
