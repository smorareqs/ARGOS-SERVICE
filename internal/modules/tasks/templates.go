package tasks

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/modules/audit"
	"github.com/smorareqs/argos-service/internal/modules/authz"
)

// Plantillas de tareas: las comunes quedan armadas (tipo, horario, equipo y
// checklist con sus fotos) y se crean eligiendo solo la propiedad y el dia.

const selectTemplate = `
	SELECT id, name, kind, priority, to_char(window_start, 'HH24:MI') AS start, to_char(window_end, 'HH24:MI') AS "end",
	       notes, assignee_id, helpers, items, times_used, updated_at
	FROM task_templates`

// ListTemplates devuelve las plantillas, las mas usadas primero.
func (s *Service) ListTemplates(ctx context.Context) ([]TaskTemplateRead, error) {
	return database.InTxValue(ctx, s.db, func(q database.Querier) ([]TaskTemplateRead, error) {
		rows, err := q.Query(ctx, selectTemplate+` ORDER BY times_used DESC, lower(name)`)
		if err != nil {
			return nil, err
		}
		list, err := pgx.CollectRows(rows, pgx.RowToStructByName[TaskTemplateRead])
		if list == nil {
			list = []TaskTemplateRead{}
		}
		return list, err
	})
}

func templateByID(ctx context.Context, q database.Querier, id uuid.UUID) (TaskTemplateRead, error) {
	rows, err := q.Query(ctx, selectTemplate+` WHERE id = $1`, id)
	if err != nil {
		return TaskTemplateRead{}, err
	}
	t, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[TaskTemplateRead])
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskTemplateRead{}, ErrTemplateNotFound
	}
	return t, err
}

// useTemplate lee la plantilla con la que se crea una tarea y cuenta su uso.
func useTemplate(ctx context.Context, q database.Querier, id uuid.UUID) (TaskTemplateRead, error) {
	t, err := templateByID(ctx, q, id)
	if errors.Is(err, ErrTemplateNotFound) {
		return t, ErrTemplateNotFound.WithField("body.template_id")
	}
	if err != nil {
		return t, err
	}
	_, err = q.Exec(ctx, `UPDATE task_templates SET times_used = times_used + 1 WHERE id = $1`, id)
	return t, err
}

// SaveTemplate crea la plantilla (id nil) o la reemplaza.
func (s *Service) SaveTemplate(ctx context.Context, actor authz.Actor, id *uuid.UUID, in TaskTemplateInput) (TaskTemplateRead, error) {
	name := strings.Join(strings.Fields(in.Name), " ")
	if name == "" {
		return TaskTemplateRead{}, ErrTemplateName.WithField("body.name")
	}
	if in.Start >= in.End {
		return TaskTemplateRead{}, ErrInvalidWindow.WithField("body.end")
	}
	priority := in.Priority
	if priority == "" {
		priority = "normal"
	}
	if len(in.Helpers) > 0 && in.AssigneeID == nil {
		return TaskTemplateRead{}, ErrLeadRequired.WithField("body.assignee_id")
	}
	helpers, err := tidyHelpers(in.AssigneeID, in.Helpers)
	if err != nil {
		return TaskTemplateRead{}, err
	}
	items, err := cleanItems(in.Items)
	if err != nil {
		return TaskTemplateRead{}, err
	}
	return database.InTxValue(ctx, s.db, func(q database.Querier) (TaskTemplateRead, error) {
		var taken bool
		if err := q.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM task_templates WHERE lower(name) = lower($1) AND ($2::uuid IS NULL OR id <> $2))`,
			name, id).Scan(&taken); err != nil {
			return TaskTemplateRead{}, err
		}
		if taken {
			return TaskTemplateRead{}, ErrTemplateTaken.WithField("body.name")
		}
		if err := s.validPeople(ctx, q, actor.TenantID, in.AssigneeID, helpers); err != nil {
			return TaskTemplateRead{}, err
		}
		action := "task_template.updated"
		var saved uuid.UUID
		if id == nil {
			action = "task_template.created"
			err = q.QueryRow(ctx, `
				INSERT INTO task_templates (name, kind, priority, window_start, window_end, notes, assignee_id, helpers, items, created_by)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING id`,
				name, in.Type, priority, in.Start, in.End, trimmed(in.Notes), in.AssigneeID, helpers, items, actor.UserID).Scan(&saved)
		} else {
			err = q.QueryRow(ctx, `
				UPDATE task_templates SET name = $2, kind = $3, priority = $4, window_start = $5, window_end = $6, notes = $7,
				       assignee_id = $8, helpers = $9, items = $10, updated_at = now()
				WHERE id = $1 RETURNING id`,
				*id, name, in.Type, priority, in.Start, in.End, trimmed(in.Notes), in.AssigneeID, helpers, items).Scan(&saved)
			if errors.Is(err, pgx.ErrNoRows) {
				return TaskTemplateRead{}, ErrTemplateNotFound
			}
		}
		if err != nil {
			return TaskTemplateRead{}, err
		}
		if err := audit.Record(ctx, q, audit.Entry{
			Actor: &actor.UserID, Action: action, Entity: "task_template", EntityID: &saved,
			After: map[string]any{"name": name, "kind": in.Type, "items": len(items), "helpers": len(helpers)},
		}); err != nil {
			return TaskTemplateRead{}, err
		}
		return templateByID(ctx, q, saved)
	})
}

// validPeople: el equipo sugerido son personas activas de la empresa que
// atienden tareas. La propiedad se revisa al crear cada tarea.
func (s *Service) validPeople(ctx context.Context, q database.Querier, tenantID uuid.UUID, lead *uuid.UUID, helpers []TaskHelperInput) error {
	ids := []uuid.UUID{}
	if lead != nil {
		ids = append(ids, *lead)
	}
	for _, h := range helpers {
		ids = append(ids, h.UserID)
	}
	var n int
	if err := q.QueryRow(ctx, `
		SELECT count(DISTINCT m.user_id)::int FROM shared.memberships m
		WHERE m.tenant_id = $1 AND m.user_id = ANY($2::uuid[]) AND m.status = 'active'
		  AND EXISTS (SELECT 1 FROM shared.role_permissions rp WHERE rp.role_id = m.role_id AND rp.permission = $3)`,
		tenantID, ids, string(authz.TasksExecute)).Scan(&n); err != nil {
		return err
	}
	if n != len(ids) {
		return ErrTemplatePeople.WithField("body.helpers")
	}
	return nil
}

// DeleteTemplate borra la plantilla; las tareas ya creadas no cambian.
func (s *Service) DeleteTemplate(ctx context.Context, actor authz.Actor, id uuid.UUID) error {
	return s.db.InTx(ctx, func(q database.Querier) error {
		var name string
		err := q.QueryRow(ctx, `DELETE FROM task_templates WHERE id = $1 RETURNING name`, id).Scan(&name)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTemplateNotFound
		}
		if err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Entry{
			Actor: &actor.UserID, Action: "task_template.deleted", Entity: "task_template", EntityID: &id,
			Before: map[string]any{"name": name},
		})
	})
}
