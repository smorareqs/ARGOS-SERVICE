-- Roles de base que cada empresa puede ajustar (2026-12-27). `customized` marca
-- los que ya cambio: `argos migrate up` deja de sincronizarlos con la matriz en
-- codigo (authz.SystemRoles) hasta que la empresa los devuelva a como venian.
--
-- Una migracion que reparta un permiso nuevo a los roles existentes debe
-- cuidar los personalizados y tambien estos (NOT is_system OR customized).

-- migrate:up
ALTER TABLE shared.roles ADD COLUMN customized boolean NOT NULL DEFAULT false;

-- migrate:down
ALTER TABLE shared.roles DROP COLUMN customized;
