//go:build integration

package server_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/smorareqs/argos-service/internal/modules/authz"
)

// Una empresa recien creada, sin datos de demostracion: el administrador arma
// su puesto de parqueos, invita a la persona y ella trabaja solo con lo suyo.
// Son las mismas llamadas de la web y la app.
func TestEmptyCompanyStarts(t *testing.T) {
	e := setup(t)
	a := e.tenant("arenas", "Entre Arenas")
	e.member("ana@arenas.gt", map[uuid.UUID]authz.RoleKey{a: authz.RoleAdmin})
	if err := e.svc.Tenants.SetFeatures(context.Background(), a,
		map[string]bool{"reservations": true, "parking": true, "shared_areas": true}); err != nil {
		t.Fatal(err)
	}
	admin, _ := e.session("ana@arenas.gt")

	// Todo empieza vacio, sin errores.
	for _, path := range []string{"/parking/spaces", "/shared-areas", "/buildings", "/properties", "/inventory/overview", "/parking/assignable-stays"} {
		expect(t, e.do(http.MethodGet, "/api/v1"+path, admin, nil), http.StatusOK)
	}

	building := e.do(http.MethodPost, "/api/v1/buildings", admin, map[string]any{"name": "Torre Arena"})
	expect(t, building, http.StatusCreated)
	bid := building.body["id"].(string)
	expect(t, e.do(http.MethodPost, "/api/v1/parking/spaces", admin, map[string]any{
		"building_id": bid, "code": "E-01", "level": "", "kind": "guest", "covered": false,
	}), http.StatusCreated)
	expect(t, e.do(http.MethodPost, "/api/v1/shared-areas", admin, map[string]any{
		"building_id": bid, "name": "Piscina", "capacity": 10, "opens": "08:00", "closes": "20:00", "block": 60,
		"max_per_day": 2, "advance_hours": 0, "rules": "", "photo": "beachPool", "active": true,
	}), http.StatusCreated)
	expect(t, e.do(http.MethodPost, "/api/v1/inventory/warehouses", admin, map[string]any{"name": "Bodega central"}), http.StatusCreated)

	role := e.do(http.MethodPost, e.tenantPath(a, "/roles"), admin, map[string]any{
		"name": "Encargado de parqueos", "scoped": false, "permissions": []string{
			"properties.read", "maintenance.report", "hr.attendance.own", "hr.disciplinary.own", "hr.requests.own",
			"hr.evaluations.own", "metrics.own", "chat.internal", "parking.read", "parking.manage", "reservations.read",
		},
	})
	expect(t, role, http.StatusCreated)
	expect(t, e.do(http.MethodPost, e.tenantPath(a, "/invitations"), admin, map[string]any{
		"email": "pablo@arenas.gt", "role_key": role.body["key"],
	}), http.StatusCreated)
	accepted := e.do(http.MethodPost, "/api/v1/auth/invitations/accept", "", map[string]any{
		"token": e.mailLink("pablo@arenas.gt", "invitation"), "password": "clave-nueva-123", "full_name": "Pablo Ruiz", "device": device,
	})
	expect(t, accepted, http.StatusOK)
	pablo := accepted.body["access_token"].(string)

	spaces := e.do(http.MethodGet, "/api/v1/parking/spaces", pablo, nil)
	expect(t, spaces, http.StatusOK)
	if len(spaces.list) != 1 {
		t.Fatalf("espacios: %v", spaces.list)
	}
	id := spaces.list[0].(map[string]any)["id"].(string)
	expect(t, e.do(http.MethodPatch, "/api/v1/parking/spaces/"+id, pablo, map[string]any{"blocked": true}), http.StatusOK)
	expect(t, e.do(http.MethodPatch, "/api/v1/parking/spaces/"+id, pablo, map[string]any{"active": false}), http.StatusOK)
	expect(t, e.do(http.MethodGet, "/api/v1/parking/assignable-stays", pablo, nil), http.StatusOK)
	expect(t, e.do(http.MethodGet, "/api/v1/inventory/overview", pablo, nil), http.StatusForbidden)
	expect(t, e.do(http.MethodGet, e.tenantPath(a, "/members"), pablo, nil), http.StatusForbidden)
}
