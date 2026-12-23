//go:build integration

package server_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/modules/tasks"
)

// Pruebas de fase08.md: tareas en equipo, checklist propio y plantillas.

func TestTaskTeamsAndTemplates(t *testing.T) {
	e := setup(t)
	o := e.ops()
	expect(t, o.do(http.MethodPost, "/api/v1/checklist-templates", o.admin, map[string]any{
		"name": "Estándar", "is_default": true, "items": []map[string]any{
			{"section": "Baño", "text": "Desinfectar", "requires_before_after": true},
		},
	}), http.StatusCreated)
	p := o.property("TB-504", map[string]any{"access_info": "Caja 4821"})
	o.assign(p, "maria@garrent.gt")
	maria := o.ids["maria@garrent.gt"].String()
	var helper string
	if err := testDB.Pool().QueryRow(context.Background(), `
		SELECT m.user_id FROM shared.memberships m JOIN shared.roles r ON r.id = m.role_id
		JOIN shared.tenants t ON t.id = m.tenant_id
		WHERE r.key = 'maintenance' AND t.schema_name = 'tenant_garrent' LIMIT 1`).Scan(&helper); err != nil {
		t.Fatal(err)
	}

	// Lo que copiaria la propiedad, para ajustarlo.
	def := o.do(http.MethodGet, "/api/v1/tasks/default-checklist?property_id="+p, o.super, nil)
	expect(t, def, http.StatusOK)
	if items := def.body["items"].([]any); len(items) != 1 || items[0].(map[string]any)["requires_before_after"] != true {
		t.Errorf("checklist por defecto: %v", def.body)
	}

	// Plantillas: limpieza no las administra; el nombre no se repite.
	tplBody := map[string]any{
		"name": "Cama y baño", "type": "touch_up", "start": "09:00", "end": "11:00", "assignee_id": maria,
		"helpers": []map[string]any{{"user_id": helper, "areas": []string{"Baño"}}},
		"items": []map[string]any{
			{"section": "Habitación", "text": "Limpiar cama", "requires_before_after": true},
			{"section": "Habitación", "text": "Doblar toallas"},
			{"section": "Baño", "text": "Desinfectar"},
		},
	}
	expect(t, o.do(http.MethodPost, "/api/v1/task-templates", o.cleaner, tplBody), http.StatusForbidden)
	expect(t, o.do(http.MethodGet, "/api/v1/task-templates", o.cleaner, nil), http.StatusForbidden)
	tpl := o.do(http.MethodPost, "/api/v1/task-templates", o.admin, tplBody)
	expect(t, tpl, http.StatusCreated)
	expect(t, o.do(http.MethodPost, "/api/v1/task-templates", o.admin, tplBody), http.StatusUnprocessableEntity)
	tplID := tpl.body["id"].(string)
	tplBody["notes"] = "Con toallas nuevas"
	put := o.do(http.MethodPut, "/api/v1/task-templates/"+tplID, o.admin, tplBody)
	expect(t, put, http.StatusOK)
	if put.body["notes"] != "Con toallas nuevas" || len(put.body["items"].([]any)) != 3 {
		t.Errorf("plantilla: %v", put.body)
	}

	// El subempleado tambien necesita la propiedad y no puede ser el encargado.
	create := map[string]any{
		"type": "touch_up", "property_id": p, "date": today(), "start": "09:00", "end": "11:00", "assignee_id": maria,
		"template_id": tplID, "helpers": []map[string]any{{"user_id": helper, "areas": []string{" baño "}}},
	}
	expect(t, o.do(http.MethodPost, "/api/v1/tasks", o.super, create), http.StatusUnprocessableEntity)
	if _, err := testDB.Pool().Exec(context.Background(),
		`INSERT INTO tenant_garrent.property_assignments (property_id, user_id) VALUES ($1, $2)`, p, helper); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []map[string]any{
		{"assignee_id": nil},
		{"helpers": []map[string]any{{"user_id": maria}}},
	} {
		body := map[string]any{}
		for k, v := range create {
			body[k] = v
		}
		for k, v := range bad {
			body[k] = v
		}
		expect(t, o.do(http.MethodPost, "/api/v1/tasks", o.super, body), http.StatusUnprocessableEntity)
	}
	res := o.do(http.MethodPost, "/api/v1/tasks", o.super, create)
	expect(t, res, http.StatusCreated)
	id := res.body["id"].(string)
	if res.body["title"] != "Cama y baño" || len(res.body["helpers"].([]any)) != 1 || len(res.body["checklist"].([]any)) != 2 {
		t.Fatalf("tarea de plantilla: %v", res.body)
	}
	list := o.do(http.MethodGet, "/api/v1/task-templates", o.super, nil)
	expect(t, list, http.StatusOK)
	if len(list.list) != 1 || list.list[0].(map[string]any)["times_used"].(float64) != 1 {
		t.Errorf("uso de la plantilla: %v", list.list)
	}
	var notified int
	if err := testDB.Pool().QueryRow(context.Background(), `
		SELECT count(*) FROM tenant_garrent.notifications WHERE recipient_user_id = $1 AND type = 'task_assigned'`, helper).Scan(&notified); err != nil {
		t.Fatal(err)
	}
	if notified != 1 {
		t.Errorf("aviso al subempleado: %d", notified)
	}

	// La ve en "mias" y con el acceso de hoy; quien no es del equipo, no la toca.
	mine := o.do(http.MethodGet, "/api/v1/tasks?mine=true&date="+today(), o.maint, nil)
	expect(t, mine, http.StatusOK)
	if got := ids(mine); len(got) != 1 || got[0] != id {
		t.Errorf("subempleado ve %v", got)
	}
	expect(t, o.do(http.MethodGet, "/api/v1/properties/"+p+"/access-info", o.maint, nil), http.StatusOK)

	// Checklist propio: se cambia antes de iniciar, no despues.
	url := "/api/v1/tasks/" + id
	items := []map[string]any{
		{"section": "Habitación", "text": "Limpiar cama"},
		{"section": "Baño", "text": "Desinfectar", "requires_before_after": true},
	}
	expect(t, o.do(http.MethodPut, url+"/checklist", o.cleaner, map[string]any{"items": items}), http.StatusForbidden)
	expect(t, o.do(http.MethodPut, url+"/checklist", o.super, map[string]any{"items": items}), http.StatusOK)
	started := o.do(http.MethodPost, url+"/start", o.cleaner, map[string]any{"lat": 14.6, "lng": -90.5})
	expect(t, started, http.StatusOK)
	expect(t, o.do(http.MethodPut, url+"/checklist", o.super, map[string]any{"items": items}), http.StatusUnprocessableEntity)
	its := started.body["items"].([]any)
	if len(its) != 2 || started.body["can_close"] != true {
		t.Fatalf("al iniciar: %v", started.body)
	}
	bed := its[0].(map[string]any)["id"].(string)
	bath := its[1].(map[string]any)["id"].(string)

	// Cada quien en su area; terminar la parte exige sus puntos y fotos.
	done := map[string]any{"is_done": true}
	expect(t, o.do(http.MethodPatch, url+"/checklist/"+bed, o.maint, done), http.StatusForbidden)
	expect(t, o.do(http.MethodPost, url+"/my-part", o.super, map[string]any{"done": true}), http.StatusForbidden)
	expect(t, o.do(http.MethodPost, url+"/my-part", o.maint, map[string]any{"done": true}), http.StatusUnprocessableEntity)
	marked := o.do(http.MethodPatch, url+"/checklist/"+bath, o.maint, done)
	expect(t, marked, http.StatusOK)
	if marked.body["done_by_name"] == nil {
		t.Errorf("quien lo marco: %v", marked.body)
	}
	expect(t, o.do(http.MethodPost, url+"/my-part", o.maint, map[string]any{"done": true}), http.StatusUnprocessableEntity)
	o.taskPhoto(o.maint, "before", bath)
	o.taskPhoto(o.maint, "after", bath)
	part := o.do(http.MethodPost, url+"/my-part", o.maint, map[string]any{"done": true})
	expect(t, part, http.StatusOK)
	if part.body["helpers"].([]any)[0].(map[string]any)["done_at"] == nil || part.body["can_execute"] != true || part.body["can_close"] != false ||
		part.body["my_helper_id"] != helper {
		t.Errorf("parte terminada: %v", part.body)
	}

	// Solo el encargado cierra.
	closeBody := map[string]any{"lat": 14.6, "lng": -90.5}
	expect(t, o.do(http.MethodPost, url+"/complete", o.maint, closeBody), http.StatusForbidden)
	expect(t, o.do(http.MethodPatch, url+"/checklist/"+bed, o.cleaner, done), http.StatusOK)
	expect(t, o.do(http.MethodPost, url+"/complete", o.cleaner, closeBody), http.StatusOK)
	expect(t, o.do(http.MethodPut, url+"/helpers", o.super, map[string]any{"helpers": []any{}}), http.StatusUnprocessableEntity)

	// Un checklist vacio a proposito no vuelve a copiar el de la propiedad, y
	// el subempleado que pasa a encargado deja de ser subempleado.
	empty := o.do(http.MethodPost, "/api/v1/tasks", o.super, map[string]any{
		"type": "touch_up", "property_id": p, "date": today(), "start": "12:00", "end": "13:00", "assignee_id": maria,
		"title": "Preparar cuna", "items": []any{}, "helpers": []map[string]any{{"user_id": helper}},
	})
	expect(t, empty, http.StatusCreated)
	url = "/api/v1/tasks/" + empty.body["id"].(string)
	moved := o.do(http.MethodPost, url+"/reschedule", o.super, map[string]any{"assignee_id": helper, "reason": "Cambio"})
	expect(t, moved, http.StatusOK)
	if len(moved.body["helpers"].([]any)) != 0 {
		t.Errorf("sigue de subempleado: %v", moved.body["helpers"])
	}
	expect(t, o.do(http.MethodPut, url+"/helpers", o.super, map[string]any{
		"helpers": []map[string]any{{"user_id": maria, "areas": []string{"Terraza"}}},
	}), http.StatusOK)
	run := o.do(http.MethodPost, url+"/start", o.cleaner, map[string]any{"lat": 14.6, "lng": -90.5})
	expect(t, run, http.StatusOK)
	if len(run.body["items"].([]any)) != 0 || run.body["assignee_id"] != helper {
		t.Errorf("inicia el subempleado: %v", run.body)
	}

	expect(t, o.do(http.MethodDelete, "/api/v1/task-templates/"+tplID, o.admin, nil), http.StatusNoContent)
	expect(t, o.do(http.MethodDelete, "/api/v1/task-templates/"+tplID, o.admin, nil), http.StatusNotFound)
}

// El tiempo de cada integrante, la devolucion de una sola area y las metricas
// del equipo.
func TestTaskWorkTimes(t *testing.T) {
	e := setup(t)
	o := e.ops()
	ctx := context.Background()
	o.employee("maria@garrent.gt", map[string]any{"pay_type": "per_cleaning", "pay_rate": 150})
	p := o.property("TW-101", nil)
	maria := o.ids["maria@garrent.gt"].String()
	var helper string
	if err := testDB.Pool().QueryRow(ctx, `
		SELECT m.user_id FROM shared.memberships m JOIN shared.roles r ON r.id = m.role_id
		JOIN shared.tenants t ON t.id = m.tenant_id
		WHERE r.key = 'maintenance' AND t.schema_name = 'tenant_garrent' LIMIT 1`).Scan(&helper); err != nil {
		t.Fatal(err)
	}
	expect(t, o.do(http.MethodPut, "/api/v1/properties/"+p+"/assignments", o.admin,
		map[string]any{"user_ids": []string{maria, helper}}), http.StatusOK)
	task := o.do(http.MethodPost, "/api/v1/tasks", o.super, map[string]any{
		"type": "touch_up", "property_id": p, "date": today(), "start": "09:00", "end": "11:00", "assignee_id": maria,
		"helpers": []map[string]any{{"user_id": helper, "areas": []string{"baño"}}},
		"items": []map[string]any{
			{"section": "Habitación", "text": "Limpiar cama"}, {"section": "Baño", "text": "Desinfectar"},
		},
	})
	expect(t, task, http.StatusCreated)
	url := "/api/v1/tasks/" + task.body["id"].(string)
	gps := map[string]any{"lat": 14.6, "lng": -90.5}
	done, start := map[string]any{"done": true}, map[string]any{"done": false}

	// last ajusta un tramo terminado para que dure esos minutos.
	last := func(user string, minutes int) {
		t.Helper()
		tag, err := testDB.Pool().Exec(ctx, `
			UPDATE tenant_garrent.task_work SET started_at = ended_at - make_interval(mins => $2)
			WHERE id = (SELECT id FROM tenant_garrent.task_work WHERE user_id = $1 AND ended_at IS NOT NULL
			            ORDER BY ended_at DESC LIMIT 1)`, user, minutes)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("sin tramo de %s: %v", user, err)
		}
	}
	// work devuelve segundos, segundos de correccion y si sigue trabajando.
	work := func(user string) (float64, float64, bool) {
		t.Helper()
		res := o.do(http.MethodGet, url, o.super, nil)
		expect(t, res, http.StatusOK)
		for _, raw := range res.body["work"].([]any) {
			if w := raw.(map[string]any); w["user_id"] == user {
				return w["seconds"].(float64), w["rework_seconds"].(float64), w["running_since"] != nil
			}
		}
		return -1, -1, false
	}

	run := o.do(http.MethodPost, url+"/start", o.cleaner, gps)
	expect(t, run, http.StatusOK)
	bed := run.body["items"].([]any)[0].(map[string]any)["id"].(string)
	bath := run.body["items"].([]any)[1].(map[string]any)["id"].(string)
	if _, _, on := work(maria); !on {
		t.Error("al iniciar corre el tiempo del encargado")
	}
	if s, _, _ := work(helper); s != -1 {
		t.Error("el subempleado no ha empezado")
	}
	expect(t, o.do(http.MethodPost, url+"/my-part", o.maint, start), http.StatusOK)
	expect(t, o.do(http.MethodPatch, url+"/checklist/"+bath, o.maint, map[string]any{"is_done": true}), http.StatusOK)
	mine := o.do(http.MethodPost, url+"/my-part", o.maint, done)
	expect(t, mine, http.StatusOK)
	if len(mine.body["work"].([]any)) != 1 {
		t.Errorf("el subempleado solo ve su tiempo: %v", mine.body["work"])
	}
	last(helper, 20)
	// El encargado termina lo suyo y espera: esa espera no se le cuenta.
	expect(t, o.do(http.MethodPatch, url+"/checklist/"+bed, o.cleaner, map[string]any{"is_done": true}), http.StatusOK)
	expect(t, o.do(http.MethodPost, url+"/my-part", o.cleaner, done), http.StatusOK)
	last(maria, 30)

	// Desayuno o almuerzo: se detiene y sigue.
	expect(t, o.do(http.MethodPost, url+"/my-part", o.cleaner, start), http.StatusOK)
	paused := time.Now()
	inTenant := func(fn func(q database.Querier) error) {
		t.Helper()
		if err := testDB.InTx(database.WithTenantSchema(ctx, "tenant_garrent"), fn); err != nil {
			t.Fatal(err)
		}
	}
	uid := o.ids["maria@garrent.gt"]
	inTenant(func(q database.Querier) error { return tasks.PauseWork(ctx, q, uid, paused) })
	if _, _, on := work(maria); on {
		t.Error("en pausa no corre")
	}
	inTenant(func(q database.Querier) error { return tasks.ResumeWork(ctx, q, uid, paused, time.Now()) })
	if _, _, on := work(maria); !on {
		t.Error("al volver de la pausa sigue")
	}
	// Lo mismo al marcar el desayuno en la asistencia.
	expect(t, o.do(http.MethodPost, "/api/v1/attendance/clock-in", o.cleaner, gps), http.StatusCreated)
	expect(t, o.do(http.MethodPost, "/api/v1/attendance/breaks/start", o.cleaner, map[string]any{"kind": "breakfast"}), http.StatusOK)
	if _, _, on := work(maria); on {
		t.Error("en el desayuno no corre")
	}
	expect(t, o.do(http.MethodPost, "/api/v1/attendance/breaks/end", o.cleaner, nil), http.StatusOK)
	if _, _, on := work(maria); !on {
		t.Error("al volver del desayuno sigue")
	}
	expect(t, o.do(http.MethodPost, url+"/complete", o.cleaner, gps), http.StatusOK)

	// Devuelven solo el baño: le suma tiempo solo a quien lo hizo.
	expect(t, o.do(http.MethodPost, url+"/return", o.super, map[string]any{"note": "Espejo", "areas": []string{"Sala"}}), http.StatusUnprocessableEntity)
	ret := o.do(http.MethodPost, url+"/return", o.super, map[string]any{"note": "Espejo", "areas": []string{"Baño"}})
	expect(t, ret, http.StatusOK)
	if to := ret.body["returned_to"].([]any); len(to) != 1 || to[0] != helper {
		t.Fatalf("le toca al del baño: %v", ret.body["returned_to"])
	}
	expect(t, o.do(http.MethodPost, url+"/start", o.cleaner, gps), http.StatusOK)
	if _, _, on := work(maria); on {
		t.Error("al encargado no se le suma la corrección del baño")
	}
	expect(t, o.do(http.MethodPost, url+"/my-part", o.maint, start), http.StatusOK)
	expect(t, o.do(http.MethodPost, url+"/my-part", o.maint, done), http.StatusOK)
	last(helper, 10)
	expect(t, o.do(http.MethodPost, url+"/complete", o.cleaner, gps), http.StatusOK)
	if s, r, _ := work(helper); s < 1799 || s > 1802 || r < 599 || r > 601 {
		t.Errorf("subempleado: %v s, %v corrigiendo", s, r)
	}
	if s, r, _ := work(maria); s < 1799 || s > 1810 || r != 0 {
		t.Errorf("encargada: %v s, %v corrigiendo", s, r)
	}

	// En las metricas cuenta para los dos, pero es una sola limpieza.
	board := o.do(http.MethodGet, "/api/v1/metrics/board?range=7d", o.admin, nil)
	expect(t, board, http.StatusOK)
	if tot := board.body["totals"].(map[string]any); tot["cleanings"] != float64(1) || tot["returned"] != float64(1) {
		t.Errorf("totales: %v", tot)
	}
	seen := 0
	for _, raw := range board.body["people"].([]any) {
		m := raw.(map[string]any)
		switch m["id"] {
		case maria:
			seen++
			if m["cleanings"] != float64(1) || m["avg_minutes"] != float64(30) || m["returned"] != float64(0) || m["rework_minutes"] != float64(0) {
				t.Errorf("encargada en métricas: %v", m)
			}
		case helper:
			seen++
			areas := m["areas"].([]any)
			if m["cleanings"] != float64(1) || m["avg_minutes"] != float64(30) || m["returned"] != float64(1) ||
				m["rework_minutes"] != float64(10) || m["team_cleanings"] != float64(1) || len(areas) != 1 ||
				areas[0].(map[string]any)["avg_minutes"] != float64(30) {
				t.Errorf("subempleado en métricas: %v", m)
			}
		}
	}
	if seen != 2 {
		t.Errorf("faltan personas: %v", board.body["people"])
	}
}
