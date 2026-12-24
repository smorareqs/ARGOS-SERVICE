-- Frances (2026-12-23): tercer idioma de la web, la app, los avisos y los correos.

-- migrate:up
ALTER TABLE shared.users DROP CONSTRAINT users_language_check;
ALTER TABLE shared.users ADD CONSTRAINT users_language_check CHECK (language IN ('es', 'en', 'fr'));

-- migrate:down
UPDATE shared.users SET language = NULL WHERE language = 'fr';
ALTER TABLE shared.users DROP CONSTRAINT users_language_check;
ALTER TABLE shared.users ADD CONSTRAINT users_language_check CHECK (language IN ('es', 'en'));
