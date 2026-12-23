-- Desayuno y almuerzo dentro del marcaje (pedido del cliente, 2026-12-23).
--
-- * Una pausa de cada tipo por marcaje y a lo sumo una abierta. allowed_minutes
--   guarda el tiempo que daba la empresa al empezarla: cambiarlo despues no
--   convierte en excedida una pausa vieja.
-- * unfinished: no marco el regreso; se cerro con la salida.
-- * Las pausas no cambian worked_minutes ni la nomina.

-- migrate:up
CREATE TABLE attendance_breaks (
    id              uuid        NOT NULL DEFAULT gen_random_uuid(),
    record_id       uuid        NOT NULL,
    kind            varchar(16) NOT NULL,
    started_at      timestamptz NOT NULL,
    ended_at        timestamptz,
    allowed_minutes integer     NOT NULL,
    unfinished      boolean     NOT NULL DEFAULT false,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT pk_attendance_breaks PRIMARY KEY (id),
    CONSTRAINT uq_attendance_breaks_record_id_kind UNIQUE (record_id, kind),
    CONSTRAINT fk_attendance_breaks_record_id_attendance_records FOREIGN KEY (record_id)
        REFERENCES attendance_records (id) ON DELETE CASCADE,
    CONSTRAINT ck_attendance_breaks_kind CHECK (kind IN ('breakfast', 'lunch')),
    CONSTRAINT ck_attendance_breaks_range CHECK (ended_at IS NULL OR ended_at >= started_at),
    CONSTRAINT ck_attendance_breaks_allowed CHECK (allowed_minutes > 0)
);
CREATE UNIQUE INDEX uq_attendance_breaks_open ON attendance_breaks (record_id) WHERE ended_at IS NULL;

-- migrate:down
DROP TABLE attendance_breaks;
