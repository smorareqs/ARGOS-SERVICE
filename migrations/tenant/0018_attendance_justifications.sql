-- Llegadas tarde con justificacion (pedido del cliente, 2026-12-22).
--
-- * attendance_records guarda, al marcar, la entrada que le tocaba segun su
--   turno de ese dia (cuadro armado, cambio de turno, rotacion u horario
--   semanal) y si llego tarde. Asi cambiar el horario despues no convierte en
--   tarde un marcaje viejo. En los marcajes anteriores a esta migracion `late`
--   y `off_schedule` quedan en NULL y se calculan con el horario semanal, como
--   antes.
-- * attendance_justifications: por que llego tarde. Una por marcaje; la decide
--   quien tenga hr.attendance.review.

-- migrate:up
ALTER TABLE attendance_records ADD COLUMN scheduled_start_at timestamptz;
ALTER TABLE attendance_records ADD COLUMN late boolean;
ALTER TABLE attendance_records ADD COLUMN off_schedule boolean;

CREATE TABLE attendance_justifications (
    id            uuid        NOT NULL DEFAULT gen_random_uuid(),
    record_id     uuid        NOT NULL,
    reason        varchar(16) NOT NULL,
    note          text        NOT NULL,
    status        varchar(8)  NOT NULL DEFAULT 'pending',
    decided_by    uuid,
    decided_at    timestamptz,
    decision_note text,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT pk_attendance_justifications PRIMARY KEY (id),
    CONSTRAINT uq_attendance_justifications_record_id UNIQUE (record_id),
    CONSTRAINT fk_attendance_justifications_record_id_attendance_records FOREIGN KEY (record_id)
        REFERENCES attendance_records (id) ON DELETE CASCADE,
    CONSTRAINT fk_attendance_justifications_decided_by_users FOREIGN KEY (decided_by)
        REFERENCES shared.users (id) ON DELETE SET NULL,
    CONSTRAINT ck_attendance_justifications_reason
        CHECK (reason IN ('traffic', 'transport', 'medical', 'family', 'weather', 'work', 'other')),
    CONSTRAINT ck_attendance_justifications_status CHECK (status IN ('pending', 'accepted', 'rejected')),
    CONSTRAINT ck_attendance_justifications_decided CHECK ((status = 'pending') = (decided_at IS NULL))
);
CREATE INDEX ix_attendance_justifications_status_created_at ON attendance_justifications (status, created_at);

-- migrate:down
DROP TABLE attendance_justifications;
ALTER TABLE attendance_records DROP COLUMN off_schedule;
ALTER TABLE attendance_records DROP COLUMN late;
ALTER TABLE attendance_records DROP COLUMN scheduled_start_at;
