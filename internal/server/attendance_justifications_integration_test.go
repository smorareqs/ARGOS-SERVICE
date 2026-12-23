//go:build integration

package server_test

import (
	"context"
	"net/http"
	"testing"
	"time"
)

// Llegadas tarde: se detectan con el turno del dia (tambien el rotativo), el
// colaborador las justifica y administracion o supervision decide.
func TestLateJustification(t *testing.T) {
	e := setup(t)
	o := e.ops()
	ctx := context.Background()
	gps := map[string]any{"lat": 14.6, "lng": -90.5}
	maria := o.employee("maria@garrent.gt", map[string]any{"pay_type": "per_day", "pay_rate": 200})
	o.employee("jorge@garrent.gt", map[string]any{"pay_type": "fixed_monthly", "pay_rate": 5000})

	day := time.Now().In(gt()).AddDate(0, 0, 1)
	clock := func(h, m int) {
		e.svc.Attendance.SetClock(func() time.Time { return time.Date(day.Year(), day.Month(), day.Day(), h, m, 0, 0, gt()) })
	}
	t.Cleanup(func() { e.svc.Attendance.SetClock(time.Now) })
	punch := func(token, way string) map[string]any {
		t.Helper()
		res := o.do(http.MethodPost, "/api/v1/attendance/clock-"+way, token, gps)
		if res.status != http.StatusOK && res.status != http.StatusCreated {
			t.Fatalf("clock-%s: %d %v", way, res.status, res.body)
		}
		return res.body
	}
	notices := func(typ, email string) (n int) {
		t.Helper()
		if err := testDB.Pool().QueryRow(ctx, `SELECT count(*) FROM tenant_garrent.notifications WHERE type = $1 AND recipient_user_id = $2`,
			typ, o.ids[email]).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// Turno rotativo de 7:00 a 15:00 todos los dias.
	res := o.do(http.MethodPost, "/api/v1/shift-templates", o.admin, map[string]any{"name": "Mañana", "code": "MA", "starts_at": "07:00", "ends_at": "15:00"})
	expect(t, res, http.StatusCreated)
	expect(t, o.do(http.MethodPut, "/api/v1/employees/"+maria+"/rotation", o.admin,
		map[string]any{"starts_on": day.Format(time.DateOnly), "slots": []any{res.body["id"]}}), http.StatusOK)

	// Dentro de la tolerancia no es tarde; al volver del almuerzo tampoco.
	clock(7, 10)
	rec := punch(o.cleaner, "in")
	if rec["late"] != false || rec["can_justify"] != false || rec["scheduled_start_at"] == nil {
		t.Fatalf("a tiempo: %v", rec)
	}
	early := rec["id"].(string)
	expect(t, o.do(http.MethodPut, "/api/v1/attendance/"+early+"/justification", o.cleaner,
		map[string]any{"reason": "traffic", "note": "Mucho tráfico"}), http.StatusUnprocessableEntity)
	clock(12, 0)
	punch(o.cleaner, "out")
	clock(13, 0)
	if rec = punch(o.cleaner, "in"); rec["late"] != false || rec["off_schedule"] != false {
		t.Fatalf("segundo marcaje del turno: %v", rec)
	}
	clock(15, 0)
	punch(o.cleaner, "out")

	// La tolerancia es de la empresa.
	expect(t, o.do(http.MethodPatch, e.tenantPath(o.tenant, "/settings"), o.admin, map[string]any{"late_grace_minutes": 121}), http.StatusUnprocessableEntity)
	res = o.do(http.MethodPatch, e.tenantPath(o.tenant, "/settings"), o.admin, map[string]any{"late_grace_minutes": 5})
	expect(t, res, http.StatusOK)
	if res.body["late_grace_minutes"] != float64(5) {
		t.Fatalf("tolerancia: %v", res.body)
	}

	day = day.AddDate(0, 0, 1)
	clock(7, 8)
	rec = punch(o.cleaner, "in")
	if rec["late"] != true || rec["minutes_late"] != float64(8) || rec["can_justify"] != true {
		t.Fatalf("tarde: %v", rec)
	}
	id := rec["id"].(string)
	path := "/api/v1/attendance/" + id + "/justification"
	expect(t, o.do(http.MethodPut, path, o.cleaner, map[string]any{"reason": "traffic", "note": " x "}), http.StatusUnprocessableEntity)
	expect(t, o.do(http.MethodPut, path, o.cleaner, map[string]any{"reason": "sueño", "note": "Me dormí"}), http.StatusUnprocessableEntity)
	// Nadie justifica el marcaje de otra persona.
	expect(t, o.do(http.MethodPut, path, o.super, map[string]any{"reason": "traffic", "note": "Mucho tráfico"}), http.StatusNotFound)
	res = o.do(http.MethodPut, path, o.cleaner, map[string]any{"reason": "traffic", "note": "Choque en la calzada"})
	expect(t, res, http.StatusOK)
	just := res.body["justification"].(map[string]any)
	if just["status"] != "pending" || res.body["can_justify"] != true {
		t.Fatalf("justificación: %v", res.body)
	}
	// Corregirla no vuelve a avisar.
	expect(t, o.do(http.MethodPut, path, o.cleaner, map[string]any{"reason": "traffic", "note": "Choque en la calzada Roosevelt"}), http.StatusOK)
	for email, want := range map[string]int{"ana@garrent.gt": 1, "jorge@garrent.gt": 1, "luis@garrent.gt": 0, "maria@garrent.gt": 0} {
		if n := notices("attendance_justified", email); n != want {
			t.Fatalf("avisos a %s: %d", email, n)
		}
	}

	expect(t, o.do(http.MethodGet, "/api/v1/attendance/justifications", o.cleaner, nil), http.StatusForbidden)
	res = o.do(http.MethodGet, "/api/v1/attendance/justifications?status=pending", o.super, nil)
	expect(t, res, http.StatusOK)
	if res.body["pending"] != float64(1) || len(items(res)) != 1 {
		t.Fatalf("por revisar: %v", res.body)
	}
	// El tablero del dia no enseña el motivo.
	res = o.do(http.MethodGet, "/api/v1/attendance/day?date="+day.Format(time.DateOnly), o.super, nil)
	expect(t, res, http.StatusOK)
	if r := res.list[0].(map[string]any); r["justification"] != nil || r["late"] != true {
		t.Fatalf("tablero: %v", r)
	}

	decide := "/api/v1/attendance/justifications/" + just["id"].(string) + "/decide"
	expect(t, o.do(http.MethodPost, decide, o.cleaner, map[string]any{"accept": true}), http.StatusForbidden)
	expect(t, o.do(http.MethodPost, decide, o.super, map[string]any{"accept": false}), http.StatusUnprocessableEntity)
	res = o.do(http.MethodPost, decide, o.super, map[string]any{"accept": false, "note": "Avisa antes de tu hora"})
	expect(t, res, http.StatusOK)
	expect(t, o.do(http.MethodPost, decide, o.admin, map[string]any{"accept": true}), http.StatusConflict)
	expect(t, o.do(http.MethodPut, path, o.cleaner, map[string]any{"reason": "traffic", "note": "Otra vez"}), http.StatusConflict)

	month := "/api/v1/attendance/me?month=" + day.Format("2006-01")
	res = o.do(http.MethodGet, month, o.cleaner, nil)
	expect(t, res, http.StatusOK)
	if res.body["late_count"] != float64(1) || res.body["excused_count"] != float64(0) || res.body["late_grace_minutes"] != float64(5) {
		t.Fatalf("mes con rechazo: %v", res.body)
	}
	expect(t, o.do(http.MethodPost, decide, o.admin, map[string]any{"accept": true, "change": true}), http.StatusOK)
	res = o.do(http.MethodGet, month, o.cleaner, nil)
	if res.body["late_count"] != float64(0) || res.body["excused_count"] != float64(1) {
		t.Fatalf("mes con aceptación: %v", res.body)
	}
	if n := notices("attendance_justification_decided", "maria@garrent.gt"); n != 2 {
		t.Fatalf("respuestas a María: %d", n)
	}

	// Cambiar el horario despues no toca los marcajes viejos; corregir la hora, si.
	expect(t, o.do(http.MethodDelete, "/api/v1/employees/"+maria+"/rotation", o.admin, nil), http.StatusOK)
	res = o.do(http.MethodGet, month, o.cleaner, nil)
	if res.body["excused_count"] != float64(1) {
		t.Fatalf("el horario nuevo cambió el historial: %v", res.body)
	}

	// Pasado el plazo ya no se puede.
	if _, err := testDB.Pool().Exec(ctx, `DELETE FROM tenant_garrent.attendance_justifications`); err != nil {
		t.Fatal(err)
	}
	day = day.AddDate(0, 0, 8)
	clock(9, 0)
	expect(t, o.do(http.MethodPut, path, o.cleaner, map[string]any{"reason": "traffic", "note": "Choque en la calzada"}), http.StatusUnprocessableEntity)
}
