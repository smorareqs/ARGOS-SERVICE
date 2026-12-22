-- Cuadro de turnos armado dia por dia (fase07.md §4.7). El cliente arma cada
-- semana en una hoja: una fila por colaborador, una columna por dia y en cada
-- celda un valor de su nomenclatura (dia completo, media jornada, descanso,
-- permiso, asueto, oficina, garita, otra propiedad), a veces con otro horario
-- o una nota ("repone 3 horas").
--
-- * roster_entries: lo armado para una persona en un dia. Manda sobre su
--   rotacion o su horario semanal; los cambios de turno y las ausencias
--   aprobadas se aplican encima.
--   - kind 'shift': trabaja; con un turno de la leyenda (shift_template_id) o
--     solo con horario. starts_at/ends_at cambian el horario del turno ese
--     dia (los dos o ninguno).
--   - kind 'rest' (descanso), 'leave' (permiso) y 'holiday' (asueto): no
--     trabaja; sin turno ni horario.
-- * shift_templates.color suma aqua, olive y slate para cubrir la
--   nomenclatura del cliente (otra propiedad, oficina y garita).

-- migrate:up
ALTER TABLE shift_templates DROP CONSTRAINT ck_shift_templates_color;
ALTER TABLE shift_templates ADD CONSTRAINT ck_shift_templates_color
    CHECK (color IN ('sun', 'sky', 'night', 'teal', 'terracotta', 'sage', 'sand', 'aqua', 'olive', 'slate'));

CREATE TABLE roster_entries (
    employee_id       uuid         NOT NULL,
    date              date         NOT NULL,
    kind              varchar(8)   NOT NULL,
    shift_template_id uuid,
    starts_at         time,
    ends_at           time,
    note              varchar(120),
    updated_by        uuid,
    created_at        timestamptz  NOT NULL DEFAULT now(),
    updated_at        timestamptz  NOT NULL DEFAULT now(),
    CONSTRAINT pk_roster_entries PRIMARY KEY (employee_id, date),
    CONSTRAINT fk_roster_entries_employee_id_employees FOREIGN KEY (employee_id)
        REFERENCES employees (id) ON DELETE CASCADE,
    CONSTRAINT fk_roster_entries_shift_template_id_shift_templates FOREIGN KEY (shift_template_id)
        REFERENCES shift_templates (id) ON DELETE RESTRICT,
    CONSTRAINT fk_roster_entries_updated_by_users FOREIGN KEY (updated_by)
        REFERENCES shared.users (id) ON DELETE SET NULL,
    CONSTRAINT ck_roster_entries_kind CHECK (kind IN ('shift', 'rest', 'leave', 'holiday')),
    CONSTRAINT ck_roster_entries_times CHECK ((starts_at IS NULL) = (ends_at IS NULL)),
    CONSTRAINT ck_roster_entries_shift CHECK (
        (kind = 'shift' AND (shift_template_id IS NOT NULL OR starts_at IS NOT NULL))
        OR (kind <> 'shift' AND shift_template_id IS NULL AND starts_at IS NULL))
);
CREATE INDEX ix_roster_entries_date ON roster_entries (date);
CREATE INDEX ix_roster_entries_shift_template_id ON roster_entries (shift_template_id)
    WHERE shift_template_id IS NOT NULL;

-- migrate:down
DROP TABLE roster_entries;
UPDATE shift_templates SET color = 'teal' WHERE color IN ('aqua', 'olive', 'slate');
ALTER TABLE shift_templates DROP CONSTRAINT ck_shift_templates_color;
ALTER TABLE shift_templates ADD CONSTRAINT ck_shift_templates_color
    CHECK (color IN ('sun', 'sky', 'night', 'teal', 'terracotta', 'sage', 'sand'));
