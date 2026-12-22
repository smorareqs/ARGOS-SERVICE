package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/smorareqs/argos-service/internal/app"
	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/modules/authz"
	"github.com/smorareqs/argos-service/internal/modules/employees"
	"github.com/smorareqs/argos-service/internal/modules/hrrequests"
	"github.com/smorareqs/argos-service/internal/modules/tenants"
)

// Cuadro armado dia por dia en Garrent (fase07.md §4.7): la nomenclatura del
// cliente como turnos de la leyenda y cuatro semanas armadas con los
// patrones de su hoja "Calendario de Horarios" de diciembre de 2026 (semanas
// #2, #3 y #4, y una con Entre Arenas y el asueto del 1 de enero), puestos
// sobre el personal de demostracion. Si hoy cae fuera de esas semanas, se
// arman alrededor de la semana actual.

var demoLegend = []employees.ShiftTemplateInput{
	{Name: ptr("Día completo"), Code: ptr("DC"), StartsAt: ptr("07:30"), EndsAt: ptr("16:30"), Color: ptr("sage")},
	{Name: ptr("Media jornada"), Code: ptr("MJ"), StartsAt: ptr("07:30"), EndsAt: ptr("11:30"), Color: ptr("sun")},
	{Name: ptr("Oficina"), Code: ptr("OF"), StartsAt: ptr("07:30"), EndsAt: ptr("16:30"), Color: ptr("olive")},
	{Name: ptr("Garita"), Code: ptr("G"), StartsAt: ptr("16:00"), EndsAt: ptr("07:00"), Color: ptr("slate")},
	{Name: ptr("Entre Arenas"), Code: ptr("EA"), StartsAt: ptr("07:30"), EndsAt: ptr("16:30"), Color: ptr("aqua")},
}

// planToken es una celda de la hoja: sigla de la leyenda (o rest, leave,
// holiday), otro horario y nota.
type planToken struct {
	code, kind, starts, ends, note string
}

var planTokens = map[string]planToken{
	"DC":   {code: "DC"},
	"DC8":  {code: "DC", starts: "08:00", ends: "17:00"},
	"R3":   {code: "DC", starts: "09:00", ends: "17:00", note: "Repone 3 horas"},
	"MJ":   {code: "MJ"},
	"MJT":  {code: "MJ", starts: "11:30", ends: "16:30"},
	"MJ12": {code: "MJ", starts: "07:30", ends: "12:00"},
	"MJ8":  {code: "MJ", starts: "08:00", ends: "12:00"},
	"OF":   {code: "OF"},
	"OFB":  {code: "OF", note: "Breogán"},
	"G":    {code: "G"},
	"EA":   {code: "EA"},
	"D":    {kind: employees.DayRest},
	"P":    {kind: employees.DayLeave},
	"A":    {kind: employees.DayHoliday},
}

// demoPlanRows: correo -> fila de la hoja que le toca.
var demoPlanRows = []string{"maria.ramos@garrent.gt", "carmen.ajanel@garrent.gt", "elena.cux@garrent.gt",
	"luis.torres@garrent.gt", "diego.castillo@garrent.gt", "mario.estrada@garrent.gt"}

// demoPlanWeeks: semanas de lunes a domingo, una fila por persona de
// demoPlanRows (en la hoja: Glenda, Claudia, Azucena, Waleska, Eduardo y Gilma).
var demoPlanWeeks = [][]string{
	{ // Semana #2 de diciembre
		"DC DC MJ D DC DC DC8",
		"MJ DC DC DC DC MJ D",
		"OF OFB OF DC DC D DC8",
		"DC D MJ R3 DC DC DC8",
		"DC DC DC MJ D DC DC8",
		"DC DC DC D MJ DC DC8",
	},
	{ // Semana #3 de diciembre
		"DC P P P DC DC DC8",
		"DC DC DC DC DC DC D",
		"DC MJ DC DC MJ D DC8",
		"DC DC D MJ DC DC DC8",
		"DC D MJ DC DC DC DC8",
		"DC DC DC D MJT DC DC8",
	},
	{ // Semana #4 de diciembre
		"DC DC DC DC D DC DC8",
		"MJ DC DC DC DC DC D",
		"OF OFB MJ12 D DC DC DC8",
		"D MJ DC DC DC DC DC8",
		"DC G G DC DC D MJ8",
		"DC DC DC MJ D DC DC8",
	},
	{ // Fin de año: Entre Arenas y el asueto del 1 de enero
		"DC EA EA EA D MJ DC8",
		"DC DC DC MJ A DC D",
		"OF OF OF DC A MJ D",
		"DC DC D MJ A DC DC8",
		"MJ D DC DC A DC DC8",
		"DC DC DC D A DC DC8",
	},
}

func seedRosterPlan(ctx context.Context, services app.Services, db *database.DB, ids map[string]tenants.Tenant) error {
	t, ok := ids["garrent"]
	if !ok {
		return nil
	}
	admin, err := services.Auth.UserByEmail(ctx, demoOperations["garrent"].admin)
	if err != nil {
		return err
	}
	tctx := database.WithTenantSchema(ctx, t.SchemaName)
	actor := authz.Actor{UserID: admin.ID, TenantID: t.ID, Permissions: allPermissions()}

	var planned int
	if err := db.InTx(tctx, func(q database.Querier) error {
		return q.QueryRow(tctx, `SELECT count(*) FROM roster_entries`).Scan(&planned)
	}); err != nil || planned > 0 {
		return err
	}
	codes := map[string]uuid.UUID{}
	list, err := services.Employees.ShiftTemplates(tctx)
	if err != nil {
		return err
	}
	for _, st := range list {
		codes[st.Code] = st.ID
	}
	for _, in := range demoLegend {
		if _, ok := codes[*in.Code]; ok {
			continue
		}
		st, err := services.Employees.CreateShiftTemplate(tctx, actor, in)
		if err != nil {
			return fmt.Errorf("leyenda del cuadro: %w", err)
		}
		codes[st.Code] = st.ID
	}
	people := map[string]uuid.UUID{}
	staff, err := services.Employees.List(tctx, nil)
	if err != nil {
		return err
	}
	for _, e := range staff {
		people[e.Email] = e.ID
	}

	days := []hrrequests.PlanDay{}
	first := planAnchor().AddDate(0, 0, -7)
	for w, rows := range demoPlanWeeks {
		monday := first.AddDate(0, 0, 7*w)
		for r, row := range rows {
			id, ok := people[demoPlanRows[r]]
			if !ok {
				continue
			}
			for d, tok := range strings.Fields(row) {
				days = append(days, planDay(id, monday.AddDate(0, 0, d), planTokens[tok], codes))
			}
		}
	}
	if len(days) == 0 {
		return nil
	}
	if _, err := services.HRRequests.Plan(tctx, actor, hrrequests.PlanInput{Days: days}); err != nil {
		warnSeed("cuadro armado", err)
		return nil
	}
	fmt.Printf("Cuadro de turnos armado: %d días con la nomenclatura del cliente.\n", len(days))
	return nil
}

// planAnchor es el lunes de la semana #3 de diciembre de 2026 (la de la hoja)
// si hoy cae entre la semana #2 y la de fin de año; si no, el lunes de esta
// semana.
func planAnchor() time.Time {
	loc, err := time.LoadLocation("America/Guatemala")
	if err != nil {
		loc = time.FixedZone("CST", -6*3600)
	}
	now := time.Now().In(loc)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	monday := today.AddDate(0, 0, -((int(today.Weekday()) + 6) % 7))
	sheet := time.Date(2026, time.December, 14, 0, 0, 0, 0, time.UTC)
	if !monday.Before(sheet.AddDate(0, 0, -7)) && !monday.After(sheet.AddDate(0, 0, 14)) {
		return sheet
	}
	return monday
}

func planDay(emp uuid.UUID, d time.Time, tok planToken, codes map[string]uuid.UUID) hrrequests.PlanDay {
	day := hrrequests.PlanDay{EmployeeID: emp, Date: d.Format(time.DateOnly), Kind: tok.kind}
	if tok.code != "" {
		id := codes[tok.code]
		day.Kind, day.ShiftTemplateID = employees.DayShift, &id
	}
	if tok.starts != "" {
		day.StartsAt, day.EndsAt = ptr(tok.starts), ptr(tok.ends)
	}
	if tok.note != "" {
		day.Note = ptr(tok.note)
	}
	return day
}
