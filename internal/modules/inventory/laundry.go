package inventory

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/smorareqs/argos-service/internal/core/apperr"
	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/modules/authz"
)

// Control de sucios: lo lavable pasa de limpio (o de la custodia de alguien)
// a sucio, de sucio a lavanderia y de ahi vuelve limpio a la bodega. Lo sucio
// y lo que esta en lavanderia no cuenta como disponible.

var (
	ErrNotWashable    = apperr.New(apperr.KindValidation, "Ese artículo no lleva control de sucios.")
	ErrNotEnoughDirty = apperr.New(apperr.KindValidation, "No hay tantas piezas en ese estado.")
	ErrDiscardNote    = apperr.New(apperr.KindValidation, "Escribe el motivo de la baja.")
	ErrLaundrySource  = apperr.New(apperr.KindValidation, "Ese origen no va con esa acción.")
	ErrRepeatedItem   = apperr.New(apperr.KindValidation, "El artículo está repetido.")
)

// LaundryRow es lo sucio y en lavanderia de un articulo en una bodega.
type LaundryRow struct {
	ItemID      uuid.UUID `db:"item_id" json:"item_id" format:"uuid"`
	ItemName    string    `db:"item_name" json:"item_name"`
	Category    string    `db:"category" json:"category"`
	Unit        string    `db:"unit" json:"unit"`
	WarehouseID uuid.UUID `db:"warehouse_id" json:"warehouse_id" format:"uuid"`
	Warehouse   string    `db:"warehouse" json:"warehouse"`
	Dirty       float64   `db:"dirty" json:"dirty" doc:"Sucio, por lavar."`
	Washing     float64   `db:"washing" json:"washing" doc:"En lavanderia."`
	UpdatedAt   time.Time `db:"updated_at" json:"updated_at"`
}

// LaundryBoard es GET /inventory/laundry.
type LaundryBoard struct {
	Rows      []LaundryRow        `json:"rows" doc:"Solo lo que tiene algo sucio o en lavanderia."`
	Movements []InventoryMovement `json:"movements" doc:"Los 50 movimientos de sucios mas recientes."`
}

// LaundryLine es un articulo y su cantidad.
type LaundryLine struct {
	ItemID uuid.UUID `json:"item_id" format:"uuid"`
	Qty    float64   `json:"qty" exclusiveMinimum:"0"`
}

// LaundryChange es el cuerpo de POST /inventory/laundry. Todo o nada.
type LaundryChange struct {
	Action        string        `json:"action" enum:"soiled,wash,clean,discard" doc:"soiled: queda sucio; wash: a lavanderia; clean: vuelve limpio a la bodega; discard: baja por mancha o dano (con nota)."`
	WarehouseID   uuid.UUID     `json:"warehouse_id" format:"uuid" doc:"Bodega donde esta (o queda) lo sucio."`
	Source        string        `json:"source,omitempty" enum:"stock,custody,dirty,washing" doc:"De donde sale. soiled: stock (por defecto) o custody (la propia). clean y discard: washing (por defecto) o dirty."`
	ToWarehouseID *uuid.UUID    `json:"to_warehouse_id,omitempty" format:"uuid" nullable:"true" doc:"Solo clean: bodega donde se guarda lo limpio. Vacio = la misma."`
	Items         []LaundryLine `json:"items" minItems:"1" maxItems:"50"`
	Note          *string       `json:"note,omitempty" maxLength:"500" nullable:"true"`
}

// Laundry devuelve lo sucio y en lavanderia por bodega.
func (s *Service) Laundry(ctx context.Context) (LaundryBoard, error) {
	return database.InTxValue(ctx, s.db, func(q database.Querier) (LaundryBoard, error) {
		var out LaundryBoard
		var err error
		if out.Rows, err = collect[LaundryRow](ctx, q, `
			SELECT d.item_id, i.name AS item_name, i.category, i.unit, d.warehouse_id, w.name AS warehouse,
			       d.dirty::float8 AS dirty, d.washing::float8 AS washing, d.updated_at
			FROM inventory_soiled d
			JOIN inventory_items i ON i.id = d.item_id
			JOIN warehouses w ON w.id = d.warehouse_id
			WHERE d.dirty > 0 OR d.washing > 0
			ORDER BY (w.property_id IS NOT NULL), w.name, i.name`); err != nil {
			return out, err
		}
		out.Movements, err = collect[InventoryMovement](ctx, q, selectMovement+`
			WHERE m.type IN ('soiled', 'wash', 'clean', 'discard') ORDER BY m.created_at DESC, m.id DESC LIMIT 50`)
		return out, err
	})
}

// MoveLaundry registra un paso del control de sucios. Dar de baja requiere
// inventory.manage o inventory.reconcile.
func (s *Service) MoveLaundry(ctx context.Context, actor authz.Actor, in LaundryChange) error {
	manage := actor.Permissions[authz.InventoryManage]
	if in.Action == "discard" {
		if !manage && !actor.Permissions[authz.InventoryReconcile] {
			return ErrForbiddenMovement
		}
	} else if !manage && !actor.Permissions[authz.InventoryCheckout] {
		return ErrForbiddenMovement
	}
	source, ok := laundrySource(in.Action, in.Source)
	if !ok {
		return ErrLaundrySource.WithField("body.source")
	}
	note := trimmed(in.Note)
	if in.Action == "discard" && note == nil {
		return ErrDiscardNote.WithField("body.note")
	}
	to := in.WarehouseID
	if in.Action == "clean" && in.ToWarehouseID != nil {
		to = *in.ToWarehouseID
	}
	seen := map[uuid.UUID]bool{}
	for i, l := range in.Items {
		if seen[l.ItemID] {
			return ErrRepeatedItem.WithField("body.items[" + itoa(i) + "].item_id")
		}
		seen[l.ItemID] = true
		if round3(l.Qty) <= 0 {
			return ErrInvalidQuantity.WithField("body.items[" + itoa(i) + "].qty")
		}
	}
	return s.db.InTx(ctx, func(q database.Querier) error {
		// Sacar lo pendiente de una bodega inactiva si se permite; lo que
		// entra a una bodega exige que este activa.
		if in.Action == "soiled" || in.Action == "wash" || to == in.WarehouseID {
			if err := activeWarehouse(ctx, q, in.WarehouseID, "body.warehouse_id"); err != nil {
				return err
			}
		}
		if to != in.WarehouseID {
			if err := activeWarehouse(ctx, q, to, "body.to_warehouse_id"); err != nil {
				return err
			}
		}
		for i, l := range in.Items {
			field := "body.items[" + itoa(i) + "].qty"
			qty := round3(l.Qty)
			mv := movement{Type: in.Action, ItemID: l.ItemID, Qty: qty, Note: note, By: actor.UserID, From: &in.WarehouseID}
			var err error
			switch in.Action {
			case "soiled":
				if err := washableItem(ctx, q, l.ItemID, "body.items["+itoa(i)+"].item_id"); err != nil {
					return err
				}
				if source == "custody" {
					mv.From, mv.To, mv.Employee = nil, &in.WarehouseID, &actor.UserID
					err = addCustody(ctx, q, actor.UserID, l.ItemID, -qty)
				} else {
					err = withField(addStock(ctx, q, in.WarehouseID, l.ItemID, -qty), field)
				}
				if err == nil {
					err = addSoiled(ctx, q, in.WarehouseID, l.ItemID, qty, 0)
				}
			case "wash":
				err = addSoiled(ctx, q, in.WarehouseID, l.ItemID, -qty, qty)
			case "clean":
				mv.To = &to
				if err = takeSoiled(ctx, q, source, in.WarehouseID, l.ItemID, qty); err == nil {
					err = addStock(ctx, q, to, l.ItemID, qty)
				}
			case "discard":
				err = takeSoiled(ctx, q, source, in.WarehouseID, l.ItemID, qty)
			}
			if err != nil {
				return withField(err, field)
			}
			if err := record(ctx, q, mv); err != nil {
				return err
			}
		}
		return nil
	})
}

// laundrySource resuelve el origen por defecto y valida que vaya con la accion.
func laundrySource(action, source string) (string, bool) {
	valid := map[string][]string{
		"soiled": {"stock", "custody"}, "wash": {"dirty"},
		"clean": {"washing", "dirty"}, "discard": {"washing", "dirty"},
	}[action]
	if len(valid) == 0 {
		return "", false
	}
	if source == "" {
		return valid[0], true
	}
	for _, v := range valid {
		if v == source {
			return v, true
		}
	}
	return "", false
}

// SoilFromCustody pasa qty de la custodia de la persona a lo sucio de la
// bodega (cierre de tarea: devuelve blancos usados).
func SoilFromCustody(ctx context.Context, q database.Querier, by, userID, itemID uuid.UUID, qty float64,
	warehouseID uuid.UUID, taskID *uuid.UUID,
) error {
	qty = round3(qty)
	if qty <= 0 {
		return nil
	}
	if err := washableItem(ctx, q, itemID, ""); err != nil {
		return err
	}
	if err := addCustody(ctx, q, userID, itemID, -qty); err != nil {
		return err
	}
	if err := addSoiled(ctx, q, warehouseID, itemID, qty, 0); err != nil {
		return err
	}
	return record(ctx, q, movement{Type: "soiled", ItemID: itemID, Qty: qty, To: &warehouseID, Employee: &userID,
		TaskID: taskID, By: by})
}

func takeSoiled(ctx context.Context, q database.Querier, source string, warehouseID, itemID uuid.UUID, qty float64) error {
	if source == "dirty" {
		return addSoiled(ctx, q, warehouseID, itemID, -qty, 0)
	}
	return addSoiled(ctx, q, warehouseID, itemID, 0, -qty)
}

// addSoiled suma (o resta) a lo sucio y a lo que esta en lavanderia sin
// dejarlos negativos.
func addSoiled(ctx context.Context, q database.Querier, warehouseID, itemID uuid.UUID, dirty, washing float64) error {
	if dirty >= 0 && washing >= 0 {
		_, err := q.Exec(ctx, `
			INSERT INTO inventory_soiled (warehouse_id, item_id, dirty, washing) VALUES ($1, $2, $3, $4)
			ON CONFLICT (warehouse_id, item_id) DO UPDATE SET dirty = inventory_soiled.dirty + $3,
			    washing = inventory_soiled.washing + $4, updated_at = now()`, warehouseID, itemID, dirty, washing)
		return err
	}
	tag, err := q.Exec(ctx, `
		UPDATE inventory_soiled SET dirty = dirty + $3, washing = washing + $4, updated_at = now()
		WHERE warehouse_id = $1 AND item_id = $2 AND dirty + $3 >= 0 AND washing + $4 >= 0`,
		warehouseID, itemID, dirty, washing)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotEnoughDirty
	}
	return nil
}

func washableItem(ctx context.Context, q database.Querier, id uuid.UUID, field string) error {
	var ok bool
	if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM inventory_items WHERE id = $1 AND washable)`, id).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return withField(ErrNotWashable, field)
	}
	return nil
}
