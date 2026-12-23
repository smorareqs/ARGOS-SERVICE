-- Precios de los planes por definir (2026-12-22): los tres planes se sembraron
-- con precios de ejemplo que nadie acordo. Ahora un plan puede no tener precio
-- (NULL): se muestra "—" y no se emite ninguna factura hasta que la plataforma
-- lo escriba en Administracion ARGOS, Planes (W-P2).
--
-- Solo se borran los precios que siguen siendo los de ejemplo.

-- migrate:up
ALTER TABLE shared.plans
    ALTER COLUMN price_monthly DROP NOT NULL,
    ALTER COLUMN price_yearly DROP NOT NULL;

UPDATE shared.plans SET price_monthly = NULL, price_yearly = NULL, updated_at = now()
WHERE (key, price_monthly, price_yearly) IN (('inicio', 690, 6900), ('operacion', 1450, 14500), ('completo', 2900, 29000));

-- migrate:down
UPDATE shared.plans SET
    price_monthly = coalesce(price_monthly, CASE key WHEN 'inicio' THEN 690 WHEN 'operacion' THEN 1450 WHEN 'completo' THEN 2900 ELSE 0 END),
    price_yearly = coalesce(price_yearly, CASE key WHEN 'inicio' THEN 6900 WHEN 'operacion' THEN 14500 WHEN 'completo' THEN 29000 ELSE 0 END)
WHERE price_monthly IS NULL OR price_yearly IS NULL;

ALTER TABLE shared.plans
    ALTER COLUMN price_monthly SET NOT NULL,
    ALTER COLUMN price_yearly SET NOT NULL;
