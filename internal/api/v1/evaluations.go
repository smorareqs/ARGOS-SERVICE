package v1

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/smorareqs/argos-service/internal/api"
	"github.com/smorareqs/argos-service/internal/modules/auth"
	"github.com/smorareqs/argos-service/internal/modules/authz"
	"github.com/smorareqs/argos-service/internal/modules/evaluations"
)

// Evaluaciones del personal (fase07.md §4.8). No dependen de la bandera
// payroll: nunca tocan la nomina.

// EvaluationParam es el id de la evaluacion en la ruta.
type EvaluationParam struct {
	EvaluationID uuid.UUID `path:"evaluation_id" format:"uuid"`
}

// EvaluationTemplateParam es el id del formato en la ruta.
type EvaluationTemplateParam struct {
	TemplateID uuid.UUID `path:"template_id" format:"uuid"`
}

type (
	evaluationOutput     struct{ Body evaluations.Evaluation }
	evaluationListOutput struct {
		Body page[evaluations.EvaluationSummary]
	}
	evalPeopleOutput struct {
		Body page[evaluations.EvaluationPerson]
	}
	evalTemplateOutput struct {
		Body evaluations.EvaluationTemplate
	}
	evalTemplatesOutput struct {
		Body page[evaluations.EvaluationTemplate]
	}
	evalCatalogOutput struct {
		Body page[evaluations.EvaluationCatalogTemplate]
	}
)

func registerEvaluations(v1 huma.API, svc *evaluations.Service, guard *api.Guard) {
	grp := huma.NewGroup(v1)
	grp.UseSimpleModifier(func(op *huma.Operation) {
		op.Tags = []string{"evaluaciones"}
		op.Security = api.Secured
	})
	manage := guard.RequirePermission(authz.HREvaluationsManage)
	evaluators := guard.RequireAnyPermission(authz.HREvaluationsTeam, authz.HREvaluationsManage)
	anyone := guard.RequireAnyPermission(authz.HREvaluationsOwn, authz.HREvaluationsTeam, authz.HREvaluationsManage)
	registerEvaluationTemplates(grp, svc, manage, evaluators)

	huma.Register(grp, huma.Operation{
		OperationID: "list-evaluations", Method: http.MethodGet, Path: "/evaluations", Summary: "Evaluaciones",
		Description: "La mas reciente primero, sin formato ni respuestas. Con .own, las propias que se compartieron; con .team, las de su area; " +
			"con .manage, todas. Nadie ve una interna sobre si mismo.",
		Middlewares: anyone,
	}, authed(func(ctx context.Context, p auth.Principal, in *struct {
		EmployeeID uuid.UUID `query:"employee_id" format:"uuid"`
		TemplateID uuid.UUID `query:"template_id" format:"uuid"`
		Mine       bool      `query:"mine" doc:"Solo las mias (app)."`
		Pending    bool      `query:"pending" doc:"Solo las que esperan acuse."`
		Cursor     string    `query:"cursor" maxLength:"512"`
		Limit      int       `query:"limit" minimum:"0" maximum:"500"`
	},
	) (*evaluationListOutput, error) {
		f := evaluations.Filter{Mine: in.Mine, Pending: in.Pending, Cursor: in.Cursor, Limit: in.Limit}
		if in.EmployeeID != uuid.Nil {
			f.EmployeeID = &in.EmployeeID
		}
		if in.TemplateID != uuid.Nil {
			f.TemplateID = &in.TemplateID
		}
		items, next, err := svc.List(ctx, p.Actor(), f)
		return &evaluationListOutput{Body: page[evaluations.EvaluationSummary]{Items: items, NextCursor: next}}, err
	}))
	huma.Register(grp, huma.Operation{
		OperationID: "list-evaluation-people", Method: http.MethodGet, Path: "/evaluations/people", Summary: "A quien puedo evaluar",
		Description: "Colaboradores activos de su area (o todos), con la fecha de su ultima evaluacion.", Middlewares: evaluators,
	}, authed(func(ctx context.Context, p auth.Principal, _ *struct{}) (*evalPeopleOutput, error) {
		list, err := svc.People(ctx, p.Actor())
		return &evalPeopleOutput{Body: pageOf(list)}, err
	}))
	huma.Register(grp, huma.Operation{
		OperationID: "create-evaluation", Method: http.MethodPost, Path: "/evaluations", Summary: "Nueva evaluacion",
		Description: "Guarda copia del formato y calcula el puntaje. Si el formato se comparte, publica evaluation.shared. " +
			"Un error en una respuesta viene en body.answers.<item_id>.",
		DefaultStatus: http.StatusCreated, Middlewares: evaluators, Errors: []int{http.StatusNotFound, http.StatusUnprocessableEntity},
	}, authed(func(ctx context.Context, p auth.Principal, in *struct{ Body evaluations.EvaluationCreate }) (*evaluationOutput, error) {
		out, err := svc.Create(ctx, p.Actor(), in.Body)
		return &evaluationOutput{Body: out}, err
	}))
	huma.Register(grp, huma.Operation{
		OperationID: "get-evaluation", Method: http.MethodGet, Path: "/evaluations/{evaluation_id}", Summary: "Una evaluacion",
		Description: "Con el formato tal como estaba al evaluar y las respuestas. 404 si no la puede ver.",
		Middlewares: anyone, Errors: []int{http.StatusNotFound},
	}, authed(func(ctx context.Context, p auth.Principal, in *EvaluationParam) (*evaluationOutput, error) {
		out, err := svc.Get(ctx, p.Actor(), in.EvaluationID)
		return &evaluationOutput{Body: out}, err
	}))
	huma.Register(grp, huma.Operation{
		OperationID: "update-evaluation", Method: http.MethodPut, Path: "/evaluations/{evaluation_id}", Summary: "Corregir una evaluacion",
		Description: "Quien la hizo o hr.evaluations.manage, mientras el colaborador no haya dado su acuse (409 despues).",
		Middlewares: evaluators, Errors: []int{http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity},
	}, authed(func(ctx context.Context, p auth.Principal, in *struct {
		EvaluationParam
		Body evaluations.EvaluationUpdate
	},
	) (*evaluationOutput, error) {
		out, err := svc.Update(ctx, p.Actor(), in.EvaluationID, in.Body)
		return &evaluationOutput{Body: out}, err
	}))
	huma.Register(grp, huma.Operation{
		OperationID: "delete-evaluation", Method: http.MethodDelete, Path: "/evaluations/{evaluation_id}", Summary: "Borrar una evaluacion",
		Description: "Mismas reglas que corregirla.", DefaultStatus: http.StatusNoContent,
		Middlewares: evaluators, Errors: []int{http.StatusNotFound, http.StatusConflict},
	}, authed(func(ctx context.Context, p auth.Principal, in *EvaluationParam) (*struct{}, error) {
		return noContent(svc.Delete(ctx, p.Actor(), in.EvaluationID))
	}))
	huma.Register(grp, huma.Operation{
		OperationID: "acknowledge-evaluation", Method: http.MethodPost, Path: "/evaluations/{evaluation_id}/acknowledge", Summary: "Dar acuse",
		Description: "Solo el colaborador evaluado, una vez (409 si ya lo dio; 404 si no es suya o es interna).",
		Middlewares: guard.RequirePermission(authz.HREvaluationsOwn), Errors: []int{http.StatusNotFound, http.StatusConflict},
	}, authed(func(ctx context.Context, p auth.Principal, in *struct {
		EvaluationParam
		Body evaluations.EvaluationAcknowledge
	},
	) (*evaluationOutput, error) {
		out, err := svc.Acknowledge(ctx, p.Actor(), in.EvaluationID, in.Body)
		return &evaluationOutput{Body: out}, err
	}))
}

func registerEvaluationTemplates(grp huma.API, svc *evaluations.Service, manage, evaluators huma.Middlewares) {
	huma.Register(grp, huma.Operation{
		OperationID: "list-evaluation-catalog", Method: http.MethodGet, Path: "/evaluation-catalog", Summary: "Plantillas de ARGOS",
		Description: "Formatos listos para copiar; adopted marca los que la empresa ya tiene.", Middlewares: manage,
	}, authed(func(ctx context.Context, _ auth.Principal, _ *struct{}) (*evalCatalogOutput, error) {
		list, err := svc.Catalog(ctx)
		return &evalCatalogOutput{Body: pageOf(list)}, err
	}))
	huma.Register(grp, huma.Operation{
		OperationID: "adopt-evaluation-template", Method: http.MethodPost, Path: "/evaluation-catalog/{key}/adopt",
		Summary:     "Usar una plantilla de ARGOS",
		Description: "La copia a los formatos de la empresa, donde se puede editar.", DefaultStatus: http.StatusCreated,
		Middlewares: manage, Errors: []int{http.StatusNotFound},
	}, authed(func(ctx context.Context, p auth.Principal, in *struct {
		Key string `path:"key" maxLength:"64"`
	},
	) (*evalTemplateOutput, error) {
		out, err := svc.Adopt(ctx, p.Actor(), in.Key)
		return &evalTemplateOutput{Body: out}, err
	}))
	huma.Register(grp, huma.Operation{
		OperationID: "list-evaluation-templates", Method: http.MethodGet, Path: "/evaluation-templates", Summary: "Formatos de la empresa",
		Middlewares: evaluators,
	}, authed(func(ctx context.Context, _ auth.Principal, _ *struct{}) (*evalTemplatesOutput, error) {
		list, err := svc.Templates(ctx)
		return &evalTemplatesOutput{Body: pageOf(list)}, err
	}))
	huma.Register(grp, huma.Operation{
		OperationID: "create-evaluation-template", Method: http.MethodPost, Path: "/evaluation-templates", Summary: "Nuevo formato",
		DefaultStatus: http.StatusCreated, Middlewares: manage, Errors: []int{http.StatusUnprocessableEntity},
	}, authed(func(ctx context.Context, p auth.Principal, in *struct {
		Body evaluations.EvaluationTemplateInput
	},
	) (*evalTemplateOutput, error) {
		out, err := svc.CreateTemplate(ctx, p.Actor(), in.Body)
		return &evalTemplateOutput{Body: out}, err
	}))
	huma.Register(grp, huma.Operation{
		OperationID: "update-evaluation-template", Method: http.MethodPut, Path: "/evaluation-templates/{template_id}", Summary: "Editar un formato",
		Description: "Lo reemplaza completo. Las evaluaciones hechas conservan el formato con que se hicieron.",
		Middlewares: manage, Errors: []int{http.StatusNotFound, http.StatusUnprocessableEntity},
	}, authed(func(ctx context.Context, p auth.Principal, in *struct {
		EvaluationTemplateParam
		Body evaluations.EvaluationTemplateInput
	},
	) (*evalTemplateOutput, error) {
		out, err := svc.UpdateTemplate(ctx, p.Actor(), in.TemplateID, in.Body)
		return &evalTemplateOutput{Body: out}, err
	}))
	huma.Register(grp, huma.Operation{
		OperationID: "delete-evaluation-template", Method: http.MethodDelete, Path: "/evaluation-templates/{template_id}", Summary: "Borrar un formato",
		Description: "Las evaluaciones hechas quedan.", DefaultStatus: http.StatusNoContent,
		Middlewares: manage, Errors: []int{http.StatusNotFound},
	}, authed(func(ctx context.Context, p auth.Principal, in *EvaluationTemplateParam) (*struct{}, error) {
		return noContent(svc.DeleteTemplate(ctx, p.Actor(), in.TemplateID))
	}))
}
