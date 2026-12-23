//go:build integration

package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/core/jobs"
	"github.com/smorareqs/argos-service/internal/modules/attendance"
)

// Desayuno y almuerzo dentro del marcaje: se empiezan y se terminan, uno de
// cada uno al dia, con el tiempo que da la empresa.
func TestAttendanceBreaks(t *testing.T) {
	e := setup(t)
	o := e.ops()
	ctx := context.Background()
	gps := map[string]any{"lat": 14.6, "lng": -90.5}
	maria := o.employee("maria@garrent.gt", map[string]any{"pay_type": "fixed_monthly", "pay_rate": 4000})

	day := time.Now().In(gt()).AddDate(0, 0, -3)
	at := func(h, m int) time.Time { return time.Date(day.Year(), day.Month(), day.Day(), h, m, 0, 0, gt()) }
	clock := func(h, m int) { e.svc.Attendance.SetClock(func() time.Time { return at(h, m) }) }
	t.Cleanup(func() { e.svc.Attendance.SetClock(time.Now) })
	start := func(kind string) response {
		return o.do(http.MethodPost, "/api/v1/attendance/breaks/start", o.cleaner, map[string]any{"kind": kind})
	}
	end := func() response { return o.do(http.MethodPost, "/api/v1/attendance/breaks/end", o.cleaner, nil) }
	one := func(res response, i, n int) map[string]any {
		t.Helper()
		expect(t, res, http.StatusOK)
		list := res.body["breaks"].([]any)
		if len(list) != n {
			t.Fatalf("pausas: %v", list)
		}
		return list[i].(map[string]any)
	}

	clock(7, 0)
	expect(t, start("lunch"), http.StatusConflict)
	expect(t, end(), http.StatusConflict)
	res := o.do(http.MethodPost, "/api/v1/attendance/clock-in", o.cleaner, gps)
	expect(t, res, http.StatusCreated)
	id := res.body["id"].(string)
	expect(t, start("siesta"), http.StatusUnprocessableEntity)

	// Un toque por error no gasta el desayuno.
	clock(8, 50)
	one(start("breakfast"), 0, 1)
	res = end()
	expect(t, res, http.StatusOK)
	if len(res.body["breaks"].([]any)) != 0 {
		t.Fatalf("toque por error: %v", res.body["breaks"])
	}

	// Desayuno a tiempo.
	clock(9, 0)
	b := one(start("breakfast"), 0, 1)
	if b["ended_at"] != nil || b["minutes"] != nil || b["allowed_minutes"] != float64(30) {
		t.Fatalf("en curso: %v", b)
	}
	expect(t, start("lunch"), http.StatusConflict)

	// Al cumplirse el tiempo se avisa, solo si sigue en curso.
	payload, _ := json.Marshal(map[string]any{"break_id": b["id"]})
	fire := func() (n int) {
		t.Helper()
		if err := e.svc.Attendance.HandleJob(database.WithTenantSchema(ctx, "tenant_garrent"), jobs.Running{Type: attendance.JobBreakOver, Payload: payload, TenantID: &o.tenant}); err != nil {
			t.Fatal(err)
		}
		if err := testDB.Pool().QueryRow(ctx, `SELECT count(*) FROM tenant_garrent.notifications WHERE type = 'attendance_break_over' AND recipient_user_id = $1`,
			o.ids["maria@garrent.gt"]).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	var due time.Time
	if err := testDB.Pool().QueryRow(ctx, `SELECT scheduled_at FROM shared.jobs WHERE type = $1 AND payload->>'break_id' = $2`,
		attendance.JobBreakOver, b["id"]).Scan(&due); err != nil || !due.Equal(at(9, 30)) {
		t.Fatalf("aviso programado a las %v: %v", due, err)
	}
	if n := fire(); n != 1 {
		t.Fatalf("avisos en curso: %d", n)
	}
	clock(9, 30)
	if b = one(end(), 0, 1); b["minutes"] != float64(30) || b["over_minutes"] != float64(0) {
		t.Fatalf("a tiempo: %v", b)
	}
	if n := fire(); n != 1 {
		t.Fatalf("avisos al volver: %d", n)
	}
	expect(t, start("breakfast"), http.StatusConflict)

	// La empresa cambia el almuerzo; la pausa guarda el tiempo que valia.
	settings := e.tenantPath(o.tenant, "/settings")
	expect(t, o.do(http.MethodPatch, settings, o.admin, map[string]any{"lunch_minutes": 181}), http.StatusUnprocessableEntity)
	expect(t, o.do(http.MethodPatch, settings, o.cleaner, map[string]any{"lunch_minutes": 20}), http.StatusForbidden)
	res = o.do(http.MethodPatch, settings, o.admin, map[string]any{"lunch_minutes": 45})
	expect(t, res, http.StatusOK)
	if res.body["lunch_minutes"] != float64(45) || res.body["breakfast_minutes"] != float64(30) {
		t.Fatalf("tiempos: %v", res.body)
	}
	clock(12, 0)
	one(start("lunch"), 1, 2)
	expect(t, o.do(http.MethodPatch, settings, o.admin, map[string]any{"lunch_minutes": 30, "breakfast_minutes": 0}), http.StatusOK)
	clock(12, 55)
	if b = one(end(), 1, 2); b["over_minutes"] != float64(10) {
		t.Fatalf("de más: %v", b)
	}

	// El supervisor lo ve en el tablero; las horas no cambian.
	res = o.do(http.MethodGet, "/api/v1/attendance/day?date="+day.Format(time.DateOnly), o.super, nil)
	expect(t, res, http.StatusOK)
	if n := len(res.list[0].(map[string]any)["breaks"].([]any)); n != 2 {
		t.Fatalf("tablero: %d pausas", n)
	}
	clock(15, 0)
	res = o.do(http.MethodPost, "/api/v1/attendance/clock-out", o.cleaner, gps)
	expect(t, res, http.StatusOK)
	if res.body["worked_minutes"] != float64(480) {
		t.Fatalf("horas: %v", res.body["worked_minutes"])
	}
	res = o.do(http.MethodGet, "/api/v1/attendance/me?month="+day.Format("2006-01"), o.cleaner, nil)
	expect(t, res, http.StatusOK)
	rules := res.body["break_minutes"].(map[string]any)
	if res.body["breaks_over_count"] != float64(1) || rules["breakfast"] != float64(0) || rules["lunch"] != float64(30) {
		t.Fatalf("mes: %v", res.body)
	}

	// Al corregir las horas, el almuerzo que quedo fuera se quita.
	res = o.do(http.MethodPatch, "/api/v1/attendance/"+id, o.admin, map[string]any{"clock_out_at": at(11, 0), "edit_reason": "Se fue antes"})
	one(res, 0, 1)

	// Volver a entrar el mismo dia no da otro desayuno.
	clock(16, 0)
	expect(t, o.do(http.MethodPost, "/api/v1/attendance/clock-in", o.cleaner, gps), http.StatusCreated)
	expect(t, start("breakfast"), http.StatusUnprocessableEntity) // desactivado
	expect(t, o.do(http.MethodPatch, settings, o.admin, map[string]any{"breakfast_minutes": 30}), http.StatusOK)
	expect(t, start("breakfast"), http.StatusConflict)

	// Salir sin marcar el regreso cierra la pausa, sin contar minutos de mas.
	one(start("lunch"), 0, 1)
	clock(19, 0)
	b = one(o.do(http.MethodPost, "/api/v1/attendance/clock-out", o.cleaner, gps), 0, 1)
	if b["unfinished"] != true || b["ended_at"] == nil || b["minutes"] != nil || b["over_minutes"] != float64(0) {
		t.Fatalf("sin regreso: %v", b)
	}

	// El horario de cada persona lo cambia tambien quien administra turnos.
	res = o.do(http.MethodPut, "/api/v1/employees/"+maria+"/schedule", o.admin,
		map[string]any{"blocks": []map[string]any{{"weekday": 1, "starts_at": "07:00", "ends_at": "15:00"}}})
	expect(t, res, http.StatusOK)
	expect(t, o.do(http.MethodPut, "/api/v1/employees/"+maria+"/schedule", o.super, map[string]any{"blocks": []any{}}), http.StatusForbidden)
}
