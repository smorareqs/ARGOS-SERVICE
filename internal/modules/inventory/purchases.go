package inventory

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/smorareqs/argos-service/internal/core/apperr"
	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/core/optional"
	"github.com/smorareqs/argos-service/internal/modules/audit"
	"github.com/smorareqs/argos-service/internal/modules/authz"
)

// Compras de inventario: fecha, lugar, precio y factura. Registrar una compra
// suma sus articulos a la bodega; anularla los resta.

const invoiceEntity = "inventory_purchase"

var (
	ErrPurchaseNotFound = apperr.New(apperr.KindNotFound, "La compra no existe.")
	ErrPurchaseVoided   = apperr.New(apperr.KindValidation, "Esa compra ya está anulada.")
	ErrPurchaseDate     = apperr.New(apperr.KindValidation, "La fecha de compra no es válida.")
	ErrPurchaseSupplier = apperr.New(apperr.KindValidation, "Escribe el lugar de compra.")
	ErrPurchaseItem     = apperr.New(apperr.KindValidation, "Elige un artículo o escribe uno nuevo.")
	ErrPurchaseUsed     = apperr.New(apperr.KindValidation, "No se puede anular: parte de lo comprado ya salió de la bodega.")
	ErrInvoiceFiles     = apperr.New(apperr.KindValidation, "La factura no es válida. Súbela de nuevo.")
)

// PurchaseLine es un articulo comprado.
type PurchaseLine struct {
	ItemID   uuid.UUID `json:"item_id" format:"uuid"`
	ItemName string    `json:"item_name"`
	Category string    `json:"category"`
	Unit     string    `json:"unit"`
	Qty      float64   `json:"qty"`
	UnitCost float64   `json:"unit_cost" doc:"Precio que costo cada uno."`
}

// PurchaseInvoice es una foto o PDF de la factura (URL con GET /files/{id}/url).
type PurchaseInvoice struct {
	ID          uuid.UUID `json:"id" format:"uuid"`
	ContentType string    `json:"content_type"`
}

// Purchase es una compra de inventario.
type Purchase struct {
	ID            uuid.UUID         `db:"id" json:"id" format:"uuid"`
	PurchasedOn   string            `db:"purchased_on" json:"purchased_on" format:"date"`
	Supplier      string            `db:"supplier" json:"supplier" doc:"Lugar de compra."`
	InvoiceNumber *string           `db:"invoice_number" json:"invoice_number" nullable:"true"`
	Note          *string           `db:"note" json:"note" nullable:"true"`
	WarehouseID   uuid.UUID         `db:"warehouse_id" json:"warehouse_id" format:"uuid"`
	Warehouse     string            `db:"warehouse" json:"warehouse"`
	Items         []PurchaseLine    `db:"items" json:"items"`
	Invoices      []PurchaseInvoice `db:"invoices" json:"invoices"`
	Total         float64           `db:"total" json:"total"`
	CreatedBy     *string           `db:"created_by" json:"created_by" nullable:"true"`
	CreatedAt     time.Time         `db:"created_at" json:"created_at"`
	VoidedAt      *time.Time        `db:"voided_at" json:"voided_at" nullable:"true"`
}

// PurchaseNewItem da de alta un articulo dentro de la compra.
type PurchaseNewItem struct {
	Name     string  `json:"name" minLength:"1" maxLength:"128"`
	Category string  `json:"category" enum:"linens,amenities,cleaning,kitchen,keys"`
	Unit     string  `json:"unit" minLength:"1" maxLength:"16"`
	Min      float64 `json:"min,omitempty" minimum:"0"`
}

// PurchaseLineCreate es un articulo de una compra nueva: item_id o new_item.
type PurchaseLineCreate struct {
	ItemID   *uuid.UUID       `json:"item_id,omitempty" format:"uuid" nullable:"true"`
	NewItem  *PurchaseNewItem `json:"new_item,omitempty"`
	Qty      float64          `json:"qty" exclusiveMinimum:"0" maximum:"99999"`
	UnitCost float64          `json:"unit_cost" minimum:"0" maximum:"9999999"`
}

// PurchaseCreate es el cuerpo de POST /inventory/purchases.
type PurchaseCreate struct {
	WarehouseID    *uuid.UUID           `json:"warehouse_id,omitempty" format:"uuid" nullable:"true" doc:"Vacio = la central."`
	PurchasedOn    string               `json:"purchased_on" format:"date"`
	Supplier       string               `json:"supplier" minLength:"1" maxLength:"128" doc:"Lugar de compra."`
	InvoiceNumber  *string              `json:"invoice_number,omitempty" maxLength:"64" nullable:"true"`
	Note           *string              `json:"note,omitempty" maxLength:"1000" nullable:"true"`
	InvoiceFileIDs []uuid.UUID          `json:"invoice_file_ids,omitempty" maxItems:"10" doc:"Archivos inventory/invoice ya subidos."`
	Items          []PurchaseLineCreate `json:"items" minItems:"1" maxItems:"50"`
}

// PurchaseUpdate es el cuerpo de PATCH /inventory/purchases/{id}. Las
// cantidades no se editan: se anula la compra y se registra otra.
type PurchaseUpdate struct {
	PurchasedOn       *string                `json:"purchased_on,omitempty" format:"date"`
	Supplier          *string                `json:"supplier,omitempty" minLength:"1" maxLength:"128"`
	InvoiceNumber     optional.Value[string] `json:"invoice_number,omitzero" maxLength:"64"`
	Note              optional.Value[string] `json:"note,omitzero" maxLength:"1000"`
	AddInvoiceFileIDs []uuid.UUID            `json:"add_invoice_file_ids,omitempty" maxItems:"10"`
}

// LinenRow es un blanco con su disponibilidad y su ultima compra.
type LinenRow struct {
	ItemID       uuid.UUID  `db:"item_id" json:"item_id" format:"uuid"`
	SKU          string     `db:"sku" json:"sku"`
	Name         string     `db:"name" json:"name"`
	Unit         string     `db:"unit" json:"unit"`
	Min          float64    `db:"min" json:"min"`
	Available    float64    `db:"available" json:"available" doc:"Limpio en bodegas."`
	Custody      float64    `db:"custody" json:"custody" doc:"En manos de colaboradores."`
	Dirty        float64    `db:"dirty" json:"dirty"`
	Washing      float64    `db:"washing" json:"washing"`
	LastCost     *float64   `db:"last_cost" json:"last_cost" nullable:"true" doc:"Precio de la ultima compra (solo con inventory.costs)."`
	LastSupplier *string    `db:"last_supplier" json:"last_supplier" nullable:"true"`
	LastDate     *string    `db:"last_date" json:"last_date" format:"date" nullable:"true"`
	LastPurchase *uuid.UUID `db:"last_purchase_id" json:"last_purchase_id" format:"uuid" nullable:"true"`
}

const selectPurchase = `
	SELECT p.id, to_char(p.purchased_on, 'YYYY-MM-DD') AS purchased_on, p.supplier, p.invoice_number, p.notes AS note,
	       p.warehouse_id, w.name AS warehouse,
	       coalesce((SELECT json_agg(json_build_object('item_id', l.item_id, 'item_name', i.name, 'category', i.category,
	                                 'unit', i.unit, 'qty', l.quantity::float8, 'unit_cost', l.unit_cost::float8)
	                                 ORDER BY l.position)
	                 FROM inventory_purchase_items l JOIN inventory_items i ON i.id = l.item_id
	                 WHERE l.purchase_id = p.id), '[]'::json) AS items,
	       coalesce((SELECT json_agg(json_build_object('id', f.id, 'content_type', f.content_type) ORDER BY f.created_at)
	                 FROM files f WHERE f.entity_type = '` + invoiceEntity + `' AND f.entity_id = p.id
	                 AND f.status = 'ready'), '[]'::json) AS invoices,
	       coalesce((SELECT round(sum(l.quantity * l.unit_cost), 2) FROM inventory_purchase_items l
	                 WHERE l.purchase_id = p.id), 0)::float8 AS total,
	       u.full_name AS created_by, p.created_at, p.voided_at
	FROM inventory_purchases p
	JOIN warehouses w ON w.id = p.warehouse_id
	LEFT JOIN shared.users u ON u.id = p.created_by`

// Linens devuelve los blancos activos. Sin inventory.costs no trae precio ni
// datos de compra.
func (s *Service) Linens(ctx context.Context, actor authz.Actor) ([]LinenRow, error) {
	return database.InTxValue(ctx, s.db, func(q database.Querier) ([]LinenRow, error) {
		return collect[LinenRow](ctx, q, `
			SELECT i.id AS item_id, coalesce(i.sku, '') AS sku, i.name, i.unit, i.min_stock::float8 AS min,
			       coalesce((SELECT sum(s.quantity) FROM inventory_stock s JOIN warehouses w ON w.id = s.warehouse_id
			                 WHERE s.item_id = i.id AND w.is_active), 0)::float8 AS available,
			       coalesce((SELECT sum(c.quantity) FROM employee_custody c WHERE c.item_id = i.id), 0)::float8 AS custody,
			       coalesce(d.dirty, 0)::float8 AS dirty, coalesce(d.washing, 0)::float8 AS washing,
			       b.unit_cost::float8 AS last_cost, b.supplier AS last_supplier,
			       to_char(b.purchased_on, 'YYYY-MM-DD') AS last_date, b.id AS last_purchase_id
			FROM inventory_items i
			LEFT JOIN LATERAL (SELECT sum(dirty) AS dirty, sum(washing) AS washing FROM inventory_soiled
			                   WHERE item_id = i.id) d ON true
			LEFT JOIN LATERAL (SELECT p.id, p.supplier, p.purchased_on, l.unit_cost
			                   FROM inventory_purchase_items l JOIN inventory_purchases p ON p.id = l.purchase_id
			                   WHERE $1::bool AND l.item_id = i.id AND p.voided_at IS NULL
			                   ORDER BY p.purchased_on DESC, p.created_at DESC LIMIT 1) b ON true
			WHERE i.is_active AND i.category = 'linens' ORDER BY i.name`, actor.Permissions[authz.InventoryCosts])
	})
}

// Purchases devuelve las compras (las 200 mas recientes), de un articulo si
// se indica.
func (s *Service) Purchases(ctx context.Context, itemID *uuid.UUID) ([]Purchase, error) {
	return database.InTxValue(ctx, s.db, func(q database.Querier) ([]Purchase, error) {
		return collect[Purchase](ctx, q, selectPurchase+`
			WHERE $1::uuid IS NULL OR EXISTS (SELECT 1 FROM inventory_purchase_items x
			                                  WHERE x.purchase_id = p.id AND x.item_id = $1)
			ORDER BY p.purchased_on DESC, p.created_at DESC LIMIT 200`, itemID)
	})
}

// CreatePurchase registra la compra y suma sus articulos a la bodega.
func (s *Service) CreatePurchase(ctx context.Context, actor authz.Actor, in PurchaseCreate) (Purchase, error) {
	supplier := trim(in.Supplier)
	if supplier == "" {
		return Purchase{}, ErrPurchaseSupplier.WithField("body.supplier")
	}
	return database.InTxValue(ctx, s.db, func(q database.Querier) (Purchase, error) {
		if err := s.checkPurchaseDate(ctx, q, in.PurchasedOn); err != nil {
			return Purchase{}, err
		}
		var wh uuid.UUID
		var err error
		if in.WarehouseID != nil {
			wh = *in.WarehouseID
			err = activeWarehouse(ctx, q, wh, "body.warehouse_id")
		} else {
			wh, err = DefaultWarehouse(ctx, q, nil)
		}
		if err != nil {
			return Purchase{}, err
		}
		var id uuid.UUID
		if err := q.QueryRow(ctx, `
			INSERT INTO inventory_purchases (warehouse_id, purchased_on, supplier, invoice_number, notes, created_by)
			VALUES ($1, $2::text::date, $3, $4, $5, $6) RETURNING id`,
			wh, in.PurchasedOn, supplier, trimmed(in.InvoiceNumber), trimmed(in.Note), actor.UserID).Scan(&id); err != nil {
			return Purchase{}, err
		}
		// Sin proveedor ni precio: los movimientos los ve quien no tiene inventory.costs.
		note := "Compra"
		for i, l := range in.Items {
			at := "body.items[" + itoa(i) + "]"
			qty := round3(l.Qty)
			if qty <= 0 {
				return Purchase{}, ErrInvalidQuantity.WithField(at + ".qty")
			}
			item, err := s.purchaseItem(ctx, q, actor, l, at)
			if err != nil {
				return Purchase{}, err
			}
			if _, err := q.Exec(ctx, `
				INSERT INTO inventory_purchase_items (purchase_id, position, item_id, quantity, unit_cost)
				VALUES ($1, $2, $3, $4, $5)`, id, i, item, qty, l.UnitCost); err != nil {
				return Purchase{}, err
			}
			if err := addStock(ctx, q, wh, item, qty); err != nil {
				return Purchase{}, err
			}
			if err := record(ctx, q, movement{Type: "entry", ItemID: item, Qty: qty, To: &wh, Note: &note, By: actor.UserID}); err != nil {
				return Purchase{}, err
			}
		}
		if err := attachInvoices(ctx, q, actor, id, in.InvoiceFileIDs, "body.invoice_file_ids"); err != nil {
			return Purchase{}, err
		}
		p, err := purchaseByID(ctx, q, id)
		if err != nil {
			return Purchase{}, err
		}
		return p, audit.Record(ctx, q, audit.Entry{
			Actor: &actor.UserID, Action: "inventory.purchase_created", Entity: invoiceEntity, EntityID: &id, After: p,
		})
	})
}

// purchaseItem es el articulo de la linea; lo da de alta si es nuevo.
func (s *Service) purchaseItem(ctx context.Context, q database.Querier, actor authz.Actor, l PurchaseLineCreate, at string,
) (uuid.UUID, error) {
	if (l.ItemID == nil) == (l.NewItem == nil) {
		return uuid.Nil, ErrPurchaseItem.WithField(at)
	}
	if l.ItemID != nil {
		return *l.ItemID, withField(activeItem(ctx, q, *l.ItemID), at+".item_id")
	}
	n := *l.NewItem
	if trim(n.Name) == "" || trim(n.Unit) == "" {
		return uuid.Nil, ErrPurchaseItem.WithField(at + ".new_item")
	}
	return insertItem(ctx, q, actor, InventoryItemCreate{Name: n.Name, Category: n.Category, Unit: n.Unit, Min: n.Min})
}

// UpdatePurchase corrige los datos de la compra o le agrega facturas.
func (s *Service) UpdatePurchase(ctx context.Context, actor authz.Actor, id uuid.UUID, in PurchaseUpdate) (Purchase, error) {
	return database.InTxValue(ctx, s.db, func(q database.Querier) (Purchase, error) {
		cur, err := lockPurchase(ctx, q, id)
		if err != nil {
			return Purchase{}, err
		}
		next := cur
		if in.PurchasedOn != nil {
			if err := s.checkPurchaseDate(ctx, q, *in.PurchasedOn); err != nil {
				return Purchase{}, err
			}
			next.PurchasedOn = *in.PurchasedOn
		}
		if in.Supplier != nil {
			if next.Supplier = trim(*in.Supplier); next.Supplier == "" {
				return Purchase{}, ErrPurchaseSupplier.WithField("body.supplier")
			}
		}
		next.InvoiceNumber = patched(cur.InvoiceNumber, in.InvoiceNumber)
		next.Note = patched(cur.Note, in.Note)
		if _, err := q.Exec(ctx, `
			UPDATE inventory_purchases SET purchased_on = $2::text::date, supplier = $3, invoice_number = $4, notes = $5,
			       updated_at = now() WHERE id = $1`,
			id, next.PurchasedOn, next.Supplier, next.InvoiceNumber, next.Note); err != nil {
			return Purchase{}, err
		}
		if err := attachInvoices(ctx, q, actor, id, in.AddInvoiceFileIDs, "body.add_invoice_file_ids"); err != nil {
			return Purchase{}, err
		}
		p, err := purchaseByID(ctx, q, id)
		if err != nil {
			return Purchase{}, err
		}
		return p, audit.Record(ctx, q, audit.Entry{
			Actor: &actor.UserID, Action: "inventory.purchase_updated", Entity: invoiceEntity, EntityID: &id, Before: cur, After: p,
		})
	})
}

// VoidPurchase anula la compra y resta sus articulos de la bodega. La compra
// queda en el historial.
func (s *Service) VoidPurchase(ctx context.Context, actor authz.Actor, id uuid.UUID) error {
	return s.db.InTx(ctx, func(q database.Querier) error {
		cur, err := lockPurchase(ctx, q, id)
		if err != nil {
			return err
		}
		note := "Compra anulada"
		for _, l := range cur.Items {
			err := addStock(ctx, q, cur.WarehouseID, l.ItemID, -l.Qty)
			if errors.Is(err, ErrNotEnoughStock) {
				return ErrPurchaseUsed
			}
			if err != nil {
				return err
			}
			if err := record(ctx, q, movement{Type: "adjustment", ItemID: l.ItemID, Qty: -l.Qty, To: &cur.WarehouseID,
				Note: &note, By: actor.UserID}); err != nil {
				return err
			}
		}
		if _, err := q.Exec(ctx, `
			UPDATE inventory_purchases SET voided_at = now(), voided_by = $2, updated_at = now() WHERE id = $1`,
			id, actor.UserID); err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Entry{
			Actor: &actor.UserID, Action: "inventory.purchase_voided", Entity: invoiceEntity, EntityID: &id, Before: cur,
		})
	})
}

// checkPurchaseDate: fecha valida y no futura en la hora de la empresa.
func (s *Service) checkPurchaseDate(ctx context.Context, q database.Querier, date string) error {
	if _, err := time.Parse(time.DateOnly, date); err != nil {
		return ErrPurchaseDate.WithField("body.purchased_on")
	}
	var today string
	if err := q.QueryRow(ctx, `
		SELECT to_char(($1::timestamptz AT TIME ZONE timezone)::date, 'YYYY-MM-DD')
		FROM shared.tenants WHERE schema_name = current_schema()`, s.now()).Scan(&today); err != nil {
		return err
	}
	if date > today {
		return ErrPurchaseDate.WithField("body.purchased_on")
	}
	return nil
}

func purchaseByID(ctx context.Context, q database.Querier, id uuid.UUID) (Purchase, error) {
	rows, err := q.Query(ctx, selectPurchase+` WHERE p.id = $1`, id)
	if err != nil {
		return Purchase{}, err
	}
	p, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[Purchase])
	if errors.Is(err, pgx.ErrNoRows) {
		return Purchase{}, ErrPurchaseNotFound
	}
	return p, err
}

// lockPurchase bloquea y devuelve una compra que no este anulada.
func lockPurchase(ctx context.Context, q database.Querier, id uuid.UUID) (Purchase, error) {
	if _, err := q.Exec(ctx, `SELECT 1 FROM inventory_purchases WHERE id = $1 FOR UPDATE`, id); err != nil {
		return Purchase{}, err
	}
	p, err := purchaseByID(ctx, q, id)
	if err == nil && p.VoidedAt != nil {
		return p, ErrPurchaseVoided
	}
	return p, err
}

// attachInvoices liga las facturas: subidas por quien registra, listas y sin
// otra compra.
func attachInvoices(ctx context.Context, q database.Querier, actor authz.Actor, id uuid.UUID, files []uuid.UUID, field string) error {
	if len(files) == 0 {
		return nil
	}
	tag, err := q.Exec(ctx, `
		UPDATE files SET entity_type = '`+invoiceEntity+`', entity_id = $1, updated_at = now()
		WHERE id = ANY($2) AND module = 'inventory' AND kind = 'invoice' AND status = 'ready'
		  AND uploaded_by_user_id = $3 AND entity_id IS NULL`, id, files, actor.UserID)
	if err != nil {
		return err
	}
	if int(tag.RowsAffected()) != len(files) {
		return ErrInvoiceFiles.WithField(field)
	}
	return nil
}

func patched(cur *string, v optional.Value[string]) *string {
	if !v.Sent {
		return cur
	}
	if v.Null {
		return nil
	}
	return trimmed(&v.Value)
}
