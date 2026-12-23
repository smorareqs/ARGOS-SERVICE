//go:build integration

package server_test

import (
	"net/http"
	"testing"
	"time"
)

// Blancos, compras con factura y control de sucios.
func TestLinensPurchasesAndLaundry(t *testing.T) {
	e := setup(t)
	o := e.ops()
	wh := o.do(http.MethodPost, "/api/v1/inventory/warehouses", o.admin, map[string]any{"name": "Bodega central"})
	expect(t, wh, http.StatusCreated)
	whID := wh.body["id"].(string)

	linen := func(token string) map[string]any {
		t.Helper()
		res := o.do(http.MethodGet, "/api/v1/inventory/linens", token, nil)
		expect(t, res, http.StatusOK)
		if len(res.list) != 1 {
			t.Fatalf("blancos: %v", res.list)
		}
		return res.list[0].(map[string]any)
	}
	state := func(available, custody, dirty, washing float64) {
		t.Helper()
		l := linen(o.admin)
		for k, want := range map[string]float64{"available": available, "custody": custody, "dirty": dirty, "washing": washing} {
			if l[k].(float64) != want {
				t.Errorf("%s = %v, se esperaba %v", k, l[k], want)
			}
		}
	}

	// Compra con factura que da de alta el articulo.
	invoice := o.uploadTo("inventory", o.admin, "invoice", "application/pdf", "factura.pdf")
	purchase := map[string]any{
		"purchased_on": today(), "supplier": "Textiles Mayab", "invoice_number": "A-123", "invoice_file_ids": []string{invoice},
		"items": []map[string]any{{
			"new_item": map[string]any{"name": "Sábana queen", "category": "linens", "unit": "unidad", "min": 4}, "qty": 10, "unit_cost": 125.5,
		}},
	}
	expect(t, o.do(http.MethodPost, "/api/v1/inventory/purchases", o.cleaner, purchase), http.StatusForbidden)
	created := o.do(http.MethodPost, "/api/v1/inventory/purchases", o.admin, purchase)
	expect(t, created, http.StatusCreated)
	if created.body["total"].(float64) != 1255 || len(created.body["invoices"].([]any)) != 1 {
		t.Fatalf("compra: %v", created.body)
	}
	id := created.body["id"].(string)
	item := created.body["items"].([]any)[0].(map[string]any)["item_id"].(string)
	expect(t, o.do(http.MethodGet, "/api/v1/files/"+invoice+"/url", o.admin, nil), http.StatusOK)
	expect(t, o.do(http.MethodGet, "/api/v1/files/"+invoice+"/url", o.cleaner, nil), http.StatusNotFound)
	expect(t, o.do(http.MethodGet, "/api/v1/inventory/purchases", o.cleaner, nil), http.StatusForbidden)

	// La factura no se reutiliza, la fecha no es futura y nada queda a medias.
	again := map[string]any{"purchased_on": today(), "supplier": "Otro", "invoice_file_ids": []string{invoice},
		"items": []map[string]any{{"item_id": item, "qty": 1, "unit_cost": 1}}}
	expect(t, o.do(http.MethodPost, "/api/v1/inventory/purchases", o.admin, again), http.StatusUnprocessableEntity)
	delete(again, "invoice_file_ids")
	again["purchased_on"] = time.Now().AddDate(0, 0, 3).Format(time.DateOnly)
	expect(t, o.do(http.MethodPost, "/api/v1/inventory/purchases", o.admin, again), http.StatusUnprocessableEntity)
	state(10, 0, 0, 0)

	// El precio solo lo ve quien tiene inventory.costs.
	if l := linen(o.admin); l["last_cost"].(float64) != 125.5 || l["last_supplier"] != "Textiles Mayab" || l["last_date"] != today() {
		t.Errorf("ultima compra: %v", l)
	}
	if l := linen(o.cleaner); l["last_cost"] != nil || l["last_supplier"] != nil || l["last_purchase_id"] != nil {
		t.Errorf("limpieza ve el costo: %v", l)
	}

	// Limpieza saca 4, devuelve 3 sucias; 1 mas se ensucia en bodega.
	expect(t, o.do(http.MethodPost, "/api/v1/inventory/movements", o.cleaner, map[string]any{
		"kind": "checkout", "item_id": item, "warehouse_id": whID, "qty": 4,
	}), http.StatusNoContent)
	laundry := func(token, action string, qty float64, extra map[string]any) response {
		t.Helper()
		body := map[string]any{"action": action, "warehouse_id": whID, "items": []map[string]any{{"item_id": item, "qty": qty}}}
		for k, v := range extra {
			body[k] = v
		}
		return o.do(http.MethodPost, "/api/v1/inventory/laundry", token, body)
	}
	custody := map[string]any{"source": "custody"}
	expect(t, laundry(o.cleaner, "soiled", 5, custody), http.StatusUnprocessableEntity)
	expect(t, laundry(o.cleaner, "soiled", 3, custody), http.StatusNoContent)
	expect(t, laundry(o.cleaner, "soiled", 1, nil), http.StatusNoContent)
	state(5, 1, 4, 0)
	expect(t, laundry(o.cleaner, "wash", 5, nil), http.StatusUnprocessableEntity)
	expect(t, laundry(o.cleaner, "wash", 3, nil), http.StatusNoContent)
	expect(t, laundry(o.cleaner, "clean", 2, nil), http.StatusNoContent)
	state(7, 1, 1, 1)

	// Dar de baja: con motivo y no limpieza.
	expect(t, laundry(o.cleaner, "discard", 1, map[string]any{"note": "Rota"}), http.StatusForbidden)
	expect(t, laundry(o.super, "discard", 1, nil), http.StatusUnprocessableEntity)
	expect(t, laundry(o.super, "discard", 1, map[string]any{"note": "Rota"}), http.StatusNoContent)
	state(7, 1, 1, 0)
	expect(t, laundry(o.super, "clean", 1, map[string]any{"source": "dirty"}), http.StatusNoContent)
	expect(t, laundry(o.super, "clean", 1, map[string]any{"source": "stock"}), http.StatusUnprocessableEntity)
	state(8, 1, 0, 0)
	board := o.do(http.MethodGet, "/api/v1/inventory/laundry", o.cleaner, nil)
	expect(t, board, http.StatusOK)
	if len(board.body["rows"].([]any)) != 0 || len(board.body["movements"].([]any)) != 6 {
		t.Errorf("sucios: %v", board.body)
	}

	// Un articulo que no se lava no lleva sucios.
	soap := o.do(http.MethodPost, "/api/v1/inventory/items", o.admin, map[string]any{
		"sku": "JAB", "name": "Jabón", "category": "amenities", "unit": "unidad", "min": 0,
	})
	expect(t, soap, http.StatusCreated)
	expect(t, laundry(o.admin, "soiled", 1, map[string]any{"items": []map[string]any{{"item_id": soap.body["id"], "qty": 1}}}),
		http.StatusUnprocessableEntity)

	// Corregir y anular: con piezas fuera no se anula; una compra intacta si.
	upd := o.do(http.MethodPatch, "/api/v1/inventory/purchases/"+id, o.admin, map[string]any{"supplier": "Mayab Zona 1", "note": "Garantía 1 año"})
	expect(t, upd, http.StatusOK)
	if upd.body["supplier"] != "Mayab Zona 1" || upd.body["invoice_number"] != "A-123" {
		t.Errorf("corregida: %v", upd.body)
	}
	expect(t, o.do(http.MethodPost, "/api/v1/inventory/purchases/"+id+"/void", o.admin, nil), http.StatusUnprocessableEntity)
	again["purchased_on"] = today()
	second := o.do(http.MethodPost, "/api/v1/inventory/purchases", o.admin, again)
	expect(t, second, http.StatusCreated)
	secondID := second.body["id"].(string)
	expect(t, o.do(http.MethodPost, "/api/v1/inventory/purchases/"+secondID+"/void", o.admin, nil), http.StatusNoContent)
	expect(t, o.do(http.MethodPost, "/api/v1/inventory/purchases/"+secondID+"/void", o.admin, nil), http.StatusUnprocessableEntity)
	state(8, 1, 0, 0)
	if l := linen(o.admin); l["last_cost"].(float64) != 125.5 {
		t.Errorf("una compra anulada no cuenta como la ultima: %v", l)
	}
	list := o.do(http.MethodGet, "/api/v1/inventory/purchases?item_id="+item, o.admin, nil)
	expect(t, list, http.StatusOK)
	if len(list.list) != 2 {
		t.Errorf("compras: %v", list.list)
	}
}
