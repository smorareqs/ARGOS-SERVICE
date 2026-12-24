-- Idioma de cada persona (2026-12-23): la web y la app se ven en espanol o en
-- ingles, y los avisos y correos llegan en el idioma de quien los recibe.
-- NULL = todavia no eligio (se usa espanol).

-- migrate:up
ALTER TABLE shared.users
    ADD COLUMN language varchar(5) CHECK (language IN ('es', 'en'));

-- migrate:down
ALTER TABLE shared.users DROP COLUMN language;
