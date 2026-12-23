package hrrequests

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/smorareqs/argos-service/internal/core/apperr"
	"github.com/smorareqs/argos-service/internal/modules/authz"
	"github.com/smorareqs/argos-service/internal/modules/employees"
)

func str(s string) *string { return &s }

func fieldOf(err error) string {
	var ae *apperr.Error
	if errors.As(err, &ae) {
		return ae.Field
	}
	return ""
}

func TestParse(t *testing.T) {
	peer := uuid.New()
	cases := []struct {
		name  string
		in    RequestCreate
		field string
	}{
		{"fin antes del inicio", RequestCreate{Type: "vacation", StartsOn: "2027-01-10", EndsOn: str("2027-01-09")}, "body.ends_on"},
		{"mas de 90 dias", RequestCreate{Type: "vacation", StartsOn: "2027-01-01", EndsOn: str("2027-04-01")}, "body.ends_on"},
		{"permiso sin motivo", RequestCreate{Type: "leave", StartsOn: "2027-01-10"}, "body.leave_reason"},
		{"horas en vacaciones", RequestCreate{Type: "vacation", StartsOn: "2027-01-10", StartTime: str("08:00")}, "body.leave_reason"},
		{"solo hora de entrada", RequestCreate{Type: "leave", LeaveReason: str("medical"), StartsOn: "2027-01-10", StartTime: str("08:00")}, "body.end_time"},
		{"horas al reves", RequestCreate{Type: "leave", LeaveReason: str("medical"), StartsOn: "2027-01-10", StartTime: str("11:00"), EndTime: str("09:00")}, "body.end_time"},
		{"horas en varios dias", RequestCreate{Type: "leave", LeaveReason: str("medical"), StartsOn: "2027-01-10", EndsOn: str("2027-01-11"), StartTime: str("08:00"), EndTime: str("09:00")}, "body.end_time"},
		{"compañero en un permiso", RequestCreate{Type: "leave", LeaveReason: str("igss"), StartsOn: "2027-01-10", PeerEmployeeID: &peer}, "body.peer_employee_id"},
		{"cambio sin compañero", RequestCreate{Type: "shift_swap", StartsOn: "2027-01-10", PeerDate: str("2027-01-10")}, "body.peer_employee_id"},
		{"cambio sin dia", RequestCreate{Type: "shift_swap", StartsOn: "2027-01-10", PeerEmployeeID: &peer}, "body.peer_date"},
		{"vacaciones validas", RequestCreate{Type: "vacation", StartsOn: "2027-01-10", EndsOn: str("2027-01-20")}, ""},
	}
	for _, c := range cases {
		_, err := parse(c.in)
		if fieldOf(err) != c.field || (c.field == "" && err != nil) {
			t.Errorf("%s: %v (campo %q)", c.name, err, fieldOf(err))
		}
	}
	p, err := parse(RequestCreate{Type: "leave", LeaveReason: str("medical"), StartsOn: "2027-01-10", StartTime: str("08:00"), EndTime: str("10:30")})
	if err != nil || p.hours != 2.5 {
		t.Fatalf("permiso por horas: %v %v", p.hours, err)
	}
	// En un cambio de turno ends_on no cuenta: es el mismo dia.
	p, err = parse(RequestCreate{Type: "shift_swap", StartsOn: "2027-01-10", EndsOn: str("2027-01-20"), PeerEmployeeID: &peer, PeerDate: str("2027-01-11")})
	if err != nil || !p.to.Equal(p.from) {
		t.Fatalf("cambio de turno: %v %v", p.to, err)
	}
}

func TestShiftDays(t *testing.T) {
	from := time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC) // lunes
	to := from.AddDate(0, 0, 6)
	// Sin horario: lunes a viernes.
	if n := shiftDays(employees.PersonShifts{Days: map[string]*employees.Shift{}}, from, to); n != 5 {
		t.Fatalf("sin horario = %v", n)
	}
	m := &employees.Shift{Code: "M"}
	ps := employees.PersonShifts{Defined: true, Days: map[string]*employees.Shift{"2027-01-04": m, "2027-01-05": m, "2027-01-08": m}}
	if n := shiftDays(ps, from, to); n != 3 {
		t.Fatalf("con turnos = %v", n)
	}
}

func TestBalanceError(t *testing.T) {
	cases := []struct {
		n    float64
		own  bool
		want string
	}{
		{0, true, "Aún no tienes días de vacaciones disponibles."},
		{-2, false, "Aún no tiene días de vacaciones disponibles."},
		{1, true, "Solo te queda 1 día de vacaciones."},
		{4.5, false, "Solo le quedan 4.5 días de vacaciones."},
	}
	for _, c := range cases {
		var ae *apperr.Error
		if !errors.As(balanceError(c.n, c.own), &ae) || ae.Message != c.want || ae.Field != "body.ends_on" {
			t.Errorf("%v %v: %v", c.n, c.own, ae)
		}
	}
}

func TestCan(t *testing.T) {
	me, other, peer := uuid.New(), uuid.New(), uuid.New()
	team := scope{actor: authz.Actor{UserID: me}, areas: employees.TeamAreas("housekeeping"), today: "2027-01-10"}
	req := func(user uuid.UUID, area, status, starts string) EmployeeRequest {
		return EmployeeRequest{Employee: Person{UserID: user, Area: area}, Status: status, StartsOn: starts, Peer: &Peer{UserID: peer}}
	}
	if c := team.can(req(other, "housekeeping", "pending", "2027-01-20")); !c.Approve || c.Cancel {
		t.Errorf("pendiente de su area: %+v", c)
	}
	if c := team.can(req(other, "maintenance", "pending", "2027-01-20")); c.Approve {
		t.Errorf("otra area: %+v", c)
	}
	if c := team.can(req(me, "housekeeping", "pending", "2027-01-20")); c.Approve || !c.Cancel {
		t.Errorf("la propia: %+v", c)
	}
	if c := team.can(req(me, "housekeeping", "approved", "2027-01-10")); c.Cancel {
		t.Errorf("aprobada que ya empezo: %+v", c)
	}
	if c := team.can(req(me, "housekeeping", "approved", "2027-01-11")); !c.Cancel {
		t.Errorf("aprobada por venir: %+v", c)
	}
	asPeer := scope{actor: authz.Actor{UserID: peer}, areas: []string{}, today: "2027-01-10"}
	if c := asPeer.can(req(other, "housekeeping", "awaiting_peer", "2027-01-20")); !c.Respond || c.Approve || c.Cancel {
		t.Errorf("el compañero: %+v", c)
	}
	// Administracion (supervisores) aprueba todas las areas.
	if len(employees.TeamAreas("admin")) != len(employees.Areas) {
		t.Errorf("administracion: %v", employees.TeamAreas("admin"))
	}
}

func TestCheckPast(t *testing.T) {
	today := "2027-01-10"
	vac, _ := parse(RequestCreate{Type: "vacation", StartsOn: "2027-01-09"})
	if fieldOf(checkPast(vac, today)) != "body.starts_on" {
		t.Error("vacaciones en el pasado")
	}
	leave, _ := parse(RequestCreate{Type: "leave", LeaveReason: str("medical"), StartsOn: "2026-12-20"})
	if checkPast(leave, today) != nil {
		t.Error("un permiso se registra hasta 30 dias despues")
	}
	old, _ := parse(RequestCreate{Type: "leave", LeaveReason: str("medical"), StartsOn: "2026-12-01"})
	if checkPast(old, today) == nil {
		t.Error("permiso de hace mas de 30 dias")
	}
}
