//go:build integration

package server_test

import (
	"context"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/smorareqs/argos-service/internal/modules/authz"
)

// Quien administra una empresa agrega otra: queda de administradora, entra sin
// volver a iniciar sesion y los datos de una no se ven en la otra.
func TestAddCompany(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	garrent := e.tenant("garrent", "Garrent")
	if _, err := testDB.Pool().Exec(ctx, `UPDATE shared.tenants SET timezone = 'America/Panama', currency = 'USD',
		features = '{"reservations": true, "parking": true, "smart_locks": true}' WHERE id = $1`, garrent); err != nil {
		t.Fatal(err)
	}
	e.member("zoe@garrent.gt", map[uuid.UUID]authz.RoleKey{garrent: authz.RoleAdmin})
	e.member("beto@garrent.gt", map[uuid.UUID]authz.RoleKey{garrent: authz.RoleSupervisor})
	access, refresh := e.session("zoe@garrent.gt")
	add := func(token, name string) response {
		return e.do(http.MethodPost, "/api/v1/tenants", token, map[string]any{"name": name})
	}

	res := add(access, "  Entre   Arenas ")
	expect(t, res, http.StatusCreated)
	id := res.body["id"].(string)
	if res.body["name"] != "Entre Arenas" || len(res.body) != 2 {
		t.Fatalf("respuesta: %v", res.body)
	}

	// La sesion sigue en Garrent; con select-tenant pasa a la nueva.
	me := e.do(http.MethodGet, "/api/v1/auth/me", access, nil)
	expect(t, me, http.StatusOK)
	if me.body["tenant"].(map[string]any)["name"] != "Garrent" || len(me.body["memberships"].([]any)) != 2 {
		t.Fatalf("sesion: %v", me.body)
	}
	res = e.do(http.MethodPost, "/api/v1/auth/select-tenant", "", map[string]any{"tenant_id": id, "refresh_token": refresh})
	expect(t, res, http.StatusOK)
	inside := res.body["access_token"].(string)
	me = e.do(http.MethodGet, "/api/v1/auth/me", inside, nil)
	expect(t, me, http.StatusOK)
	if me.body["tenant"].(map[string]any)["name"] != "Entre Arenas" || me.body["role"].(map[string]any)["key"] != "admin" {
		t.Fatalf("empresa nueva: %v", me.body)
	}

	// Toma zona, moneda y modulos; no el personal ni las cerraduras.
	settings := e.do(http.MethodGet, "/api/v1/tenants/"+id+"/settings", inside, nil)
	expect(t, settings, http.StatusOK)
	features := settings.body["features"].(map[string]any)
	if settings.body["timezone"] != "America/Panama" || settings.body["currency"] != "USD" ||
		features["reservations"] != true || features["parking"] != true || features["payroll"] != false || features["smart_locks"] != false {
		t.Fatalf("ajustes: %v", settings.body)
	}
	var people int
	var plan, status string
	var trial time.Time
	if err := testDB.Pool().QueryRow(ctx, `
		SELECT (SELECT count(*) FROM shared.memberships WHERE tenant_id = $1)::int, p.key, s.status, s.trial_ends_at
		FROM shared.subscriptions s JOIN shared.plans p ON p.id = s.plan_id WHERE s.tenant_id = $1`, id).
		Scan(&people, &plan, &status, &trial); err != nil {
		t.Fatal(err)
	}
	if left := time.Until(trial).Hours() / 24; people != 1 || plan != "completo" || status != "trialing" || left < 14.9 || left > 15.1 {
		t.Fatalf("empresa nueva: %d personas, %s %s %.1f dias", people, plan, status, left)
	}

	// Aisladas: desde la nueva, la otra ni existe (hay que cambiarse de empresa).
	expect(t, e.do(http.MethodGet, "/api/v1/tenants/"+garrent.String()+"/settings", inside, nil), http.StatusNotFound)

	// Repetida, vacia o sin permiso.
	expect(t, add(inside, "entre arenas"), http.StatusConflict)
	expect(t, add(inside, "Garrent"), http.StatusConflict)
	expect(t, add(inside, "   "), http.StatusUnprocessableEntity)
	other, _ := e.session("beto@garrent.gt")
	expect(t, add(other, "Otra"), http.StatusForbidden)
	platform, _ := e.session(platformEmail)
	expect(t, add(platform, "Otra"), http.StatusForbidden)

	// Hasta diez por persona.
	for i := 3; i <= 10; i++ {
		expect(t, add(inside, "Empresa "+strconv.Itoa(i)), http.StatusCreated)
	}
	expect(t, add(inside, "Una de más"), http.StatusConflict)
}
