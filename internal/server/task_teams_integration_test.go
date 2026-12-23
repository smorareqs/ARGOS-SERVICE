//go:build integration

package server_test

import (
	"context"
	"net/http"
	"testing"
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
	expect(t, o.do(http.MethodPost, url+"/my-part", o.cleaner, map[string]any{"done": true}), http.StatusForbidden)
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
