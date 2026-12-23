-- Evaluaciones del personal (APP/docs/plans/fase07.md §4.8, parte de Persona
-- A). El cliente evalua en papel: desempeño semanal, actitud, calidad de
-- limpieza y de lavanderia. Cada empresa tiene sus formatos; ARGOS ofrece esos
-- cuatro como plantillas (internal/modules/evaluations/catalog) que se copian.
--
-- * evaluation_templates: los formatos de la empresa. definition (jsonb) es
--   el contenido completo: escala, secciones con sus puntos y niveles del
--   resultado. Se lee y se guarda entero; el modulo valida su forma.
--   catalog_key: plantilla de ARGOS de la que salio (null = propia).
-- * evaluations: una evaluacion hecha. Guarda copia del nombre y del formato
--   (definition), asi editar o borrar la plantilla no cambia lo ya evaluado.
--   - score/max_score: suma de los puntos calificados y su maximo.
--   - result_label/result_tone: nivel alcanzado (null si el formato no tiene).
--   - shared: el colaborador la ve y da su acuse; si no, es interna.

-- migrate:up
CREATE TABLE evaluation_templates (
    id          uuid         NOT NULL DEFAULT gen_random_uuid(),
    name        varchar(128) NOT NULL,
    description varchar(500),
    catalog_key varchar(64),
    definition  jsonb        NOT NULL,
    created_by  uuid,
    created_at  timestamptz  NOT NULL DEFAULT now(),
    updated_at  timestamptz  NOT NULL DEFAULT now(),
    CONSTRAINT pk_evaluation_templates PRIMARY KEY (id),
    CONSTRAINT fk_evaluation_templates_created_by_users FOREIGN KEY (created_by)
        REFERENCES shared.users (id) ON DELETE SET NULL
);
CREATE UNIQUE INDEX uq_evaluation_templates_name ON evaluation_templates (lower(name));

CREATE TABLE evaluations (
    id                   uuid         NOT NULL DEFAULT gen_random_uuid(),
    template_id          uuid,
    template_name        varchar(128) NOT NULL,
    definition           jsonb        NOT NULL,
    employee_id          uuid         NOT NULL,
    evaluator_id         uuid,
    property_id          uuid,
    evaluated_on         date         NOT NULL,
    answers              jsonb        NOT NULL,
    score                smallint     NOT NULL,
    max_score            smallint     NOT NULL,
    result_label         varchar(64),
    result_tone          varchar(16),
    shared               boolean      NOT NULL DEFAULT false,
    acknowledged_at      timestamptz,
    acknowledgement_note text,
    created_at           timestamptz  NOT NULL DEFAULT now(),
    updated_at           timestamptz  NOT NULL DEFAULT now(),
    CONSTRAINT pk_evaluations PRIMARY KEY (id),
    CONSTRAINT fk_evaluations_template_id_evaluation_templates FOREIGN KEY (template_id)
        REFERENCES evaluation_templates (id) ON DELETE SET NULL,
    CONSTRAINT fk_evaluations_employee_id_employees FOREIGN KEY (employee_id) REFERENCES employees (id),
    CONSTRAINT fk_evaluations_evaluator_id_users FOREIGN KEY (evaluator_id)
        REFERENCES shared.users (id) ON DELETE SET NULL,
    CONSTRAINT fk_evaluations_property_id_properties FOREIGN KEY (property_id)
        REFERENCES properties (id) ON DELETE SET NULL,
    CONSTRAINT ck_evaluations_score CHECK (score >= 0 AND max_score > 0 AND score <= max_score),
    CONSTRAINT ck_evaluations_result_tone CHECK (result_tone IN ('success', 'warning', 'danger')),
    CONSTRAINT ck_evaluations_acknowledged CHECK (shared OR acknowledged_at IS NULL)
);
CREATE INDEX ix_evaluations_employee_id ON evaluations (employee_id, evaluated_on DESC);
CREATE INDEX ix_evaluations_created_at ON evaluations (created_at DESC, id DESC);

-- migrate:down
DROP TABLE evaluations;
DROP TABLE evaluation_templates;
