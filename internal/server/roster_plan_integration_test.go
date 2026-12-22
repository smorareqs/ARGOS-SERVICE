//go:build integration

package server_test

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/core/events"
	"github.com/smorareqs/argos-service/internal/modules/hrrequests"
)

// fase07.md §4.7: el cuadro armado dia por dia con la nomenclatura del
// cliente. La ama de llaves arma la semana de su area (no la de
// mantenimiento), cada celda manda sobre el horario semanal, el asueto no
// cuenta como dia con turno, clear vuelve al horario y copiar una semana deja
// fuera permisos, asuetos y notas.
func TestRosterPlan(t *testing.T) {
	e := setup(t)
	o := e.ops()
	h := o.hr()
	var mu sync.Mutex
	var notified []uuid.UUID
	o.svc.Events.Subscribe(hrrequests.EventRosterPlanned, func(_ context.Context, _ database.Querier, ev events.Event) error {
		mu.Lock()
		defer mu.Unlock()
		notified = ev.Data.(hrrequests.RosterPlannedEvent).RecipientUserIDs
		return nil
	})
	maria := h.staff("maria@garrent.gt", map[string]any{"schedule": weekdays("07:00", "15:00")})
	h.staff("hilda@garrent.gt", map[string]any{"position": "Ama de llaves"})
	luis := h.staff("luis@garrent.gt", map[string]any{"schedule": weekdays("08:00", "16:00")})
	h.staff("jorge@garrent.gt", map[string]any{"position": "Supervisor"})

	shift := func(body map[string]any) string {
		res := o.do(http.MethodPost, "/api/v1/shift-templates", o.admin, body)
		expect(t, res, http.StatusCreated)
		return res.body["id"].(string)
	}
	dc := shift(map[string]any{"name": "Día completo", "code": "DC", "starts_at": "07:30", "ends_at": "16:30", "color": "sage"})
	mj := shift(map[string]any{"name": "Media jornada", "code": "MJ", "starts_at": "07:30", "ends_at": "11:30", "color": "sun"})
	shift(map[string]any{"name": "Entre Arenas", "code": "EA", "starts_at": "07:30", "ends_at": "16:30", "color": "aqua"})

	mon := day(time.Monday, 7)
	d := func(n int) string { return ymd(mon.AddDate(0, 0, n)) }
	week := []map[string]any{
		{"employee_id": maria, "date": d(0), "kind": "shift", "shift_template_id": dc},
		{"employee_id": maria, "date": d(1), "kind": "shift", "shift_template_id": mj, "starts_at": "11:30", "ends_at": "16:30", "note": "  Repone   3 horas "},
		{"employee_id": maria, "date": d(2), "kind": "rest"},
		{"employee_id": maria, "date": d(3), "kind": "leave"},
		{"employee_id": maria, "date": d(4), "kind": "holiday"},
		{"employee_id": maria, "date": d(5), "kind": "shift", "starts_at": "08:00", "ends_at": "12:00"},
	}

	// Limpieza no arma; la ama de llaves no arma mantenimiento (404, como si no existiera).
	expect(t, o.do(http.MethodPost, "/api/v1/roster/plan", o.cleaner, map[string]any{"days": week}), http.StatusForbidden)
	res := o.do(http.MethodPost, "/api/v1/roster/plan", h.housekeeper, map[string]any{"days": []any{
		map[string]any{"employee_id": luis, "date": d(0), "kind": "rest"},
	}})
	expect(t, res, http.StatusNotFound)
	// Descanso con turno, y turno sin leyenda ni horario: 422 con la celda.
	res = o.do(http.MethodPost, "/api/v1/roster/plan", h.housekeeper, map[string]any{"days": []any{
		map[string]any{"employee_id": maria, "date": d(0), "kind": "shift", "shift_template_id": dc},
		map[string]any{"employee_id": maria, "date": d(1), "kind": "rest", "shift_template_id": dc},
	}})
	expect(t, res, http.StatusUnprocessableEntity)
	if field(res) != "body.days[1].kind" {
		t.Fatalf("descanso con turno: %v", res.body)
	}
	res = o.do(http.MethodPost, "/api/v1/roster/plan", h.housekeeper, map[string]any{"days": []any{
		map[string]any{"employee_id": maria, "date": d(0), "kind": "shift"},
	}})
	expect(t, res, http.StatusUnprocessableEntity)
	if field(res) != "body.days[0].shift_template_id" {
		t.Fatalf("turno vacio: %v", res.body)
	}

	res = o.do(http.MethodPost, "/api/v1/roster/plan", h.housekeeper, map[string]any{"days": week})
	expect(t, res, http.StatusOK)
	if len(res.body["people"].([]any)) != 1 || res.body["from"] != d(0) || res.body["to"] != d(5) {
		t.Fatalf("respuesta del armado: %v", res.body)
	}
	if !slices.Contains(notified, o.ids["maria@garrent.gt"]) || slices.Contains(notified, o.ids["hilda@garrent.gt"]) {
		t.Fatalf("roster.planned: %v", notified)
	}
	res = o.do(http.MethodGet, "/api/v1/roster?from="+d(0)+"&to="+d(6), h.housekeeper, nil)
	expect(t, res, http.StatusOK)
	md := rosterDays(t, res, maria)
	kinds := []string{}
	for _, x := range md {
		kinds = append(kinds, x["kind"].(string)+":"+shiftCode(x))
	}
	if !slices.Equal(kinds, []string{"shift:DC", "shift:MJ", "rest:-", "leave:-", "holiday:-", "shift:08:00", "rest:-"}) {
		t.Fatalf("semana armada = %v", kinds)
	}
	if md[0]["source"] != "plan" || md[6]["source"] != "weekly" {
		t.Fatalf("fuentes: %v / %v", md[0], md[6])
	}
	tue := md[1]["shift"].(map[string]any)
	if tue["starts_at"] != "11:30" || tue["ends_at"] != "16:30" || tue["label"] != "Media jornada" || md[1]["note"] != "Repone 3 horas" {
		t.Fatalf("media jornada de la tarde: %v", md[1])
	}
	for _, raw := range res.body["people"].([]any) {
		if p := raw.(map[string]any); p["can_plan"] != true {
			t.Fatalf("la ama de llaves arma su area: %v", p["full_name"])
		}
	}
	// El supervisor ve el cuadro (hr.requests.team) y tambien arma (hr.schedules.team, administracion = todas).
	res = o.do(http.MethodPost, "/api/v1/roster/plan", o.super, map[string]any{"days": []any{
		map[string]any{"employee_id": luis, "date": d(6), "kind": "shift", "shift_template_id": dc},
	}})
	expect(t, res, http.StatusOK)

	// Un permiso de lunes a viernes cuenta solo los dias con turno: el asueto,
	// el descanso y el permiso armado no.
	res = o.do(http.MethodPost, "/api/v1/hr/requests", o.cleaner, map[string]any{
		"type": "leave", "leave_reason": "personal", "starts_on": d(0), "ends_on": d(4),
	})
	expect(t, res, http.StatusCreated)
	if res.body["days"] != float64(2) {
		t.Fatalf("dias con turno de la semana armada = %v", res.body["days"])
	}
	expect(t, o.do(http.MethodPost, "/api/v1/hr/requests/"+res.body["id"].(string)+"/cancel", o.cleaner, map[string]any{}), http.StatusOK)

	// clear devuelve el lunes a su horario semanal.
	res = o.do(http.MethodPost, "/api/v1/roster/plan", h.housekeeper, map[string]any{"days": []any{
		map[string]any{"employee_id": maria, "date": d(0), "kind": "clear"},
	}})
	expect(t, res, http.StatusOK)
	if x := rosterDays(t, res, maria)[0]; x["source"] != "weekly" || shiftCode(x) != "07:00" || x["kind"] != "shift" {
		t.Fatalf("clear: %v", x)
	}

	// Copiar la semana: van turnos y descansos con su horario; permisos,
	// asuetos y notas no (esos dias vuelven al horario semanal).
	res = o.do(http.MethodPost, "/api/v1/roster/plan/copy", h.housekeeper, map[string]any{"from": d(0), "to": d(7)})
	expect(t, res, http.StatusOK)
	next := rosterDays(t, res, maria)
	got := []string{}
	for _, x := range next {
		got = append(got, x["source"].(string)+":"+shiftCode(x))
	}
	if !slices.Equal(got, []string{"weekly:07:00", "plan:MJ", "plan:-", "weekly:07:00", "weekly:07:00", "plan:08:00", "weekly:-"}) {
		t.Fatalf("semana copiada = %v", got)
	}
	if next[1]["note"] != nil || next[1]["shift"].(map[string]any)["starts_at"] != "11:30" {
		t.Fatalf("la copia lleva el horario pero no la nota: %v", next[1])
	}
	res = o.do(http.MethodPost, "/api/v1/roster/plan/copy", h.housekeeper, map[string]any{"from": d(28), "to": d(35)})
	expect(t, res, http.StatusUnprocessableEntity)
	if field(res) != "body.from" {
		t.Fatalf("semana vacia: %v", res.body)
	}

	// Mis turnos (app) trae lo armado.
	res = o.do(http.MethodGet, "/api/v1/roster/me?from="+d(1)+"&to="+d(1), o.cleaner, nil)
	expect(t, res, http.StatusOK)
	me := res.body["people"].([]any)[0].(map[string]any)
	if me["can_plan"] != false || me["days"].([]any)[0].(map[string]any)["source"] != "plan" {
		t.Fatalf("mis turnos: %v", me)
	}
}
