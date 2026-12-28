//go:build integration

package server_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/smorareqs/argos-service/internal/modules/authz"
)

// Una persona sin permisos especiales manda una sugerencia con captura y
// registros; la ve completa quien administra ARGOS y nadie mas.
func TestFeedback(t *testing.T) {
	e := setup(t)
	o := &opsEnv{env: e}
	ctx := context.Background()
	garrent, costa := e.tenant("garrent", "Garrent"), e.tenant("costa", "Costa Limpia")
	e.member("ana@garrent.gt", map[uuid.UUID]authz.RoleKey{garrent: authz.RoleAdmin})
	e.member("maria@garrent.gt", map[uuid.UUID]authz.RoleKey{garrent: authz.RoleCleaner})
	e.member("rosa@costa.gt", map[uuid.UUID]authz.RoleKey{costa: authz.RoleAdmin})
	platform, _ := e.session(platformEmail)
	maria, _ := e.session("maria@garrent.gt")
	ana, _ := e.session("ana@garrent.gt")

	enabled := func(token string) any {
		return e.do(http.MethodGet, "/api/v1/auth/me", token, nil).body["tenant"].(map[string]any)["feedback_enabled"]
	}
	body := map[string]any{"title": "x", "description": "y"}
	if enabled(maria) != false {
		t.Error("nace apagado")
	}
	expect(t, e.do(http.MethodPost, "/api/v1/feedback", maria, body), http.StatusForbidden)

	// La plataforma lo prende, sin tocar los modulos; la empresa no puede.
	expect(t, e.do(http.MethodPatch, "/api/v1/platform/tenants/"+garrent.String(), ana, map[string]any{"feedback_enabled": true}), http.StatusForbidden)
	on := e.do(http.MethodPatch, "/api/v1/platform/tenants/"+garrent.String(), platform, map[string]any{"feedback_enabled": true})
	expect(t, on, http.StatusOK)
	if on.body["feedback_enabled"] != true || on.body["features"].(map[string]any)["reservations"] != true || enabled(maria) != true {
		t.Errorf("empresa: %v", on.body)
	}

	// Algo falla justo antes: el servidor lo recuerda.
	expect(t, e.do(http.MethodGet, "/api/v1/audit", maria, nil), http.StatusForbidden)
	expect(t, e.do(http.MethodGet, "/api/v1/files/"+uuid.NewString()+"/url", maria, nil), http.StatusNotFound)

	shot := o.uploadTo("feedback", maria, "screenshot", "image/webp", "captura.webp")
	// La captura no se abre desde la empresa, ni quien la subio ni su admin.
	expect(t, e.do(http.MethodGet, "/api/v1/files/"+shot+"/url", maria, nil), http.StatusNotFound)
	expect(t, e.do(http.MethodGet, "/api/v1/files/"+shot+"/url", ana, nil), http.StatusNotFound)
	// Tampoco se usa la que subio otra persona.
	stolen := e.do(http.MethodPost, "/api/v1/feedback", ana, map[string]any{"title": "x", "description": "y", "screenshot_file_id": shot})
	expect(t, stolen, http.StatusUnprocessableEntity)
	if field(stolen) != "body.screenshot_file_id" {
		t.Errorf("campo: %v", stolen.body)
	}

	now := time.Now().UTC().Format(time.RFC3339)
	sent := e.do(http.MethodPost, "/api/v1/feedback", maria, map[string]any{
		"title": "  No  guarda ", "description": " Le doy guardar\ny no pasa nada ", "route": "/tareas?dia=2026-12-27",
		"screen": "Tareas · Nueva tarea", "viewport": "390x844", "screenshot_file_id": shot,
		"activity": []map[string]any{
			{"at": now, "kind": "nav", "text": "/tareas"},
			{"at": now, "kind": "click", "text": "Guardar"},
			{"at": now, "kind": "http", "text": "/api/v1/tasks", "method": "POST", "status": 500, "request_id": "abc", "detail": strings.Repeat("a", 9000)},
			{"at": now, "kind": "error", "text": "TypeError\x00: x", "detail": "main.js:1"},
		},
	})
	expect(t, sent, http.StatusCreated)
	id := sent.body["id"].(string)
	// Una captura sirve para una sola sugerencia.
	expect(t, e.do(http.MethodPost, "/api/v1/feedback", maria, map[string]any{"title": "x", "description": "y", "screenshot_file_id": shot}),
		http.StatusUnprocessableEntity)
	for _, blank := range []map[string]any{{"title": "   ", "description": "y"}, {"title": "x", "description": " \n "}} {
		expect(t, e.do(http.MethodPost, "/api/v1/feedback", maria, blank), http.StatusUnprocessableEntity)
	}

	// La consola es solo de ARGOS.
	expect(t, e.do(http.MethodGet, "/api/v1/platform/feedback", ana, nil), http.StatusForbidden)
	expect(t, e.do(http.MethodGet, "/api/v1/platform/feedback/"+id, ana, nil), http.StatusForbidden)
	expect(t, e.do(http.MethodPatch, "/api/v1/platform/feedback/"+id, ana, map[string]any{"status": "done"}), http.StatusForbidden)

	detail := e.do(http.MethodGet, "/api/v1/platform/feedback/"+id, platform, nil)
	expect(t, detail, http.StatusOK)
	d := detail.body
	if d["title"] != "No guarda" || d["description"] != "Le doy guardar\ny no pasa nada" || d["status"] != "new" ||
		d["route"] != "/tareas?dia=2026-12-27" || d["viewport"] != "390x844" || d["platform"] != "web" ||
		d["company"].(map[string]any)["name"] != "Garrent" || d["author"].(map[string]any)["email"] != "maria@garrent.gt" ||
		d["role"] != "Colaborador de limpieza" || d["screenshot_url"] == nil || d["user_agent"] == "" {
		t.Errorf("detalle: %v", d)
	}
	activity := d["activity"].([]any)
	if len(activity) != 4 || len(activity[2].(map[string]any)["detail"].(string)) > 4100 || activity[3].(map[string]any)["text"] != "TypeError: x" {
		t.Errorf("registros: %v", len(activity))
	}
	serverLog := d["server_log"].([]any)
	var missing map[string]any
	for _, raw := range serverLog {
		if entry := raw.(map[string]any); entry["status"] == float64(404) && missing == nil {
			missing = entry
		}
	}
	if missing == nil || missing["error"] != "El archivo no existe." || missing["request_id"] == "" || !strings.HasPrefix(missing["path"].(string), "/api/v1/files/") {
		t.Errorf("servidor: %v", serverLog)
	}
	if d["errors"].(float64) < 2 {
		t.Errorf("fallas: %v", d["errors"])
	}

	// Ana manda otra desde una empresa en solo lectura.
	if _, err := testDB.Pool().Exec(ctx, `UPDATE shared.subscriptions SET status = 'suspended' WHERE tenant_id = $1`, garrent); err != nil {
		t.Fatal(err)
	}
	expect(t, e.do(http.MethodPost, "/api/v1/feedback", ana, body), http.StatusCreated)

	list := func(query string) response {
		res := e.do(http.MethodGet, "/api/v1/platform/feedback"+query, platform, nil)
		expect(t, res, http.StatusOK)
		return res
	}
	first := list("?limit=1")
	if len(items(first)) != 1 || items(first)[0]["title"] != "x" || first.body["counts"].(map[string]any)["new"] != float64(2) {
		t.Fatalf("primera pagina: %v", first.body)
	}
	second := list("?limit=1&cursor=" + first.body["next_cursor"].(string))
	if len(items(second)) != 1 || items(second)[0]["id"] != id || second.body["next_cursor"] != nil {
		t.Errorf("segunda pagina: %v", second.body)
	}
	if got := list("?tenant_id=" + costa.String()); len(items(got)) != 0 || got.body["counts"].(map[string]any)["new"] != float64(0) {
		t.Errorf("otra empresa: %v", got.body)
	}
	expect(t, e.do(http.MethodGet, "/api/v1/platform/feedback?tenant_id=x", platform, nil), http.StatusUnprocessableEntity)

	done := e.do(http.MethodPatch, "/api/v1/platform/feedback/"+id, platform, map[string]any{"status": "done"})
	expect(t, done, http.StatusOK)
	if done.body["status"] != "done" || done.body["handled_by"] != "Admin ARGOS" || done.body["handled_at"] == nil {
		t.Errorf("estado: %v", done.body)
	}
	if got := list("?status=done"); len(items(got)) != 1 || got.body["counts"].(map[string]any)["new"] != float64(1) {
		t.Errorf("por estado: %v", got.body)
	}
	expect(t, e.do(http.MethodPatch, "/api/v1/platform/feedback/"+uuid.NewString(), platform, map[string]any{"status": "done"}), http.StatusNotFound)

	// A los 90 dias la captura se borra y el texto se queda.
	if _, err := testDB.Pool().Exec(ctx, `UPDATE tenant_garrent.files SET expires_at = now() - interval '1 minute' WHERE id = $1`, shot); err != nil {
		t.Fatal(err)
	}
	if _, err := testDB.Pool().Exec(ctx, `UPDATE shared.feedback SET screenshot_expires_at = now() - interval '1 minute' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if n, err := e.svc.Files.Retention(ctx); err != nil || n != 1 {
		t.Fatalf("retencion: %d %v", n, err)
	}
	detail = e.do(http.MethodGet, "/api/v1/platform/feedback/"+id, platform, nil)
	expect(t, detail, http.StatusOK)
	if detail.body["screenshot_url"] != nil || detail.body["has_screenshot"] != false || detail.body["title"] != "No guarda" {
		t.Errorf("vencida: %v", detail.body)
	}
}

// Quien manda sin parar espera, y borrar la cuenta no borra lo que dijo.
func TestFeedbackLimitAndDeletedAuthor(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	garrent := e.tenant("garrent", "Garrent")
	user := e.member("maria@garrent.gt", map[uuid.UUID]authz.RoleKey{garrent: authz.RoleCleaner})
	if _, err := testDB.Pool().Exec(ctx, `UPDATE shared.tenants SET feedback_enabled = true`); err != nil {
		t.Fatal(err)
	}
	maria, _ := e.session("maria@garrent.gt")
	body := map[string]any{"title": "x", "description": "y"}
	for range 20 {
		expect(t, e.do(http.MethodPost, "/api/v1/feedback", maria, body), http.StatusCreated)
	}
	expect(t, e.do(http.MethodPost, "/api/v1/feedback", maria, body), http.StatusTooManyRequests)

	if _, err := testDB.Pool().Exec(ctx, `DELETE FROM shared.users WHERE id = $1`, user); err != nil {
		t.Fatal(err)
	}
	platform, _ := e.session(platformEmail)
	res := e.do(http.MethodGet, "/api/v1/platform/feedback?limit=1", platform, nil)
	expect(t, res, http.StatusOK)
	if len(items(res)) != 1 || items(res)[0]["author"] != nil {
		t.Errorf("sin autor: %v", res.body)
	}
}
