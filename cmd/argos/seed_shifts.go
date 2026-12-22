package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/smorareqs/argos-service/internal/app"
	"github.com/smorareqs/argos-service/internal/core/apperr"
	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/core/optional"
	"github.com/smorareqs/argos-service/internal/modules/authz"
	"github.com/smorareqs/argos-service/internal/modules/employees"
	"github.com/smorareqs/argos-service/internal/modules/hrrequests"
	"github.com/smorareqs/argos-service/internal/modules/maintenance"
	"github.com/smorareqs/argos-service/internal/modules/tenants"
)

// Datos de la fase 7 (Persona A) en Garrent: turnos de la empresa, rotaciones
// (limpieza en 2 mañanas, 2 tardes y 2 descansos; seguridad en 24 x 48),
// solicitudes en cada estado para la bandeja de la ama de llaves y del jefe
// de mantenimiento, y dos incidencias programadas en el cronograma. Las
// fechas se calculan desde hoy para que la demo siempre tenga algo por venir.

var demoShifts = []employees.ShiftTemplateInput{
	{Name: ptr("Mañana"), Code: ptr("M"), StartsAt: ptr("07:00"), EndsAt: ptr("15:00"), Color: ptr("sun")},
	{Name: ptr("Tarde"), Code: ptr("T"), StartsAt: ptr("15:00"), EndsAt: ptr("23:00"), Color: ptr("sky")},
	{Name: ptr("Noche"), Code: ptr("N"), StartsAt: ptr("23:00"), EndsAt: ptr("07:00"), Color: ptr("night")},
	{Name: ptr("Guardia 24 h"), Code: ptr("24"), StartsAt: ptr("07:00"), EndsAt: ptr("07:00"), Color: ptr("terracotta")},
}

// demoRotations: correo -> ciclo con las siglas de demoShifts ("" = descanso).
var demoRotations = map[string][]string{
	"maria.ramos@garrent.gt":   {"M", "M", "T", "T", "", ""},
	"carmen.ajanel@garrent.gt": {"T", "T", "", "", "M", "M"},
	"sofia.mendez@garrent.gt":  {"24", "", ""},
}

type shiftSeeder struct {
	services app.Services
	db       *database.DB
	ctx      context.Context
	tenant   tenants.Tenant
	admin    authz.Actor
	today    time.Time
	cycle    time.Time // dia 1 de las rotaciones
	people   map[string]uuid.UUID
}

func seedShifts(ctx context.Context, services app.Services, db *database.DB, ids map[string]tenants.Tenant) error {
	t, ok := ids["garrent"]
	if !ok {
		return nil
	}
	admin, err := services.Auth.UserByEmail(ctx, demoOperations["garrent"].admin)
	if err != nil {
		return err
	}
	loc, err := time.LoadLocation("America/Guatemala")
	if err != nil {
		loc = time.FixedZone("CST", -6*3600)
	}
	now := time.Now().In(loc)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	s := &shiftSeeder{
		services: services, db: db, ctx: database.WithTenantSchema(ctx, t.SchemaName), tenant: t,
		admin: authz.Actor{UserID: admin.ID, TenantID: t.ID, Permissions: allPermissions()},
		today: today, cycle: today.AddDate(0, 0, -((int(today.Weekday()) + 6) % 7)), // el lunes de esta semana
		people: map[string]uuid.UUID{},
	}
	existing, err := services.Employees.ShiftTemplates(s.ctx)
	if err != nil || len(existing) > 0 {
		return err
	}
	if err := s.run(); err != nil {
		return fmt.Errorf("turnos y solicitudes de demostración: %w", err)
	}
	fmt.Println("Turnos, rotaciones, solicitudes y cronograma de demostración listos.")
	return nil
}

func (s *shiftSeeder) run() error {
	codes := map[string]uuid.UUID{}
	for _, in := range demoShifts {
		st, err := s.services.Employees.CreateShiftTemplate(s.ctx, s.admin, in)
		if err != nil {
			return err
		}
		codes[st.Code] = st.ID
	}
	list, err := s.services.Employees.List(s.ctx, nil)
	if err != nil {
		return err
	}
	for _, e := range list {
		s.people[e.Email] = e.ID
	}
	for email, cycle := range demoRotations {
		id, ok := s.people[email]
		if !ok {
			continue
		}
		slots := make([]optional.Item[uuid.UUID], len(cycle))
		for i, code := range cycle {
			if code != "" {
				v := codes[code]
				slots[i] = optional.ItemOf(&v)
			}
		}
		if _, err := s.services.Employees.SetRotation(s.ctx, s.admin, id, employees.RotationSet{
			StartsOn: s.cycle.Format(time.DateOnly), Slots: slots,
		}); err != nil {
			return fmt.Errorf("rotación de %s: %w", email, err)
		}
	}
	if err := s.requests(); err != nil {
		return err
	}
	return s.schedule()
}

// on devuelve el primer dia, desde dentro de n dias, en que el ciclo de 6 dias
// de limpieza esta en la posicion pos.
func (s *shiftSeeder) on(n, pos int) time.Time {
	d := s.today.AddDate(0, 0, n)
	for int(d.Sub(s.cycle).Hours()/24)%6 != pos {
		d = d.AddDate(0, 0, 1)
	}
	return d
}

func (s *shiftSeeder) actor(email string, perms ...authz.Permission) (authz.Actor, error) {
	user, err := s.services.Auth.UserByEmail(s.ctx, email)
	if err != nil {
		return authz.Actor{}, err
	}
	set := map[authz.Permission]bool{}
	for _, p := range perms {
		set[p] = true
	}
	return authz.Actor{UserID: user.ID, TenantID: s.tenant.ID, Permissions: set}, nil
}

// requests deja una solicitud en cada estado: vacaciones pendientes de María,
// un cambio de turno que espera a María, un permiso del IGSS pendiente para
// el jefe de mantenimiento y unas vacaciones aprobadas de Diego.
func (s *shiftSeeder) requests() error {
	own := []authz.Permission{authz.HRRequestsOwn}
	team := []authz.Permission{authz.HRRequestsOwn, authz.HRRequestsTeam}
	maria, err := s.actor("maria.ramos@garrent.gt", own...)
	if err != nil {
		return err
	}
	carmen, err := s.actor("carmen.ajanel@garrent.gt", own...)
	if err != nil {
		return err
	}
	luis, err := s.actor("luis.torres@garrent.gt", own...)
	if err != nil {
		return err
	}
	diego, err := s.actor("diego.castillo@garrent.gt", own...)
	if err != nil {
		return err
	}
	elena, err := s.actor("elena.cux@garrent.gt", team...)
	if err != nil {
		return err
	}
	mario, err := s.actor("mario.estrada@garrent.gt", team...)
	if err != nil {
		return err
	}
	date := func(t time.Time) string { return t.Format(time.DateOnly) }

	vacation := s.on(21, 0)
	s.request(maria, hrrequests.RequestCreate{
		Type: "vacation", StartsOn: date(vacation), EndsOn: ptr(date(vacation.AddDate(0, 0, 9))),
		Note: ptr("Viaje a Xela con mi familia."),
	})
	swapDay := s.on(3, 0)
	s.request(carmen, hrrequests.RequestCreate{
		Type: "shift_swap", StartsOn: date(swapDay), PeerEmployeeID: ptr(s.people["maria.ramos@garrent.gt"]),
		PeerDate: ptr(date(swapDay)), Note: ptr("Tengo clases en la tarde; ¿me das tu mañana?"),
	})
	medical := s.on(1, 4)
	if r, ok := s.request(carmen, hrrequests.RequestCreate{
		Type: "leave", LeaveReason: ptr("medical"), StartsOn: date(medical), StartTime: ptr("08:00"), EndTime: ptr("10:30"),
		Note: ptr("Cita en el centro de salud."),
	}); ok {
		s.decide(elena, r, true, "Avísale a María para que cubra la primera hora.")
	}
	igss := s.today.AddDate(0, 0, 2)
	for igss.Weekday() == time.Saturday || igss.Weekday() == time.Sunday {
		igss = igss.AddDate(0, 0, 1)
	}
	s.request(luis, hrrequests.RequestCreate{
		Type: "leave", LeaveReason: ptr("igss"), StartsOn: date(igss), Note: ptr("Consulta de seguimiento en el IGSS."),
	})
	trip := s.today.AddDate(0, 0, 35)
	for trip.Weekday() != time.Monday {
		trip = trip.AddDate(0, 0, 1)
	}
	if r, ok := s.request(diego, hrrequests.RequestCreate{
		Type: "vacation", StartsOn: date(trip), EndsOn: ptr(date(trip.AddDate(0, 0, 2))),
	}); ok {
		s.decide(mario, r, true, "")
	}
	return nil
}

// request crea la solicitud; si las fechas no cuadran (p. ej. el saldo), avisa
// y sigue: la demo no depende de cada una.
func (s *shiftSeeder) request(actor authz.Actor, in hrrequests.RequestCreate) (hrrequests.EmployeeRequest, bool) {
	r, err := s.services.HRRequests.Create(s.ctx, actor, in)
	if err != nil {
		warnSeed("solicitud "+in.Type, err)
		return r, false
	}
	return r, true
}

func (s *shiftSeeder) decide(actor authz.Actor, r hrrequests.EmployeeRequest, approve bool, note string) {
	var err error
	if approve {
		_, err = s.services.HRRequests.Approve(s.ctx, actor, r.ID, hrrequests.Approve{Note: optStr(note)})
	} else {
		_, err = s.services.HRRequests.Reject(s.ctx, actor, r.ID, hrrequests.Reject{Note: note})
	}
	if err != nil {
		warnSeed("decisión de la solicitud", err)
	}
}

func warnSeed(what string, err error) {
	var ae *apperr.Error
	if errors.As(err, &ae) {
		fmt.Printf("Aviso: %s de demostración omitida: %s\n", what, ae.Message)
		return
	}
	fmt.Printf("Aviso: %s de demostración omitida: %v\n", what, err)
}

// schedule programa dos incidencias abiertas en el cronograma del jefe de
// mantenimiento.
func (s *shiftSeeder) schedule() error {
	mario, err := s.actor("mario.estrada@garrent.gt", authz.MaintenanceAssign, authz.MaintenanceRead, authz.MaintenanceManage)
	if err != nil {
		return err
	}
	plan := []struct {
		title, assignee string
		days            int
	}{
		{"Luz del pasillo fundida", "luis.torres@garrent.gt", 2},
		{"La puerta del patio no cierra bien", "diego.castillo@garrent.gt", 4},
	}
	for _, p := range plan {
		var id uuid.UUID
		err := s.db.InTx(s.ctx, func(q database.Querier) error {
			return q.QueryRow(s.ctx, `SELECT id FROM maintenance_tickets WHERE title = $1 AND scheduled_for IS NULL LIMIT 1`, p.title).Scan(&id)
		})
		if err != nil {
			warnSeed("programación de "+p.title, err)
			continue
		}
		user, err := s.services.Auth.UserByEmail(s.ctx, p.assignee)
		if err != nil {
			return err
		}
		if _, err := s.services.Maintenance.ScheduleTicket(s.ctx, mario, id, maintenance.TicketSchedule{
			Date: ptr(s.today.AddDate(0, 0, p.days).Format(time.DateOnly)), AssigneeID: &user.ID, Note: "Programada por el jefe de mantenimiento.",
		}); err != nil {
			warnSeed("programación de "+p.title, err)
		}
	}
	return nil
}
