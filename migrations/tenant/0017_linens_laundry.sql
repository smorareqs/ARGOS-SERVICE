-- Blancos y control de sucios (inventario, Persona B).
--
-- * `inventory_items.washable`: el articulo se ensucia y se lava (blancos por
--   defecto). Solo lo lavable entra al control de sucios.
-- * `inventory_soiled`: por bodega y articulo, cuanto esta sucio y cuanto esta
--   en lavanderia. No cuenta como existencia disponible (`inventory_stock`).
-- * `inventory_purchases`: compras con fecha, lugar y factura; sus articulos
--   con precio unitario en `inventory_purchase_items`. Cada linea genera una
--   entrada a la bodega. Las facturas son `files` (entity_type
--   'inventory_purchase').
-- * `inventory_movements.type` suma: soiled (limpio o custodia -> sucio), wash
--   (sucio -> lavanderia), clean (vuelve limpio a la bodega) y discard (baja
--   por mancha o dano).

-- migrate:up
ALTER TABLE inventory_items ADD COLUMN washable boolean NOT NULL DEFAULT false;
UPDATE inventory_items SET washable = true WHERE category = 'linens';

CREATE TABLE inventory_soiled (
    warehouse_id uuid          NOT NULL,
    item_id      uuid          NOT NULL,
    dirty        numeric(12,3) NOT NULL DEFAULT 0,
    washing      numeric(12,3) NOT NULL DEFAULT 0,
    updated_at   timestamptz   NOT NULL DEFAULT now(),
    CONSTRAINT pk_inventory_soiled PRIMARY KEY (warehouse_id, item_id),
    CONSTRAINT fk_inventory_soiled_warehouse_id_warehouses FOREIGN KEY (warehouse_id) REFERENCES warehouses (id) ON DELETE CASCADE,
    CONSTRAINT fk_inventory_soiled_item_id_inventory_items FOREIGN KEY (item_id) REFERENCES inventory_items (id) ON DELETE CASCADE,
    CONSTRAINT ck_inventory_soiled_dirty CHECK (dirty >= 0),
    CONSTRAINT ck_inventory_soiled_washing CHECK (washing >= 0)
);
CREATE INDEX ix_inventory_soiled_item_id ON inventory_soiled (item_id);

CREATE TABLE inventory_purchases (
    id             uuid         NOT NULL DEFAULT gen_random_uuid(),
    warehouse_id   uuid         NOT NULL,
    purchased_on   date         NOT NULL,
    supplier       varchar(128) NOT NULL,
    invoice_number varchar(64),
    notes          text,
    created_by     uuid,
    voided_by      uuid,
    voided_at      timestamptz,
    created_at     timestamptz  NOT NULL DEFAULT now(),
    updated_at     timestamptz  NOT NULL DEFAULT now(),
    CONSTRAINT pk_inventory_purchases PRIMARY KEY (id),
    CONSTRAINT fk_inventory_purchases_warehouse_id_warehouses FOREIGN KEY (warehouse_id) REFERENCES warehouses (id),
    CONSTRAINT fk_inventory_purchases_created_by_users FOREIGN KEY (created_by) REFERENCES shared.users (id) ON DELETE SET NULL,
    CONSTRAINT fk_inventory_purchases_voided_by_users FOREIGN KEY (voided_by) REFERENCES shared.users (id) ON DELETE SET NULL
);
CREATE INDEX ix_inventory_purchases_purchased_on ON inventory_purchases (purchased_on DESC);

CREATE TABLE inventory_purchase_items (
    id          uuid          NOT NULL DEFAULT gen_random_uuid(),
    purchase_id uuid          NOT NULL,
    position    integer       NOT NULL,
    item_id     uuid          NOT NULL,
    quantity    numeric(12,3) NOT NULL,
    unit_cost   numeric(12,2) NOT NULL,
    CONSTRAINT pk_inventory_purchase_items PRIMARY KEY (id),
    CONSTRAINT fk_inventory_purchase_items_purchase_id_inventory_purchases FOREIGN KEY (purchase_id)
        REFERENCES inventory_purchases (id) ON DELETE CASCADE,
    CONSTRAINT fk_inventory_purchase_items_item_id_inventory_items FOREIGN KEY (item_id) REFERENCES inventory_items (id),
    CONSTRAINT ck_inventory_purchase_items_quantity CHECK (quantity > 0),
    CONSTRAINT ck_inventory_purchase_items_unit_cost CHECK (unit_cost >= 0)
);
CREATE INDEX ix_inventory_purchase_items_purchase_id ON inventory_purchase_items (purchase_id);
CREATE INDEX ix_inventory_purchase_items_item_id ON inventory_purchase_items (item_id);

ALTER TABLE inventory_movements DROP CONSTRAINT ck_inventory_movements_type;
ALTER TABLE inventory_movements ADD CONSTRAINT ck_inventory_movements_type CHECK (type IN (
    'entry', 'checkout', 'return', 'transfer', 'adjustment', 'consumption', 'soiled', 'wash', 'clean', 'discard'));

-- migrate:down
DELETE FROM inventory_movements WHERE type IN ('soiled', 'wash', 'clean', 'discard');
ALTER TABLE inventory_movements DROP CONSTRAINT ck_inventory_movements_type;
ALTER TABLE inventory_movements ADD CONSTRAINT ck_inventory_movements_type CHECK (type IN (
    'entry', 'checkout', 'return', 'transfer', 'adjustment', 'consumption'));
DROP TABLE inventory_purchase_items;
DROP TABLE inventory_purchases;
DROP TABLE inventory_soiled;
ALTER TABLE inventory_items DROP COLUMN washable;
