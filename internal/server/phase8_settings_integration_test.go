//go:build integration

package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/smorareqs/argos-service/internal/modules/authz"
	"github.com/smorareqs/argos-service/internal/testutil"
)

// Configuracion por el administrador (fase08.md): permisos de los roles de
// sistema, partes de la configuracion por permiso y sonido de los avisos.

func roleByKey(t *testing.T, e *env, tenant uuid.UUID, token, key string) map[string]any {
	t.Helper()
	res := e.do(http.MethodGet, e.tenantPath(tenant, "/roles"), token, nil)
	expect(t, res, http.StatusOK)
	for _, i := range res.body["items"].([]any) {
		if row := i.(map[string]any); row["key"] == key {
			return row
		}
	}
	t.Fatalf("no esta el rol %s", key)
	return nil
}

func permsOf(role map[string]any) []string {
	var out []string
	for _, p := range role["permissions"].([]any) {
		out = append(out, p.(string))
	}
	return out
}

func TestSystemRolePermissions(t *testing.T) {
	e := setup(t)
	a, b := e.tenant("garrent", "Garrent"), e.tenant("costa_limpia", "Costa Limpia")
	e.member("ana@garrent.gt", map[uuid.UUID]authz.RoleKey{a: authz.RoleAdmin})
	e.member("beto@garrent.gt", map[uuid.UUID]authz.RoleKey{a: authz.RoleCleaner})
	e.member("rosa@costa.gt", map[uuid.UUID]authz.RoleKey{b: authz.RoleAdmin})
	admin, _ := e.session("ana@garrent.gt")
	cleaner, _ := e.session("beto@garrent.gt")
	other, _ := e.session("rosa@costa.gt")

	boss := roleByKey(t, e, a, admin, "admin")
	if boss["editable"] != false {
		t.Errorf("administrador no se edita: %v", boss)
	}
	bossPath := e.tenantPath(a, "/roles/"+boss["id"].(string))
	expect(t, e.do(http.MethodPatch, bossPath, admin, map[string]any{"permissions": []string{"tasks.read"}}), http.StatusUnprocessableEntity)

	role := roleByKey(t, e, a, admin, "cleaner")
	path := e.tenantPath(a, "/roles/"+role["id"].(string))
	expect(t, e.do(http.MethodPatch, path, cleaner, map[string]any{"permissions": []string{"users.manage"}}), http.StatusForbidden)
	expect(t, e.do(http.MethodPatch, path, admin, map[string]any{"scoped": false}), http.StatusUnprocessableEntity)

	// Le quita chat.internal y le da settings.appearance.
	want := slices.DeleteFunc(permsOf(role), func(p string) bool { return p == "chat.internal" })
	want = append(want, "settings.appearance")
	res := e.do(http.MethodPatch, path, admin, map[string]any{"permissions": want})
	expect(t, res, http.StatusOK)
	if res.body["customized"] != true || !slices.Contains(permsOf(res.body), "settings.appearance") {
		t.Errorf("rol ajustado: %v", res.body)
	}
	expect(t, e.do(http.MethodGet, "/api/v1/auth/me", cleaner, nil), http.StatusUnauthorized)
	if got := roleByKey(t, e, b, other, "cleaner"); got["customized"] != false {
		t.Errorf("otra empresa no cambia: %v", got)
	}

	// migrate up no pisa lo que eligio la empresa, pero si trae lo nuevo de
	// ARGOS: se simula que tasks.execute no estaba en la matriz de entonces.
	ctx := context.Background()
	if _, err := testDB.Pool().Exec(ctx, `UPDATE shared.roles SET base_permissions = array_remove(base_permissions, 'tasks.execute') WHERE id = $1`, role["id"]); err != nil {
		t.Fatal(err)
	}
	if _, err := testDB.Pool().Exec(ctx, `DELETE FROM shared.role_permissions WHERE role_id = $1 AND permission = 'tasks.execute'`, role["id"]); err != nil {
		t.Fatal(err)
	}
	if err := authz.NewService(testDB, testutil.Logger).SyncAllTenants(ctx); err != nil {
		t.Fatal(err)
	}
	got := permsOf(roleByKey(t, e, a, admin, "cleaner"))
	if slices.Contains(got, "chat.internal") || !slices.Contains(got, "settings.appearance") || !slices.Contains(got, "tasks.execute") {
		t.Errorf("tras sincronizar: %v", got)
	}

	reset := e.do(http.MethodPost, path+"/reset", admin, nil)
	expect(t, reset, http.StatusOK)
	if reset.body["customized"] != false || !slices.Contains(permsOf(reset.body), "chat.internal") || slices.Contains(permsOf(reset.body), "settings.appearance") {
		t.Errorf("restablecido: %v", reset.body)
	}
}

func TestSettingsByPermissionAndSound(t *testing.T) {
	e := setup(t)
	a := e.tenant("garrent", "Garrent")
	e.member("ana@garrent.gt", map[uuid.UUID]authz.RoleKey{a: authz.RoleAdmin})
	beto := e.member("beto@garrent.gt", map[uuid.UUID]authz.RoleKey{a: authz.RoleCleaner})
	admin, _ := e.session("ana@garrent.gt")
	settings := e.tenantPath(a, "/settings")
	role := roleByKey(t, e, a, admin, "cleaner")
	expect(t, e.do(http.MethodPatch, e.tenantPath(a, "/roles/"+role["id"].(string)), admin,
		map[string]any{"permissions": append(permsOf(role), "settings.appearance")}), http.StatusOK)
	cleaner, _ := e.session("beto@garrent.gt")

	// Con settings.appearance cambia colores, pero no el resto.
	palette := map[string]any{"primary": "#12304E", "accent": "#709AA4", "action": "#12304E", "background": "#F4F3F2"}
	expect(t, e.do(http.MethodPatch, settings, cleaner, map[string]any{"brand": palette}), http.StatusOK)
	expect(t, e.do(http.MethodPatch, settings, cleaner, map[string]any{"brand": palette, "nit": "1"}), http.StatusForbidden)
	expect(t, e.do(http.MethodPatch, settings, cleaner, map[string]any{"notification_sound": "gota"}), http.StatusForbidden)
	expect(t, e.do(http.MethodPatch, settings, cleaner, map[string]any{"late_grace_minutes": 120}), http.StatusForbidden)

	bad := e.do(http.MethodPatch, settings, admin, map[string]any{"notification_sound": "sirena"})
	expect(t, bad, http.StatusUnprocessableEntity)
	if field(bad) != "body.notification_sound" {
		t.Errorf("campo: %v", bad.body)
	}

	// La app abierta se entera al momento.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	go e.svc.Realtime.Run(ctx)
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(e.srv.URL, "http")+"/api/v1/ws?token="+cleaner, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	read := func() string {
		t.Helper()
		_, raw, err := conn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		return m["type"].(string)
	}
	if got := read(); got != "hello" {
		t.Fatalf("saludo: %s", got)
	}
	for i := 0; e.svc.Realtime.Connected(beto) == 0 && i < 50; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond) // el hub ya escucha el canal
	expect(t, e.do(http.MethodPatch, settings, admin, map[string]any{"notification_sound": "campana"}), http.StatusOK)
	if got := read(); got != "session.changed" {
		t.Errorf("tiempo real: %s", got)
	}

	soundOf := func() any {
		me := e.do(http.MethodGet, "/api/v1/auth/me", cleaner, nil)
		expect(t, me, http.StatusOK)
		return me.body["tenant"].(map[string]any)["notification_sound"]
	}
	if got := soundOf(); got != "campana" {
		t.Errorf("sonido de la empresa: %v", got)
	}
	mine := "/api/v1/notifications/sound"
	expect(t, e.do(http.MethodPut, mine, cleaner, map[string]any{"sound": "gota"}), http.StatusForbidden)
	expect(t, e.do(http.MethodPatch, settings, admin, map[string]any{"notification_sound_personal": true}), http.StatusOK)
	set := e.do(http.MethodPut, mine, cleaner, map[string]any{"sound": "gota"})
	expect(t, set, http.StatusOK)
	if set.body["sound"] != "gota" || set.body["company_sound"] != "campana" || soundOf() != "gota" {
		t.Errorf("sonido propio: %v", set.body)
	}
	// Al quitar el permiso manda otra vez el de la empresa.
	expect(t, e.do(http.MethodPatch, settings, admin, map[string]any{"notification_sound_personal": false}), http.StatusOK)
	if got := soundOf(); got != "campana" {
		t.Errorf("sin permiso manda la empresa: %v", got)
	}
	expect(t, e.do(http.MethodPatch, settings, admin, map[string]any{"notification_sound_personal": true}), http.StatusOK)
	expect(t, e.do(http.MethodPut, mine, cleaner, map[string]any{"sound": nil}), http.StatusOK)
	if got := soundOf(); got != "campana" {
		t.Errorf("null vuelve al de la empresa: %v", got)
	}
}
