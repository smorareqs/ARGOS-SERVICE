-- Fase 7, Persona B (APP/docs/plans/fase07.md §4.5 y §4.6).
--
-- * Cola del dia por orden de salida: `tasks.ready_at` (desde cuando se puede
--   limpiar: el huesped ya salio) y `tasks.due_at` (cuando tiene que estar
--   lista: la siguiente llegada o el fin del dia).
-- * Adjuntos del chat: `message_attachments` (hasta 10 fotos o videos por
--   mensaje). `messages.file_id` se queda con el primero para que las apps ya
--   instaladas sigan viendo la foto en `file_url` y para no tocar
--   ck_messages_content.

-- migrate:up
ALTER TABLE tasks ADD COLUMN ready_at timestamptz;
ALTER TABLE tasks ADD COLUMN due_at timestamptz;
CREATE INDEX ix_tasks_scheduled_date_ready_at ON tasks (scheduled_date, ready_at);

CREATE TABLE message_attachments (
    message_id uuid     NOT NULL,
    file_id    uuid     NOT NULL,
    position   smallint NOT NULL,
    CONSTRAINT pk_message_attachments PRIMARY KEY (message_id, position),
    CONSTRAINT uq_message_attachments_file_id UNIQUE (file_id),
    CONSTRAINT ck_message_attachments_position CHECK (position BETWEEN 0 AND 9),
    CONSTRAINT fk_message_attachments_message_id_messages FOREIGN KEY (message_id)
        REFERENCES messages (id) ON DELETE CASCADE,
    CONSTRAINT fk_message_attachments_file_id_files FOREIGN KEY (file_id)
        REFERENCES files (id)
);

INSERT INTO message_attachments (message_id, file_id, position)
SELECT id, file_id, 0 FROM messages WHERE file_id IS NOT NULL;

-- migrate:down
DROP TABLE message_attachments;
DROP INDEX ix_tasks_scheduled_date_ready_at;
ALTER TABLE tasks DROP COLUMN due_at;
ALTER TABLE tasks DROP COLUMN ready_at;
