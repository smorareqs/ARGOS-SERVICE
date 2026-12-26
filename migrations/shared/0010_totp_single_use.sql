-- Codigos de verificacion de un solo uso (2026-12-26): se guarda el ultimo
-- paso de 30 s aceptado; un codigo de ese paso o de uno anterior ya no sirve.

-- migrate:up
ALTER TABLE shared.users ADD COLUMN totp_last_step bigint;

-- migrate:down
ALTER TABLE shared.users DROP COLUMN totp_last_step;
