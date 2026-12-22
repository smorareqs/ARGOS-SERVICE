-- Areas de tarea (APP/docs/plans/fase07.md §2 y §4.1, parte de Persona A).
-- Desde la fase 7 una tarea solo se ve o se gestiona con el permiso de su
-- area: tasks.housekeeping (limpiezas e inspecciones) o tasks.maintenance.
-- Los roles de sistema toman sus areas de la matriz en codigo
-- (authz.SystemRoles, que aplica `argos migrate up`); aqui solo se cuidan los
-- roles personalizados: los que ya tenian algun permiso de tareas reciben las
-- dos areas, asi nadie deja de ver lo que veia. Sube permissions_version para
-- que las sesiones abiertas relean sus permisos.

-- migrate:up
WITH custom AS (
    SELECT DISTINCT r.id
    FROM shared.roles r
    JOIN shared.role_permissions rp ON rp.role_id = r.id
    WHERE NOT r.is_system AND rp.permission LIKE 'tasks.%'
), granted AS (
    INSERT INTO shared.role_permissions (role_id, permission)
    SELECT c.id, a.permission
    FROM custom c
    CROSS JOIN (VALUES ('tasks.housekeeping'), ('tasks.maintenance')) AS a (permission)
    ON CONFLICT DO NOTHING
    RETURNING role_id
)
UPDATE shared.roles SET permissions_version = permissions_version + 1, updated_at = now()
WHERE id IN (SELECT DISTINCT role_id FROM granted);

-- migrate:down
DELETE FROM shared.role_permissions rp
USING shared.roles r
WHERE r.id = rp.role_id AND NOT r.is_system
  AND rp.permission IN ('tasks.housekeeping', 'tasks.maintenance');
