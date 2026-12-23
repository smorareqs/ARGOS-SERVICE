package main

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/smorareqs/argos-service/internal/app"
	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/modules/authz"
	"github.com/smorareqs/argos-service/internal/modules/evaluations"
	"github.com/smorareqs/argos-service/internal/modules/properties"
	"github.com/smorareqs/argos-service/internal/modules/tenants"
)

// Evaluaciones de demostracion en Garrent (fase07.md §4.8): las cuatro
// plantillas de ARGOS copiadas como formatos de la empresa y unas evaluaciones
// hechas por quien le toca a cada area, una de ellas con acuse.

// demoEvaluation califica todo con el valor mas alto, menos lo que diga set.
type demoEvaluation struct {
	template, by, to, property string
	daysAgo                    int
	set                        map[string]int
	texts                      map[string]string
	ack                        string
}

var demoEvaluations = []demoEvaluation{
	{
		template: "weekly_performance", by: "elena.cux@garrent.gt", to: "maria.ramos@garrent.gt", daysAgo: 9,
		set: map[string]int{"semana_evaluada": 2, "tiempo": 2, "recursos": 3, "reportes": 3},
		texts: map[string]string{
			"fortalezas":  "Camas y baños impecables en todas las unidades.",
			"corregir":    "Se pasó del tiempo en dos salidas de Torre Botánica.",
			"compromisos": "Empezar por la cocina y avisar si a media hora del check-in falta algo.",
		},
		ack: "De acuerdo. Voy a organizar mejor el orden de la limpieza.",
	},
	{
		template: "weekly_performance", by: "elena.cux@garrent.gt", to: "maria.ramos@garrent.gt", daysAgo: 2,
		set: map[string]int{"semana_evaluada": 3, "recursos": 3},
		texts: map[string]string{
			"fortalezas":  "Terminó todas las unidades a tiempo y reportó una fuga en TB-207.",
			"compromisos": "Mantener el ritmo de esta semana.",
		},
	},
	{
		template: "weekly_performance", by: "elena.cux@garrent.gt", to: "carmen.ajanel@garrent.gt", daysAgo: 3,
		set: map[string]int{
			"semana_evaluada": 0, "checklists": 2, "calidad": 3, "tiempo": 2, "recursos": 3, "reportes": 2, "presion": 1, "resultado": 1,
		},
		texts: map[string]string{
			"fortalezas": "Buena disposición y trato con el equipo.",
			"corregir":   "Marcar el checklist en cada paso, no al final.",
		},
	},
	{
		template: "cleaning_quality", by: "elena.cux@garrent.gt", to: "maria.ramos@garrent.gt", property: "TB-504", daysAgo: 1,
		set:   map[string]int{"polvo": 4, "ducha": 4, "basura": 4},
		texts: map[string]string{"notas": "Quedó una marca de agua en el espejo del baño principal."},
	},
	{
		template: "cleaning_quality", by: "elena.cux@garrent.gt", to: "carmen.ajanel@garrent.gt", property: "TB-207", daysAgo: 4,
		set:   map[string]int{"cama": 3, "polvo": 3, "orden": 4, "ducha": 3, "electrodomesticos": 2, "vajilla": 4, "pisos": 3, "contacto": 4},
		texts: map[string]string{"notas": "El microondas tenía restos de comida. Repasar esquinas."},
	},
	{
		template: "laundry_quality", by: "ana.lopez@garrent.gt", to: "carmen.ajanel@garrent.gt", daysAgo: 6,
		set: map[string]int{"arrugas": 2, "insumos": 2, "autonomia": 8},
	},
	{
		template: "attitude", by: "mario.estrada@garrent.gt", to: "luis.torres@garrent.gt", daysAgo: 5,
		set: map[string]int{"puntualidad": 4, "receptividad": 3, "comunicacion": 4, "presion": 4},
	},
}

type evalSeeder struct {
	services  app.Services
	tenantID  uuid.UUID
	admin     authz.Actor
	templates map[string]evaluations.EvaluationTemplate // por clave del catalogo
	staff     map[uuid.UUID]uuid.UUID                   // usuario -> ficha
	units     map[string]uuid.UUID                      // codigo -> propiedad
}

func seedEvaluations(ctx context.Context, services app.Services, ids map[string]tenants.Tenant) error {
	t, ok := ids["garrent"]
	if !ok {
		return nil
	}
	admin, err := services.Auth.UserByEmail(ctx, demoOperations["garrent"].admin)
	if err != nil {
		return err
	}
	ctx = database.WithTenantSchema(ctx, t.SchemaName)
	s := evalSeeder{
		services: services, tenantID: t.ID, admin: authz.Actor{UserID: admin.ID, TenantID: t.ID, Permissions: allPermissions()},
		templates: map[string]evaluations.EvaluationTemplate{}, staff: map[uuid.UUID]uuid.UUID{}, units: map[string]uuid.UUID{},
	}
	existing, err := services.Evaluations.Templates(ctx)
	if err != nil || len(existing) > 0 {
		return err
	}
	if err := s.load(ctx); err != nil {
		return err
	}
	for _, e := range demoEvaluations {
		if err := s.evaluate(ctx, e); err != nil {
			return fmt.Errorf("evaluación de %s: %w", e.to, err)
		}
	}
	fmt.Printf("Evaluaciones de demostración listas: %d formatos, %d evaluaciones.\n", len(s.templates), len(demoEvaluations))
	return nil
}

func (s evalSeeder) load(ctx context.Context) error {
	catalog, err := s.services.Evaluations.Catalog(ctx)
	if err != nil {
		return err
	}
	for _, c := range catalog {
		if s.templates[c.Key], err = s.services.Evaluations.Adopt(ctx, s.admin, c.Key); err != nil {
			return err
		}
	}
	staff, err := s.services.Employees.List(ctx, nil)
	if err != nil {
		return err
	}
	for _, e := range staff {
		s.staff[e.UserID] = e.ID
	}
	units, _, err := s.services.Properties.List(ctx, s.admin, properties.ListFilter{Limit: 100})
	for _, p := range units {
		s.units[p.Code] = p.ID
	}
	return err
}

func (s evalSeeder) evaluate(ctx context.Context, e demoEvaluation) error {
	by, err := s.services.Auth.UserByEmail(ctx, e.by)
	if err != nil {
		return err
	}
	to, err := s.services.Auth.UserByEmail(ctx, e.to)
	if err != nil {
		return err
	}
	actor := s.admin
	if by.ID != s.admin.UserID {
		actor = authz.Actor{UserID: by.ID, TenantID: s.tenantID, Permissions: map[authz.Permission]bool{authz.HREvaluationsTeam: true}}
	}
	t := s.templates[e.template]
	in := evaluations.EvaluationCreate{TemplateID: t.ID, EmployeeID: s.staff[to.ID]}
	in.EvaluatedOn = time.Now().AddDate(0, 0, -e.daysAgo).Format(time.DateOnly)
	in.Answers = e.answers(t.Definition)
	if e.property != "" {
		in.PropertyID = ptr(s.units[e.property])
	}
	done, err := s.services.Evaluations.Create(ctx, actor, in)
	if err != nil || e.ack == "" {
		return err
	}
	own := authz.Actor{UserID: to.ID, TenantID: s.tenantID}
	_, err = s.services.Evaluations.Acknowledge(ctx, own, done.ID, evaluations.EvaluationAcknowledge{Note: &e.ack})
	return err
}

func (e demoEvaluation) answers(def evaluations.EvaluationDefinition) []evaluations.EvaluationAnswer {
	out := []evaluations.EvaluationAnswer{}
	for _, sec := range def.Sections {
		for _, it := range sec.Items {
			a := evaluations.EvaluationAnswer{ItemID: it.ID}
			v, given := e.set[it.ID]
			switch it.Type {
			case evaluations.ItemText:
				if text, ok := e.texts[it.ID]; ok {
					a.Text = &text
				}
			case evaluations.ItemRating:
				if !given {
					v = def.Scale[0].Points
				}
				a.Value = &v
			case evaluations.ItemNumber:
				if !given {
					v = *it.Max
				}
				a.Value = &v
			default:
				a.Value = &v
			}
			out = append(out, a)
		}
	}
	return out
}
