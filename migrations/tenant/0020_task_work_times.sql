-- Tiempo de cada integrante de una tarea (pedido del cliente del 2026-12-23,
-- APP/docs/plans/fase08.md).
--
-- * `task_work`: tramos de trabajo por persona. `ended_at` nulo = trabajando.
--   `areas` es la foto de lo que tenia a cargo; `rework` marca el tiempo que
--   se le suma por una devolucion.
-- * `tasks.returned_areas` y `returned_to`: que areas se devolvieron y a
--   quienes les toca corregirlas. Vacios: se devolvio la tarea completa.

-- migrate:up
CREATE TABLE task_work (
    id         uuid        NOT NULL DEFAULT gen_random_uuid(),
    task_id    uuid        NOT NULL,
    user_id    uuid        NOT NULL,
    areas      text[]      NOT NULL DEFAULT '{}',
    rework     boolean     NOT NULL DEFAULT false,
    started_at timestamptz NOT NULL,
    ended_at   timestamptz,
    CONSTRAINT pk_task_work PRIMARY KEY (id),
    CONSTRAINT fk_task_work_task_id_tasks FOREIGN KEY (task_id) REFERENCES tasks (id) ON DELETE CASCADE,
    CONSTRAINT fk_task_work_user_id_users FOREIGN KEY (user_id) REFERENCES shared.users (id) ON DELETE CASCADE,
    CONSTRAINT ck_task_work_span CHECK (ended_at IS NULL OR ended_at >= started_at)
);
CREATE INDEX ix_task_work_task_id ON task_work (task_id, user_id);
CREATE UNIQUE INDEX uq_task_work_open ON task_work (task_id, user_id) WHERE ended_at IS NULL;

ALTER TABLE tasks ADD COLUMN returned_areas text[] NOT NULL DEFAULT '{}';
ALTER TABLE tasks ADD COLUMN returned_to uuid[] NOT NULL DEFAULT '{}';

-- migrate:down
ALTER TABLE tasks DROP COLUMN returned_to;
ALTER TABLE tasks DROP COLUMN returned_areas;
DROP TABLE task_work;
