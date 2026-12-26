//go:build integration

package server_test

import (
	"encoding/json"
	"net/http"
	"testing"
)

// La solicitud de demo no pide sesion, avisa una sola vez por correo y queda
// en la bitacora de plataforma.
func TestDemoRequests(t *testing.T) {
	e := setup(t)
	post := func(body map[string]any) response {
		raw, _ := json.Marshal(body)
		return e.raw(http.MethodPost, "/api/v1/public/demo-requests", nil, raw)
	}
	body := map[string]any{"full_name": "Marta Diaz", "company": "Casas del Lago", "email": "Marta@Lago.gt", "phone": nil, "properties": "11-50"}
	before := queuedEmails(t, "demo_request")
	expect(t, post(body), http.StatusNoContent)
	sent := queuedEmails(t, "demo_request") - before
	if sent < 1 {
		t.Fatal("avisa a quienes administran ARGOS")
	}
	expect(t, post(body), http.StatusNoContent)
	if n := queuedEmails(t, "demo_request") - before; n != sent {
		t.Fatalf("repetir no vuelve a avisar: %d", n)
	}
	body["email"] = "no-es-un-correo"
	expect(t, post(body), http.StatusUnprocessableEntity)
	body["email"], body["company"] = "otra@lago.gt", "   "
	expect(t, post(body), http.StatusUnprocessableEntity)
}
