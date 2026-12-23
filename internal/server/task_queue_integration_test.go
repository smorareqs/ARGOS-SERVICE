//go:build integration

package server_test

import (
	"context"
	"net/http"
	"testing"
)

// fase07.md §4.5: la limpieza de salida espera al huesped, entra a la cola al
// marcar "Ya salio" y la toma la primera persona de limpieza que la pide.
func TestTaskQueueByDeparture(t *testing.T) {
	e := setup(t)
	o := e.ops()
	prop := o.property("TQ-301", nil)
	o.assign(prop, "maria@garrent.gt")
	today := todayGT(t)
	direct := o.channel("direct")
	ctx := context.Background()

	// Reserva que sale hoy (ya en casa) y la siguiente que llega hoy a las 16:00.
	var rid string
	if err := testDB.Pool().QueryRow(ctx, `
		INSERT INTO tenant_garrent.reservations (property_id, channel_id, code, status, check_in_date, check_out_date,
		       check_in_time, check_out_time, currency)
		VALUES ($1, $2, 'ARG-QUEUE1', 'checked_in', $3::date - 2, $3::date, '15:00', '11:00', 'GTQ') RETURNING id::text`,
		prop, direct, today).Scan(&rid); err != nil {
		t.Fatal(err)
	}
	if _, err := testDB.Pool().Exec(ctx, `
		INSERT INTO tenant_garrent.reservations (property_id, channel_id, code, status, check_in_date, check_out_date,
		       check_in_time, check_out_time, currency)
		VALUES ($1, $2, 'ARG-QUEUE2', 'confirmed', $3::date, $3::date + 2, '16:00', '11:00', 'GTQ')`,
		prop, direct, today); err != nil {
		t.Fatal(err)
	}
	gen := o.do(http.MethodPost, "/api/v1/tasks/generate-from-reservations", o.admin, map[string]any{"from": today, "to": today})
	expect(t, gen, http.StatusOK)
	// Sin responsable: la toma quien la pide.
	if _, err := testDB.Pool().Exec(ctx, `UPDATE tenant_garrent.tasks SET assigned_to = NULL`); err != nil {
		t.Fatal(err)
	}

	queue := func(token string) map[string]any {
		t.Helper()
		res := o.do(http.MethodGet, "/api/v1/tasks/queue?date="+today, token, nil)
		expect(t, res, http.StatusOK)
		return res.body
	}
	q := queue(o.cleaner)
	waiting, _ := q["waiting"].([]any)
	if len(waiting) != 1 || len(q["ready"].([]any)) != 0 {
		t.Fatalf("antes de la salida: %v", q)
	}
	w := waiting[0].(map[string]any)
	res, _ := w["reservation"].(map[string]any)
	next, _ := w["next_arrival"].(map[string]any)
	if res == nil || res["code"] != "ARG-QUEUE1" || res["check_out_time"] != "11:00" || next == nil || next["check_in_time"] != "16:00" || w["due_at"] == nil {
		t.Fatalf("elemento en espera: %v", w)
	}
	expect(t, o.do(http.MethodPost, "/api/v1/tasks/queue/next", o.cleaner, nil), http.StatusNotFound)

	// "Ya salio" (seguridad) la pone lista.
	expect(t, o.do(http.MethodPost, "/api/v1/reservations/"+rid+"/check-out", o.security, nil), http.StatusOK)
	q = queue(o.admin)
	ready, _ := q["ready"].([]any)
	if len(ready) != 1 || ready[0].(map[string]any)["ready_at"] == nil {
		t.Fatalf("despues de la salida: %v", q)
	}

	took := o.do(http.MethodPost, "/api/v1/tasks/queue/next", o.cleaner, nil)
	expect(t, took, http.StatusOK)
	if took.body["assignee_id"] != o.ids["maria@garrent.gt"].String() {
		t.Fatalf("tomar la siguiente: %v", took.body)
	}
	expect(t, o.do(http.MethodPost, "/api/v1/tasks/queue/next", o.cleaner, nil), http.StatusNotFound)
	expect(t, o.do(http.MethodPost, "/api/v1/tasks/"+took.body["id"].(string)+"/ready", o.cleaner, nil), http.StatusUnprocessableEntity)

	// Tarea sin reserva: espera hasta que la marcan lista.
	deep := o.do(http.MethodPost, "/api/v1/tasks", o.admin, map[string]any{
		"type": "deep_cleaning", "property_id": prop, "date": today, "start": "09:00", "end": "12:00",
	})
	expect(t, deep, http.StatusCreated)
	did := deep.body["id"].(string)
	expect(t, o.do(http.MethodPost, "/api/v1/tasks/"+did+"/ready", o.security, nil), http.StatusForbidden)
	expect(t, o.do(http.MethodPost, "/api/v1/tasks/"+did+"/ready", o.super, nil), http.StatusOK)
	if n := len(queue(o.admin)["ready"].([]any)); n != 2 {
		t.Fatalf("listas = %d", n)
	}
}
