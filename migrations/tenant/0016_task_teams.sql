-- Tareas en equipo, checklist propio y plantillas de tareas (pedido del
-- cliente del 2026-12-22, APP/docs/plans/fase08.md).
--
-- * `tasks.assigned_to` sigue siendo el encargado general (nomina, metricas y
--   custodia no cambian). `task_helpers` son los subempleados, cada uno con
--   las areas que le puso la supervision. Un area que se llama igual que una
--   seccion del checklist le reparte esos puntos.
-- * `tasks.title`: nombre propio de la tarea ("Preparar cuna"); sin el, se
--   muestra el tipo.
-- * `tasks.own_checklist`: sus puntos se escribieron para ella (aunque queden
--   vacios), asi que no se copia el checklist de la propiedad.
-- * `task_checklist_items.done_by`: quien marco el punto.
-- * `task_templates`: tareas comunes ya armadas. `items` y `helpers` guardan lo
--   mismo que se manda en POST /tasks.

-- migrate:up
ALTER TABLE tasks ADD COLUMN title varchar(128);
ALTER TABLE tasks ADD COLUMN own_checklist boolean NOT NULL DEFAULT false;

ALTER TABLE task_checklist_items ADD COLUMN done_by uuid;
ALTER TABLE task_checklist_items ADD CONSTRAINT fk_task_checklist_items_done_by_users
    FOREIGN KEY (done_by) REFERENCES shared.users (id) ON DELETE SET NULL;

CREATE TABLE task_helpers (
    task_id    uuid        NOT NULL,
    user_id    uuid        NOT NULL,
    areas      text[]      NOT NULL DEFAULT '{}',
    position   integer     NOT NULL,
    done_at    timestamptz,
    added_by   uuid,
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT pk_task_helpers PRIMARY KEY (task_id, user_id),
    CONSTRAINT fk_task_helpers_task_id_tasks FOREIGN KEY (task_id) REFERENCES tasks (id) ON DELETE CASCADE,
    CONSTRAINT fk_task_helpers_user_id_users FOREIGN KEY (user_id) REFERENCES shared.users (id) ON DELETE CASCADE,
    CONSTRAINT fk_task_helpers_added_by_users FOREIGN KEY (added_by) REFERENCES shared.users (id) ON DELETE SET NULL
);
CREATE INDEX ix_task_helpers_user_id ON task_helpers (user_id);

ALTER TABLE task_events DROP CONSTRAINT ck_task_events_type;
ALTER TABLE task_events ADD CONSTRAINT ck_task_events_type CHECK (type IN ('created', 'assigned', 'reassigned',
    'rescheduled', 'started', 'checkpoint', 'finished', 'validated', 'returned', 'cancelled', 'late', 'discrepancy',
    'consumption', 'team', 'part_done', 'checklist'));

CREATE TABLE task_templates (
    id           uuid         NOT NULL DEFAULT gen_random_uuid(),
    name         varchar(128) NOT NULL,
    kind         varchar(24)  NOT NULL,
    priority     varchar(8)   NOT NULL DEFAULT 'normal',
    window_start time         NOT NULL,
    window_end   time         NOT NULL,
    notes        text,
    assignee_id  uuid,
    helpers      jsonb        NOT NULL DEFAULT '[]',
    items        jsonb        NOT NULL DEFAULT '[]',
    times_used   integer      NOT NULL DEFAULT 0,
    created_by   uuid,
    created_at   timestamptz  NOT NULL DEFAULT now(),
    updated_at   timestamptz  NOT NULL DEFAULT now(),
    CONSTRAINT pk_task_templates PRIMARY KEY (id),
    CONSTRAINT fk_task_templates_assignee_id_users FOREIGN KEY (assignee_id) REFERENCES shared.users (id) ON DELETE SET NULL,
    CONSTRAINT fk_task_templates_created_by_users FOREIGN KEY (created_by) REFERENCES shared.users (id) ON DELETE SET NULL,
    CONSTRAINT ck_task_templates_kind CHECK (kind IN ('checkout_cleaning', 'deep_cleaning', 'touch_up', 'inspection', 'maintenance')),
    CONSTRAINT ck_task_templates_priority CHECK (priority IN ('normal', 'high')),
    CONSTRAINT ck_task_templates_window CHECK (window_start < window_end)
);
CREATE UNIQUE INDEX uq_task_templates_name ON task_templates (lower(name));

-- migrate:down
DROP TABLE task_templates;
DELETE FROM task_events WHERE type IN ('team', 'part_done', 'checklist');
ALTER TABLE task_events DROP CONSTRAINT ck_task_events_type;
ALTER TABLE task_events ADD CONSTRAINT ck_task_events_type CHECK (type IN ('created', 'assigned', 'reassigned',
    'rescheduled', 'started', 'checkpoint', 'finished', 'validated', 'returned', 'cancelled', 'late', 'discrepancy',
    'consumption'));
DROP TABLE task_helpers;
ALTER TABLE task_checklist_items DROP COLUMN done_by;
ALTER TABLE tasks DROP COLUMN own_checklist;
ALTER TABLE tasks DROP COLUMN title;
