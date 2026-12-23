-- Configuracion por el administrador (APP/docs/plans/fase08.md §1 y §3).
--
-- * roles.base_permissions: NULL = el rol de sistema sigue la matriz de ARGOS.
--   Con valor, la empresa ajusto sus permisos y aqui queda la matriz que habia
--   al ajustarlo: `argos migrate up` la compara con la nueva y solo aplica lo
--   que ARGOS agrego o quito desde entonces, sin pisar lo que eligio la empresa.
-- * memberships.notification_sound: sonido propio de la persona en esa empresa
--   (solo cuenta si la empresa lo permite); NULL = el de la empresa.
-- * Quien ya podia cambiar la configuracion con un rol personalizado conserva
--   los colores y el logo, que ahora tienen su propio permiso.

-- migrate:up
ALTER TABLE shared.roles ADD COLUMN base_permissions text[];
ALTER TABLE shared.memberships ADD COLUMN notification_sound varchar(32);

WITH granted AS (
    INSERT INTO shared.role_permissions (role_id, permission)
    SELECT r.id, p.permission
    FROM shared.roles r
    JOIN shared.role_permissions rp ON rp.role_id = r.id AND rp.permission = 'tenant.settings'
    CROSS JOIN (VALUES ('settings.appearance'), ('settings.notifications')) AS p (permission)
    WHERE NOT r.is_system
    ON CONFLICT DO NOTHING
    RETURNING role_id
)
UPDATE shared.roles SET permissions_version = permissions_version + 1, updated_at = now()
WHERE id IN (SELECT DISTINCT role_id FROM granted);

-- migrate:down
DELETE FROM shared.role_permissions WHERE permission IN ('settings.appearance', 'settings.notifications');
ALTER TABLE shared.memberships DROP COLUMN notification_sound;
ALTER TABLE shared.roles DROP COLUMN base_permissions;
