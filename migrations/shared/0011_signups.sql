-- Alta de empresas desde la pagina publica (2026-12-26): quien se registra
-- confirma su correo con un codigo antes de que exista su cuenta o su empresa.
-- La fila vive un dia como maximo (retention la borra) y la contrasena, ya
-- cifrada, se quita en cuanto se usa.
--
-- existing_account: el correo ya tenia cuenta. La respuesta es la misma, pero
-- ningun codigo sirve y el correo le dice que inicie sesion.

-- migrate:up
CREATE TABLE shared.signups (
    id               uuid         NOT NULL DEFAULT gen_random_uuid(),
    email            varchar(254) NOT NULL,
    full_name        varchar(255) NOT NULL,
    company          varchar(255) NOT NULL,
    password_hash    varchar(255),
    plan_key         varchar(32)  NOT NULL,
    timezone         varchar(64)  NOT NULL DEFAULT '',
    language         varchar(8)   NOT NULL,
    code_hash        char(64)     NOT NULL,
    attempts         smallint     NOT NULL DEFAULT 0,
    existing_account boolean      NOT NULL DEFAULT false,
    ip               varchar(64)  NOT NULL DEFAULT '',
    expires_at       timestamptz  NOT NULL,
    verified_at      timestamptz,
    created_at       timestamptz  NOT NULL DEFAULT now(),
    CONSTRAINT pk_signups PRIMARY KEY (id)
);
CREATE INDEX ix_shared_signups_created_at ON shared.signups (created_at);

-- migrate:down
DROP TABLE IF EXISTS shared.signups;
