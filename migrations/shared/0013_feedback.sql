-- Boton de sugerencias (2026-12-27): las personas de una empresa cuentan que
-- mejorar o que fallo y cae en la consola de ARGOS (/plataforma/sugerencias) con
-- la ruta, lo ultimo que hicieron, los errores del servidor y una captura.
--
-- feedback_enabled lo prende la plataforma por empresa. No es una bandera de
-- `features`: esas las manda el plan contratado y cambian con el.
--
-- La captura vive en la tabla files de la empresa (clave tenants/{id}/feedback/...)
-- y se borra a los 90 dias; aqui queda su clave para firmarla desde la consola.

-- migrate:up
ALTER TABLE shared.tenants ADD COLUMN feedback_enabled boolean NOT NULL DEFAULT false;

CREATE TABLE shared.feedback (
    id                    uuid         NOT NULL DEFAULT gen_random_uuid(),
    tenant_id             uuid         NOT NULL,
    user_id               uuid,
    role_name             varchar(120) NOT NULL DEFAULT '',
    title                 varchar(120) NOT NULL,
    description           text         NOT NULL,
    status                varchar(16)  NOT NULL DEFAULT 'new',
    route                 varchar(500) NOT NULL DEFAULT '',
    screen                varchar(200) NOT NULL DEFAULT '',
    context               jsonb        NOT NULL DEFAULT '{}',
    activity              jsonb        NOT NULL DEFAULT '[]',
    server_log            jsonb        NOT NULL DEFAULT '[]',
    error_count           integer      NOT NULL DEFAULT 0,
    screenshot_key        varchar(512),
    screenshot_expires_at timestamptz,
    handled_by            uuid,
    handled_at            timestamptz,
    created_at            timestamptz  NOT NULL DEFAULT now(),
    updated_at            timestamptz  NOT NULL DEFAULT now(),
    CONSTRAINT pk_feedback PRIMARY KEY (id),
    CONSTRAINT fk_feedback_tenant_id_tenants FOREIGN KEY (tenant_id)
        REFERENCES shared.tenants (id) ON DELETE CASCADE,
    CONSTRAINT fk_feedback_user_id_users FOREIGN KEY (user_id)
        REFERENCES shared.users (id) ON DELETE SET NULL,
    CONSTRAINT fk_feedback_handled_by_users FOREIGN KEY (handled_by)
        REFERENCES shared.users (id) ON DELETE SET NULL,
    CONSTRAINT ck_feedback_status CHECK (status IN ('new', 'reviewing', 'done', 'dismissed'))
);
CREATE INDEX ix_shared_feedback_created_at_id ON shared.feedback (created_at DESC, id DESC);
CREATE INDEX ix_shared_feedback_tenant_id ON shared.feedback (tenant_id);
CREATE INDEX ix_shared_feedback_user_id_created_at ON shared.feedback (user_id, created_at);

-- migrate:down
DROP TABLE IF EXISTS shared.feedback;
ALTER TABLE shared.tenants DROP COLUMN feedback_enabled;
