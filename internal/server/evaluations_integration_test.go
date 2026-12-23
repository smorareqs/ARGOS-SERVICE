//go:build integration

package server_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/core/events"
	"github.com/smorareqs/argos-service/internal/modules/authz"
	"github.com/smorareqs/argos-service/internal/modules/evaluations"
)

// Evaluaciones del personal (fase07.md §4.8): plantillas de ARGOS que se
// copian y se editan, quien evalua a quien segun su area, las internas que el
// evaluado no ve, el acuse que la cierra y el aislamiento entre empresas.

// answersFor responde todo el formato con el valor mas alto (o el que diga set).
func answersFor(tpl map[string]any, set map[string]int) []map[string]any {
	def := tpl["definition"].(map[string]any)
	top := def["scale"].([]any)[0].(map[string]any)["points"]
	out := []map[string]any{}
	for _, s := range def["sections"].([]any) {
		for _, raw := range s.(map[string]any)["items"].([]any) {
			it := raw.(map[string]any)
			id := it["id"].(string)
			a := map[string]any{"item_id": id}
			switch it["type"] {
			case "rating":
				a["value"] = top
			case "choice":
				a["value"] = 0
			case "number":
				a["value"] = it["max"]
			default:
				a["text"] = "Buen trabajo."
			}
			if v, ok := set[id]; ok {
				a["value"] = v
			}
			out = append(out, a)
		}
	}
	return out
}

func adopt(o *opsEnv, key string) map[string]any {
	o.t.Helper()
	res := o.do(http.MethodPost, "/api/v1/evaluation-catalog/"+key+"/adopt", o.admin, nil)
	expect(o.t, res, http.StatusCreated)
	return res.body
}

func TestEvaluationTemplates(t *testing.T) {
	e := setup(t)
	o := e.ops()
	h := o.hr()

	// Solo quien administra ve y copia el catalogo; quien evalua lee los formatos.
	expect(t, o.do(http.MethodGet, "/api/v1/evaluation-catalog", h.housekeeper, nil), http.StatusForbidden)
	expect(t, o.do(http.MethodPost, "/api/v1/evaluation-catalog/attitude/adopt", o.super, nil), http.StatusForbidden)
	expect(t, o.do(http.MethodGet, "/api/v1/evaluation-templates", o.cleaner, nil), http.StatusForbidden)
	expect(t, o.do(http.MethodPost, "/api/v1/evaluation-catalog/otra/adopt", o.admin, nil), http.StatusNotFound)

	tpl := adopt(o, "cleaning_quality")
	if again := adopt(o, "cleaning_quality"); again["name"] != "Calidad de limpieza (2)" {
		t.Fatalf("segunda copia: %v", again["name"])
	}
	res := o.do(http.MethodGet, "/api/v1/evaluation-catalog", o.admin, nil)
	expect(t, res, http.StatusOK)
	adopted := map[string]bool{}
	for _, c := range items(res) {
		adopted[c["key"].(string)] = c["adopted"].(bool)
	}
	if len(adopted) != 4 || !adopted["cleaning_quality"] || adopted["attitude"] {
		t.Fatalf("catalogo: %v", adopted)
	}
	res = o.do(http.MethodGet, "/api/v1/evaluation-templates", h.housekeeper, nil)
	expect(t, res, http.StatusOK)
	if len(items(res)) != 2 {
		t.Fatalf("formatos: %d", len(items(res)))
	}

	// Editar: nombre repetido y formato sin nada que calificar.
	id := tpl["id"].(string)
	def := tpl["definition"].(map[string]any)
	res = o.do(http.MethodPut, "/api/v1/evaluation-templates/"+id, o.admin, map[string]any{"name": "calidad de limpieza (2)", "definition": def})
	expect(t, res, http.StatusUnprocessableEntity)
	if field(res) != "body.name" {
		t.Fatalf("nombre repetido: %v", res.body)
	}
	res = o.do(http.MethodPost, "/api/v1/evaluation-templates", o.admin, map[string]any{"name": "Propio", "definition": map[string]any{
		"scale":    []any{map[string]any{"points": 1}, map[string]any{"points": 2}},
		"sections": []any{map[string]any{"title": "General", "items": []any{map[string]any{"type": "text", "label": "Notas"}}}},
	}})
	expect(t, res, http.StatusUnprocessableEntity)
	if field(res) != "body.definition.sections" {
		t.Fatalf("sin criterios: %v", res.body)
	}
	res = o.do(http.MethodPost, "/api/v1/evaluation-templates", o.admin, map[string]any{"name": "Propio", "definition": map[string]any{
		"scale":    []any{map[string]any{"points": 1}, map[string]any{"points": 2}},
		"sections": []any{map[string]any{"title": "General", "items": []any{map[string]any{"type": "rating", "label": "Atención"}}}},
	}})
	expect(t, res, http.StatusCreated)
	if res.body["catalog_key"] != nil {
		t.Fatalf("formato propio: %v", res.body["catalog_key"])
	}
}

func TestEvaluationFlow(t *testing.T) {
	e := setup(t)
	o := e.ops()
	h := o.hr()
	var sent []string
	record := func(_ context.Context, _ database.Querier, ev events.Event) error {
		for _, u := range ev.Data.(evaluations.EvaluationEvent).RecipientUserIDs {
			sent = append(sent, ev.Type+":"+u.String())
		}
		return nil
	}
	o.svc.Events.Subscribe(evaluations.EventShared, record)
	o.svc.Events.Subscribe(evaluations.EventAcknowledged, record)

	maria := h.staff("maria@garrent.gt", map[string]any{})
	hilda := h.staff("hilda@garrent.gt", map[string]any{"position": "Ama de llaves"})
	luis := h.staff("luis@garrent.gt", map[string]any{})
	h.staff("jorge@garrent.gt", map[string]any{"position": "Supervisor"})
	unit := o.property("TB-504", nil)
	cleaning, weekly := adopt(o, "cleaning_quality"), adopt(o, "weekly_performance")
	today := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)

	people := func(token string) []string {
		res := o.do(http.MethodGet, "/api/v1/evaluations/people", token, nil)
		expect(t, res, http.StatusOK)
		out := []string{}
		for _, p := range items(res) {
			out = append(out, p["employee_id"].(string))
		}
		return out
	}
	if got := people(h.housekeeper); !slices.Equal(got, []string{maria}) {
		t.Fatalf("la ama de llaves evalua a su area, sin ella: %v", got)
	}
	if got := people(o.super); !slices.Contains(got, luis) || !slices.Contains(got, hilda) {
		t.Fatalf("supervision evalua a todas las areas: %v", got)
	}

	body := func(tpl map[string]any, employee string, set map[string]int) map[string]any {
		return map[string]any{"template_id": tpl["id"], "employee_id": employee, "evaluated_on": today, "answers": answersFor(tpl, set)}
	}
	post := func(token string, b map[string]any) response {
		return o.do(http.MethodPost, "/api/v1/evaluations", token, b)
	}
	expect(t, post(o.cleaner, body(cleaning, maria, nil)), http.StatusForbidden)
	for _, c := range []struct {
		name, field string
		body        map[string]any
		token       string
	}{
		{"otra area", "body.employee_id", body(cleaning, luis, nil), h.housekeeper},
		{"a si misma", "body.employee_id", body(cleaning, hilda, nil), h.housekeeper},
		{"fuera de la escala", "body.answers.cama", body(cleaning, maria, map[string]int{"cama": 6}), h.housekeeper},
	} {
		res := post(c.token, c.body)
		expect(t, res, http.StatusUnprocessableEntity)
		if field(res) != c.field {
			t.Fatalf("%s: %v", c.name, res.body)
		}
	}
	future := body(cleaning, maria, nil)
	future["evaluated_on"] = time.Now().AddDate(0, 0, 3).Format(time.DateOnly)
	expect(t, post(h.housekeeper, future), http.StatusUnprocessableEntity)
	noUnit := body(weekly, maria, nil)
	noUnit["property_id"] = unit
	res := post(h.housekeeper, noUnit)
	expect(t, res, http.StatusUnprocessableEntity)
	if field(res) != "body.property_id" {
		t.Fatalf("formato sin propiedad: %v", res.body)
	}

	// Interna: 53 de 60 es "Regular"; la evaluada no se entera ni la ve.
	in := body(cleaning, maria, map[string]int{"cama": 1, "polvo": 2})
	in["property_id"] = unit
	res = post(h.housekeeper, in)
	expect(t, res, http.StatusCreated)
	internal := res.body["id"].(string)
	if num(res.body["score"]) != 53 || num(res.body["max_score"]) != 60 || num(res.body["percent"]) != 88 ||
		res.body["result_label"] != "Regular" || res.body["property_code"] != "TB-504" || res.body["shared"] != false {
		t.Fatalf("evaluacion de limpieza: %v", res.body)
	}
	expect(t, o.do(http.MethodGet, "/api/v1/evaluations/"+internal, o.cleaner, nil), http.StatusNotFound)
	expect(t, o.do(http.MethodPost, "/api/v1/evaluations/"+internal+"/acknowledge", o.cleaner, map[string]any{}), http.StatusNotFound)
	expect(t, o.do(http.MethodGet, "/api/v1/evaluations/"+internal, h.lead, nil), http.StatusNotFound)
	if len(sent) != 0 {
		t.Fatalf("una interna no avisa: %v", sent)
	}

	// Compartida: la evaluada la ve; editar la plantilla no la cambia.
	res = post(h.housekeeper, body(weekly, maria, map[string]int{"tiempo": 1}))
	expect(t, res, http.StatusCreated)
	shared := res.body["id"].(string)
	if num(res.body["score"]) != 17 || res.body["result_label"] != "Excelente" {
		t.Fatalf("desempeño semanal: %v %v", res.body["score"], res.body["result_label"])
	}
	def := weekly["definition"].(map[string]any)
	def["scale"].([]any)[0].(map[string]any)["label"] = "Sobresaliente"
	expect(t, o.do(http.MethodPut, "/api/v1/evaluation-templates/"+weekly["id"].(string), o.admin,
		map[string]any{"name": "Semana de prueba", "definition": def}), http.StatusOK)
	res = o.do(http.MethodGet, "/api/v1/evaluations/"+shared, o.cleaner, nil)
	expect(t, res, http.StatusOK)
	scale := res.body["definition"].(map[string]any)["scale"].([]any)
	if res.body["template_name"] != "Desempeño semanal" || scale[0].(map[string]any)["label"] != "Excelente" {
		t.Fatalf("la evaluacion guarda su formato: %v %v", res.body["template_name"], scale[0])
	}
	res = o.do(http.MethodGet, "/api/v1/evaluations", o.cleaner, nil)
	expect(t, res, http.StatusOK)
	if list := items(res); len(list) != 1 || list[0]["id"] != shared || list[0]["can"].(map[string]any)["acknowledge"] != true {
		t.Fatalf("la colaboradora ve solo la compartida: %v", list)
	}
	res = o.do(http.MethodGet, "/api/v1/evaluations?employee_id="+maria, o.super, nil)
	expect(t, res, http.StatusOK)
	if len(items(res)) != 2 {
		t.Fatalf("supervision ve las dos: %d", len(items(res)))
	}

	// Corregir: quien la hizo o RR. HH.; con el acuse queda cerrada.
	fix := map[string]any{"evaluated_on": today, "answers": answersFor(weekly, map[string]int{"tiempo": 2, "calidad": 1})}
	expect(t, o.do(http.MethodPut, "/api/v1/evaluations/"+shared, o.super, fix), http.StatusForbidden)
	res = o.do(http.MethodPut, "/api/v1/evaluations/"+shared, h.housekeeper, fix)
	expect(t, res, http.StatusOK)
	if num(res.body["score"]) != 15 || res.body["result_label"] != "Bueno" {
		t.Fatalf("corregida: %v", res.body)
	}
	expect(t, o.do(http.MethodPost, "/api/v1/evaluations/"+shared+"/acknowledge", h.housekeeper, map[string]any{}), http.StatusNotFound)
	res = o.do(http.MethodPost, "/api/v1/evaluations/"+shared+"/acknowledge", o.cleaner, map[string]any{"note": "Voy a mejorar mi tiempo."})
	expect(t, res, http.StatusOK)
	if res.body["acknowledged_at"] == nil || res.body["acknowledgement_note"] != "Voy a mejorar mi tiempo." {
		t.Fatalf("acuse: %v", res.body)
	}
	expect(t, o.do(http.MethodPost, "/api/v1/evaluations/"+shared+"/acknowledge", o.cleaner, map[string]any{}), http.StatusConflict)
	expect(t, o.do(http.MethodPut, "/api/v1/evaluations/"+shared, o.admin, fix), http.StatusConflict)
	expect(t, o.do(http.MethodDelete, "/api/v1/evaluations/"+shared, h.housekeeper, nil), http.StatusConflict)
	want := []string{
		evaluations.EventShared + ":" + o.ids["maria@garrent.gt"].String(),
		evaluations.EventAcknowledged + ":" + o.ids["hilda@garrent.gt"].String(),
	}
	if !slices.Equal(sent, want) {
		t.Fatalf("eventos: %v", sent)
	}

	// Borrar el formato deja las evaluaciones; la interna sin acuse se borra.
	expect(t, o.do(http.MethodDelete, "/api/v1/evaluation-templates/"+cleaning["id"].(string), o.admin, nil), http.StatusNoContent)
	res = o.do(http.MethodGet, "/api/v1/evaluations/"+internal, h.housekeeper, nil)
	expect(t, res, http.StatusOK)
	if res.body["template_id"] != nil || res.body["template_name"] != "Calidad de limpieza" {
		t.Fatalf("sin formato: %v %v", res.body["template_id"], res.body["template_name"])
	}
	expect(t, o.do(http.MethodDelete, "/api/v1/evaluations/"+internal, h.housekeeper, nil), http.StatusNoContent)
	expect(t, o.do(http.MethodGet, "/api/v1/evaluations/"+internal, o.admin, nil), http.StatusNotFound)
	res = o.do(http.MethodGet, "/api/v1/audit?entity=evaluation&entity_id="+shared, o.admin, nil)
	expect(t, res, http.StatusOK)
	if len(items(res)) != 3 {
		t.Fatalf("bitacora: %d entradas", len(items(res)))
	}
}

// Otra empresa no ve ni las evaluaciones ni los formatos.
func TestEvaluationsStayInTheirTenant(t *testing.T) {
	e := setup(t)
	o := e.ops()
	h := o.hr()
	maria := h.staff("maria@garrent.gt", map[string]any{})
	tpl := adopt(o, "attitude")
	res := o.do(http.MethodPost, "/api/v1/evaluations", o.admin, map[string]any{
		"template_id": tpl["id"], "employee_id": maria, "evaluated_on": "2026-12-01", "answers": answersFor(tpl, nil),
	})
	expect(t, res, http.StatusCreated)
	if res.body["result_label"] != nil || num(res.body["max_score"]) != 65 {
		t.Fatalf("actitud no tiene niveles: %v %v", res.body["result_label"], res.body["max_score"])
	}
	id := res.body["id"].(string)

	other := e.tenant("costa", "Costa Limpia")
	e.member("eva@costa.gt", map[uuid.UUID]authz.RoleKey{other: authz.RoleAdmin})
	eva, _ := e.session("eva@costa.gt")
	expect(t, o.do(http.MethodGet, "/api/v1/evaluations/"+id, eva, nil), http.StatusNotFound)
	for _, path := range []string{"/api/v1/evaluations", "/api/v1/evaluation-templates"} {
		res = o.do(http.MethodGet, path, eva, nil)
		expect(t, res, http.StatusOK)
		if len(items(res)) != 0 {
			t.Fatalf("%s de otra empresa: %v", path, items(res))
		}
	}
	expect(t, o.do(http.MethodPut, "/api/v1/evaluation-templates/"+uuid.NewString(), eva,
		map[string]any{"name": "Nada", "definition": tpl["definition"]}), http.StatusNotFound)
}
