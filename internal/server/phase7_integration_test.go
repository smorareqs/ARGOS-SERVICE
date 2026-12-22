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
	"github.com/smorareqs/argos-service/internal/modules/authz"
	"github.com/smorareqs/argos-service/internal/modules/hrrequests"
)

// Pruebas de la fase 7 de Persona A (fase07.md §6): turnos y rotaciones (2x2 y
// 24x48 cruzando la medianoche), solicitudes con aprobacion por area,
// saldo de vacaciones, cambio de turno completo y su efecto en el cuadro, y
// el cronograma de mantenimiento.

// hrEnv suma a Garrent una ama de llaves, otra limpiadora y un jefe de
// mantenimiento.
type hrEnv struct {
	*opsEnv
	housekeeper, rosa, lead string
}

func (o *opsEnv) hr() *hrEnv {
	o.t.Helper()
	h := &hrEnv{opsEnv: o}
	for email, role := range map[string]authz.RoleKey{
		"hilda@garrent.gt": authz.RoleHousekeeper, "rosa@garrent.gt": authz.RoleCleaner, "pedro@garrent.gt": authz.RoleMaintenanceLead,
	} {
		o.ids[email] = o.member(email, map[uuid.UUID]authz.RoleKey{o.tenant: role})
	}
	h.housekeeper, _ = o.session("hilda@garrent.gt")
	h.rosa, _ = o.session("rosa@garrent.gt")
	h.lead, _ = o.session("pedro@garrent.gt")
	return h
}

// staff crea la ficha laboral con salario fijo.
func (h *hrEnv) staff(email string, body map[string]any) string {
	h.t.Helper()
	body["pay_type"], body["pay_rate"] = "fixed_monthly", 4000
	return h.employee(email, body)
}

// day es la proxima fecha con ese dia de la semana a partir de dentro de n dias.
func day(wd time.Weekday, n int) time.Time {
	d := time.Now().AddDate(0, 0, n)
	for d.Weekday() != wd {
		d = d.AddDate(0, 0, 1)
	}
	return d
}

func ymd(t time.Time) string { return t.Format(time.DateOnly) }

// weekdays es un horario de lunes a viernes.
func weekdays(from, to string) []map[string]any {
	out := []map[string]any{}
	for wd := 1; wd <= 5; wd++ {
		out = append(out, map[string]any{"weekday": wd, "starts_at": from, "ends_at": to})
	}
	return out
}

func rosterDays(t *testing.T, res response, employeeID string) []map[string]any {
	t.Helper()
	for _, raw := range res.body["people"].([]any) {
		p := raw.(map[string]any)
		if p["employee_id"] == employeeID {
			out := []map[string]any{}
			for _, d := range p["days"].([]any) {
				out = append(out, d.(map[string]any))
			}
			return out
		}
	}
	t.Fatalf("%s no esta en el cuadro", employeeID)
	return nil
}

func shiftCode(d map[string]any) string {
	sh, _ := d["shift"].(map[string]any)
	if sh == nil {
		return "-"
	}
	if c, _ := sh["code"].(string); c != "" {
		return c
	}
	return sh["starts_at"].(string)
}

func TestShiftTemplatesAndRotations(t *testing.T) {
	e := setup(t)
	o := e.ops()
	h := o.hr()
	maria := h.staff("maria@garrent.gt", map[string]any{})
	sofia := h.staff("sofia@garrent.gt", map[string]any{})
	h.staff("hilda@garrent.gt", map[string]any{"position": "Ama de llaves"})

	shift := func(body map[string]any) string {
		res := o.do(http.MethodPost, "/api/v1/shift-templates", o.admin, body)
		expect(t, res, http.StatusCreated)
		return res.body["id"].(string)
	}
	m := shift(map[string]any{"name": "Mañana", "code": "m", "starts_at": "07:00", "ends_at": "15:00", "color": "sun"})
	full := shift(map[string]any{"name": "Guardia 24 h", "code": "24", "starts_at": "07:00", "ends_at": "07:00", "color": "night"})
	res := o.do(http.MethodPost, "/api/v1/shift-templates", o.admin, map[string]any{"name": "Otra", "code": "M", "starts_at": "08:00", "ends_at": "16:00"})
	expect(t, res, http.StatusUnprocessableEntity)
	if field(res) != "body.code" {
		t.Fatalf("sigla repetida: %v", res.body)
	}
	// La ama de llaves ve los turnos pero no los crea.
	expect(t, o.do(http.MethodGet, "/api/v1/shift-templates", h.housekeeper, nil), http.StatusOK)
	expect(t, o.do(http.MethodPost, "/api/v1/shift-templates", h.housekeeper, map[string]any{"name": "X", "code": "X", "starts_at": "08:00", "ends_at": "09:00"}),
		http.StatusForbidden)

	start := day(time.Monday, 7)
	// 2x2: dos mañanas y dos descansos.
	res = o.do(http.MethodPut, "/api/v1/employees/"+maria+"/rotation", o.admin, map[string]any{"starts_on": ymd(start), "slots": []any{m, m, nil, nil}})
	expect(t, res, http.StatusOK)
	rot := res.body["rotation"].(map[string]any)
	if rot["cycle_days"] != float64(4) || len(rot["slots"].([]any)) != 4 {
		t.Fatalf("rotacion: %v", rot)
	}
	// 24x48: guardia de 24 h y dos dias de descanso, cruzando la medianoche.
	expect(t, o.do(http.MethodPut, "/api/v1/employees/"+sofia+"/rotation", o.admin, map[string]any{"starts_on": ymd(start), "slots": []any{full, nil, nil}}),
		http.StatusOK)
	// Un ciclo sin turnos no vale.
	res = o.do(http.MethodPut, "/api/v1/employees/"+sofia+"/rotation", o.admin, map[string]any{"starts_on": ymd(start), "slots": []any{nil, nil}})
	expect(t, res, http.StatusUnprocessableEntity)

	res = o.do(http.MethodGet, "/api/v1/roster?from="+ymd(start)+"&to="+ymd(start.AddDate(0, 0, 5)), o.admin, nil)
	expect(t, res, http.StatusOK)
	got := []string{}
	for _, d := range rosterDays(t, res, maria) {
		got = append(got, shiftCode(d))
		if d["source"] != "rotation" {
			t.Fatalf("fuente: %v", d)
		}
	}
	if !slices.Equal(got, []string{"M", "M", "-", "-", "M", "M"}) {
		t.Fatalf("2x2 = %v", got)
	}
	got = []string{}
	sd := rosterDays(t, res, sofia)
	for _, d := range sd {
		got = append(got, shiftCode(d))
	}
	if !slices.Equal(got, []string{"24", "-", "-", "24", "-", "-"}) {
		t.Fatalf("24x48 = %v", got)
	}
	if sd[0]["shift"].(map[string]any)["crosses_midnight"] != true {
		t.Fatalf("la guardia cruza la medianoche: %v", sd[0])
	}
	// La ama de llaves (equipo de limpieza) solo ve su area en el cuadro.
	res = o.do(http.MethodGet, "/api/v1/roster?from="+ymd(start)+"&to="+ymd(start), h.housekeeper, nil)
	expect(t, res, http.StatusOK)
	if len(res.body["people"].([]any)) != 2 {
		t.Fatalf("la ama de llaves ve a Maria y a si misma: %v", res.body["people"])
	}
	for _, raw := range res.body["people"].([]any) {
		if a := raw.(map[string]any)["area"]; a != "housekeeping" {
			t.Fatalf("la ama de llaves ve otra area: %v", a)
		}
	}
	// Mis turnos: cuatro semanas por defecto.
	res = o.do(http.MethodGet, "/api/v1/roster/me", o.cleaner, nil)
	expect(t, res, http.StatusOK)
	if n := len(res.body["people"].([]any)[0].(map[string]any)["days"].([]any)); n != 28 {
		t.Fatalf("mis turnos = %d dias", n)
	}
	// Un turno en uso cuenta a sus personas; quitar la rotacion vuelve al horario semanal.
	res = o.do(http.MethodGet, "/api/v1/shift-templates", o.admin, nil)
	for _, it := range items(res) {
		if it["id"] == m && it["people_count"] != float64(1) {
			t.Fatalf("personas con el turno: %v", it)
		}
	}
	res = o.do(http.MethodDelete, "/api/v1/employees/"+maria+"/rotation", o.admin, nil)
	expect(t, res, http.StatusOK)
	if res.body["rotation"] != nil {
		t.Fatalf("rotacion quitada: %v", res.body["rotation"])
	}
}

func TestHRRequestsApprovalByArea(t *testing.T) {
	e := setup(t)
	o := e.ops()
	h := o.hr()
	var mu sync.Mutex
	got := map[string][]uuid.UUID{}
	for _, typ := range []string{hrrequests.EventCreated, hrrequests.EventDecided, hrrequests.EventCancelled} {
		o.svc.Events.Subscribe(typ, func(_ context.Context, _ database.Querier, ev events.Event) error {
			mu.Lock()
			defer mu.Unlock()
			got[ev.Type] = ev.Data.(hrrequests.EmployeeRequestEvent).RecipientUserIDs
			return nil
		})
	}
	// Tres años cumplidos (45 dias ganados) sea cual sea la fecha de la prueba.
	maria := h.staff("maria@garrent.gt", map[string]any{"hire_date": ymd(time.Now().AddDate(-3, -1, 0)), "schedule": weekdays("07:00", "15:00")})
	h.staff("rosa@garrent.gt", map[string]any{"hire_date": ymd(time.Now().AddDate(0, -3, 0)), "schedule": weekdays("07:00", "15:00")})
	h.staff("hilda@garrent.gt", map[string]any{"position": "Ama de llaves"})
	h.staff("luis@garrent.gt", map[string]any{})
	h.staff("jorge@garrent.gt", map[string]any{"position": "Supervisor"})
	h.staff("pedro@garrent.gt", map[string]any{"position": "Jefe de mantenimiento"})

	mon := day(time.Monday, 14)
	res := o.do(http.MethodPost, "/api/v1/hr/requests", o.cleaner, map[string]any{
		"type": "vacation", "starts_on": ymd(mon), "ends_on": ymd(mon.AddDate(0, 0, 6)), "note": "Viaje familiar",
	})
	expect(t, res, http.StatusCreated)
	vac := res.body["id"].(string)
	if res.body["status"] != "pending" || res.body["days"] != float64(5) || res.body["employee"].(map[string]any)["area"] != "housekeeping" {
		t.Fatalf("vacaciones: %v", res.body)
	}
	if c := res.body["can"].(map[string]any); c["approve"] != false || c["cancel"] != true {
		t.Fatalf("lo que puede la propia: %v", c)
	}
	// Avisa a quien aprueba: ama de llaves (su area), supervisor y admin; nunca a ella.
	for _, who := range []string{"hilda@garrent.gt", "jorge@garrent.gt", "ana@garrent.gt"} {
		if !slices.Contains(got[hrrequests.EventCreated], o.ids[who]) {
			t.Fatalf("hr_request.created sin %s: %v", who, got[hrrequests.EventCreated])
		}
	}
	for _, who := range []string{"maria@garrent.gt", "pedro@garrent.gt", "luis@garrent.gt"} {
		if slices.Contains(got[hrrequests.EventCreated], o.ids[who]) {
			t.Fatalf("hr_request.created no va a %s", who)
		}
	}
	res = o.do(http.MethodGet, "/api/v1/hr/vacation-balance", o.cleaner, nil)
	expect(t, res, http.StatusOK)
	if res.body["years"] != float64(3) || res.body["earned"] != float64(45) || res.body["pending"] != float64(5) || res.body["available"] != float64(40) {
		t.Fatalf("saldo: %v", res.body)
	}
	// Se cruza con la pendiente; con menos de un año no hay dias.
	res = o.do(http.MethodPost, "/api/v1/hr/requests", o.cleaner, map[string]any{"type": "vacation", "starts_on": ymd(mon.AddDate(0, 0, 2))})
	expect(t, res, http.StatusUnprocessableEntity)
	if field(res) != "body.starts_on" {
		t.Fatalf("cruce: %v", res.body)
	}
	res = o.do(http.MethodPost, "/api/v1/hr/requests", h.rosa, map[string]any{"type": "vacation", "starts_on": ymd(mon)})
	expect(t, res, http.StatusUnprocessableEntity)
	if field(res) != "body.ends_on" {
		t.Fatalf("saldo insuficiente: %v", res.body)
	}
	// Otra area no la ve; el jefe de mantenimiento tampoco la aprueba.
	expect(t, o.do(http.MethodGet, "/api/v1/hr/requests/"+vac, o.maint, nil), http.StatusNotFound)
	expect(t, o.do(http.MethodPost, "/api/v1/hr/requests/"+vac+"/approve", h.lead, map[string]any{}), http.StatusNotFound)
	if res = o.do(http.MethodGet, "/api/v1/hr/requests", h.lead, nil); len(items(res)) != 0 {
		t.Fatalf("el jefe de mantenimiento ve solicitudes de limpieza: %v", ids(res))
	}
	// La ama de llaves la ve en su bandeja y la aprueba corrigiendo los dias.
	res = o.do(http.MethodGet, "/api/v1/hr/requests?status=pending", h.housekeeper, nil)
	if !slices.Contains(ids(res), vac) || items(res)[0]["can"].(map[string]any)["approve"] != true {
		t.Fatalf("bandeja de la ama de llaves: %v", res.body)
	}
	res = o.do(http.MethodPost, "/api/v1/hr/requests/"+vac+"/approve", h.housekeeper, map[string]any{"days": 4.5, "note": "Que te vaya bien"})
	expect(t, res, http.StatusOK)
	if res.body["status"] != "approved" || res.body["days"] != 4.5 || res.body["decided_by_name"] != "Persona hilda@garrent.gt" {
		t.Fatalf("aprobada: %v", res.body)
	}
	if !slices.Equal(got[hrrequests.EventDecided], []uuid.UUID{o.ids["maria@garrent.gt"]}) {
		t.Fatalf("hr_request.decided: %v", got[hrrequests.EventDecided])
	}
	expect(t, o.do(http.MethodPost, "/api/v1/hr/requests/"+vac+"/reject", h.housekeeper, map[string]any{"note": "Ya no"}), http.StatusConflict)
	res = o.do(http.MethodGet, "/api/v1/hr/vacation-balance?employee_id="+maria, h.housekeeper, nil)
	if res.body["taken"] != 4.5 || res.body["available"] != 40.5 {
		t.Fatalf("saldo tras aprobar: %v", res.body)
	}
	expect(t, o.do(http.MethodGet, "/api/v1/hr/vacation-balance?employee_id="+maria, h.lead, nil), http.StatusNotFound)
	// El cuadro marca la ausencia.
	res = o.do(http.MethodGet, "/api/v1/roster?from="+ymd(mon)+"&to="+ymd(mon), h.housekeeper, nil)
	if d := rosterDays(t, res, maria)[0]; d["absence"] == nil || d["absence"].(map[string]any)["type"] != "vacation" {
		t.Fatalf("ausencia en el cuadro: %v", d)
	}

	// Nadie aprueba la propia: la de la ama de llaves la decide el supervisor.
	res = o.do(http.MethodPost, "/api/v1/hr/requests", h.housekeeper, map[string]any{
		"type": "leave", "leave_reason": "medical", "starts_on": ymd(mon.AddDate(0, 0, 14)), "start_time": "09:00", "end_time": "11:00",
	})
	expect(t, res, http.StatusCreated)
	leave := res.body["id"].(string)
	if res.body["days"] != 0.5 || res.body["with_pay"] != true {
		t.Fatalf("permiso por horas: %v", res.body)
	}
	expect(t, o.do(http.MethodPost, "/api/v1/hr/requests/"+leave+"/approve", h.housekeeper, map[string]any{}), http.StatusForbidden)
	expect(t, o.do(http.MethodPost, "/api/v1/hr/requests/"+leave+"/reject", o.super, map[string]any{"note": "  "}), http.StatusUnprocessableEntity)
	res = o.do(http.MethodPost, "/api/v1/hr/requests/"+leave+"/reject", o.super, map[string]any{"note": "Cambia la cita al viernes"})
	expect(t, res, http.StatusOK)
	if res.body["status"] != "rejected" || res.body["decision_note"] != "Cambia la cita al viernes" {
		t.Fatalf("rechazada: %v", res.body)
	}

	// La propia cancela antes de que empiece; avisa a quien la aprobo.
	res = o.do(http.MethodPost, "/api/v1/hr/requests/"+vac+"/cancel", o.cleaner, nil)
	expect(t, res, http.StatusOK)
	if res.body["status"] != "cancelled" || !slices.Equal(got[hrrequests.EventCancelled], []uuid.UUID{o.ids["hilda@garrent.gt"]}) {
		t.Fatalf("cancelada: %v %v", res.body["status"], got[hrrequests.EventCancelled])
	}
	expect(t, o.do(http.MethodPost, "/api/v1/hr/requests/"+vac+"/cancel", o.cleaner, nil), http.StatusConflict)
	// Por otra persona solo RR. HH.
	expect(t, o.do(http.MethodPost, "/api/v1/hr/requests", h.housekeeper, map[string]any{
		"employee_id": maria, "type": "leave", "leave_reason": "igss", "starts_on": ymd(mon),
	}), http.StatusForbidden)
	expect(t, o.do(http.MethodPost, "/api/v1/hr/requests", o.admin, map[string]any{
		"employee_id": maria, "type": "leave", "leave_reason": "igss", "starts_on": ymd(mon),
	}), http.StatusCreated)
}

func TestShiftSwapFlow(t *testing.T) {
	e := setup(t)
	o := e.ops()
	h := o.hr()
	maria := h.staff("maria@garrent.gt", map[string]any{"schedule": weekdays("07:00", "15:00")})
	rosa := h.staff("rosa@garrent.gt", map[string]any{"schedule": weekdays("15:00", "23:00")})
	h.staff("hilda@garrent.gt", map[string]any{"position": "Ama de llaves"})
	luis := h.staff("luis@garrent.gt", map[string]any{"schedule": weekdays("08:00", "16:00")})

	mon := day(time.Monday, 7)
	// Con alguien de otra area, no; dias distintos con los dos trabajando, tampoco.
	res := o.do(http.MethodPost, "/api/v1/hr/requests", o.cleaner, map[string]any{
		"type": "shift_swap", "starts_on": ymd(mon), "peer_employee_id": luis, "peer_date": ymd(mon),
	})
	expect(t, res, http.StatusUnprocessableEntity)
	if field(res) != "body.peer_employee_id" {
		t.Fatalf("otra area: %v", res.body)
	}
	res = o.do(http.MethodPost, "/api/v1/hr/requests", o.cleaner, map[string]any{
		"type": "shift_swap", "starts_on": ymd(mon), "peer_employee_id": rosa, "peer_date": ymd(mon.AddDate(0, 0, 1)),
	})
	expect(t, res, http.StatusUnprocessableEntity)
	if field(res) != "body.peer_date" {
		t.Fatalf("dos turnos el mismo dia: %v", res.body)
	}
	res = o.do(http.MethodPost, "/api/v1/hr/requests", o.cleaner, map[string]any{
		"type": "shift_swap", "starts_on": ymd(mon.AddDate(0, 0, 5)), "peer_employee_id": rosa, "peer_date": ymd(mon.AddDate(0, 0, 5)),
	})
	expect(t, res, http.StatusUnprocessableEntity) // sabado: no tiene turno

	// Lunes: Maria (mañana) y Rosa (tarde) se cruzan el turno.
	res = o.do(http.MethodGet, "/api/v1/hr/coworkers?date="+ymd(mon), o.cleaner, nil)
	expect(t, res, http.StatusOK)
	if len(items(res)) != 2 { // Rosa y la ama de llaves (sin horario)
		t.Fatalf("compañeros: %v", res.body)
	}
	res = o.do(http.MethodPost, "/api/v1/hr/requests", o.cleaner, map[string]any{
		"type": "shift_swap", "starts_on": ymd(mon), "peer_employee_id": rosa, "peer_date": ymd(mon), "note": "Tengo cita en la mañana",
	})
	expect(t, res, http.StatusCreated)
	swap := res.body["id"].(string)
	if res.body["status"] != "awaiting_peer" {
		t.Fatalf("espera al compañero: %v", res.body)
	}
	expect(t, o.do(http.MethodPost, "/api/v1/hr/requests/"+swap+"/approve", h.housekeeper, map[string]any{}), http.StatusConflict)
	expect(t, o.do(http.MethodPost, "/api/v1/hr/requests/"+swap+"/peer", o.maint, map[string]any{"accept": true}), http.StatusNotFound)
	res = o.do(http.MethodGet, "/api/v1/hr/requests/"+swap, h.rosa, nil)
	if res.body["can"].(map[string]any)["respond"] != true {
		t.Fatalf("Rosa responde: %v", res.body["can"])
	}
	res = o.do(http.MethodPost, "/api/v1/hr/requests/"+swap+"/peer", h.rosa, map[string]any{"accept": true})
	expect(t, res, http.StatusOK)
	if res.body["status"] != "pending" {
		t.Fatalf("aceptado por el compañero: %v", res.body)
	}
	expect(t, o.do(http.MethodPost, "/api/v1/hr/requests/"+swap+"/approve", h.housekeeper, map[string]any{}), http.StatusOK)
	res = o.do(http.MethodGet, "/api/v1/roster?from="+ymd(mon)+"&to="+ymd(mon.AddDate(0, 0, 1)), h.housekeeper, nil)
	md, rd := rosterDays(t, res, maria), rosterDays(t, res, rosa)
	if shiftCode(md[0]) != "15:00" || md[0]["source"] != "swap" || shiftCode(rd[0]) != "07:00" || shiftCode(md[1]) != "07:00" {
		t.Fatalf("cuadro tras el cambio: maria %v · rosa %v", md, rd)
	}

	// Si el compañero no acepta, queda rechazada con su motivo.
	res = o.do(http.MethodPost, "/api/v1/hr/requests", o.cleaner, map[string]any{
		"type": "shift_swap", "starts_on": ymd(mon.AddDate(0, 0, 2)), "peer_employee_id": rosa, "peer_date": ymd(mon.AddDate(0, 0, 2)),
	})
	expect(t, res, http.StatusCreated)
	res = o.do(http.MethodPost, "/api/v1/hr/requests/"+res.body["id"].(string)+"/peer", h.rosa, map[string]any{"accept": false})
	expect(t, res, http.StatusOK)
	if res.body["status"] != "rejected" || res.body["decision_note"] != "Tu compañero no aceptó el cambio." {
		t.Fatalf("rechazo del compañero: %v", res.body)
	}
}

// fase07.md §4.2: el jefe de mantenimiento programa una incidencia un dia y la
// ve en el cronograma; sin fecha vuelve a "sin programar".
func TestMaintenanceSchedule(t *testing.T) {
	e := setup(t)
	o := e.ops()
	h := o.hr()
	prop := o.property("GAR-01", nil)
	o.assign(prop, "luis@garrent.gt")
	ticket := o.ticket(o.admin, prop, "Fuga en el baño", nil)
	when := ymd(day(time.Wednesday, 3))
	from, to := ymd(time.Now()), ymd(time.Now().AddDate(0, 0, 30))

	res := o.do(http.MethodGet, "/api/v1/maintenance/schedule?from="+from+"&to="+to, h.lead, nil)
	expect(t, res, http.StatusOK)
	if len(res.body["unscheduled"].([]any)) != 1 {
		t.Fatalf("sin programar: %v", res.body)
	}
	expect(t, o.do(http.MethodPost, "/api/v1/tickets/"+ticket+"/schedule", h.housekeeper, map[string]any{"date": when}), http.StatusForbidden)
	res = o.do(http.MethodPost, "/api/v1/tickets/"+ticket+"/schedule", h.lead, map[string]any{
		"date": when, "assignee_id": o.ids["luis@garrent.gt"].String(),
	})
	expect(t, res, http.StatusOK)
	if res.body["scheduled_for"] != when || res.body["status"] != "assigned" {
		t.Fatalf("programada: %v", res.body)
	}
	res = o.do(http.MethodGet, "/api/v1/maintenance/schedule?from="+from+"&to="+to, h.lead, nil)
	list := res.body["items"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["date"] != when || len(res.body["unscheduled"].([]any)) != 0 {
		t.Fatalf("cronograma: %v", res.body)
	}
	expect(t, o.do(http.MethodGet, "/api/v1/maintenance/schedule?from="+from+"&to="+ymd(time.Now().AddDate(0, 0, 90)), h.lead, nil),
		http.StatusUnprocessableEntity)
	res = o.do(http.MethodPost, "/api/v1/tickets/"+ticket+"/schedule", h.lead, map[string]any{"date": nil})
	expect(t, res, http.StatusOK)
	if res.body["scheduled_for"] != nil {
		t.Fatalf("desprogramada: %v", res.body)
	}
}
