package v1

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/smorareqs/argos-service/internal/api"
	"github.com/smorareqs/argos-service/internal/core/apperr"
	"github.com/smorareqs/argos-service/internal/core/i18n"
	"github.com/smorareqs/argos-service/internal/modules/auth"
	"github.com/smorareqs/argos-service/internal/modules/feedback"
)

var errTenantFilter = apperr.New(apperr.KindValidation, "El filtro de empresa no es válido.").WithField("query.tenant_id")

type createFeedbackInput struct{ Body feedback.Create }

type createFeedbackOutput struct{ Body feedback.Created }

type listFeedbackInput struct {
	Status   string `query:"status" enum:"new,reviewing,done,dismissed" doc:"Vacío = todas."`
	TenantID string `query:"tenant_id" doc:"Filtra por empresa (uuid)."`
	Cursor   string `query:"cursor"`
	Limit    int    `query:"limit" default:"50" minimum:"1" maximum:"200"`
}

type listFeedbackOutput struct{ Body feedback.List }

type feedbackPath struct {
	ID uuid.UUID `path:"feedback_id" format:"uuid"`
}

type feedbackDetailOutput struct{ Body feedback.Detail }

type updateFeedbackInput struct {
	ID   uuid.UUID `path:"feedback_id" format:"uuid"`
	Body feedback.Update
}

type feedbackOutput struct{ Body feedback.Read }

func registerFeedback(v1 huma.API, svc *feedback.Service, guard *api.Guard) {
	huma.Register(v1, huma.Operation{
		OperationID: "create-feedback", Method: http.MethodPost, Path: "/feedback", DefaultStatus: http.StatusCreated,
		Summary: "Mandar una sugerencia a ARGOS",
		Description: "Cualquier persona de una empresa con `tenant.feedback_enabled` (`GET /auth/me`). La persona solo escribe título y " +
			"descripción; el cliente agrega la ruta, lo último que pasó y una captura (`module: feedback`, `kind: screenshot`). El servidor " +
			"suma las peticiones con error que le vio en los últimos 15 minutos. Una empresa en solo lectura también puede mandarlas " +
			"(sin captura). Máximo 20 por hora por persona.",
		Tags: []string{"sugerencias"}, Security: api.Secured, Middlewares: guard.RequireTenant(),
		Errors: []int{http.StatusForbidden, http.StatusUnprocessableEntity, http.StatusTooManyRequests},
	}, authed(func(ctx context.Context, p auth.Principal, in *createFeedbackInput) (*createFeedbackOutput, error) {
		out, err := svc.Create(ctx, feedback.Sender{
			UserID: p.User.ID, Language: string(i18n.From(ctx)), Membership: *p.Membership,
		}, in.Body)
		return &createFeedbackOutput{Body: out}, err
	}))

	grp := huma.NewGroup(v1, "/platform/feedback")
	grp.UseMiddleware(guard.RequirePlatformAdmin()...)
	grp.UseSimpleModifier(func(op *huma.Operation) {
		op.Tags = []string{"plataforma"}
		op.Security = api.Secured
	})

	huma.Register(grp, huma.Operation{
		OperationID: "list-feedback", Method: http.MethodGet, Path: "", Summary: "Sugerencias de las empresas",
		Description: "De la más nueva a la más vieja, con cuántas hay en cada estado.",
		Errors:      []int{http.StatusUnprocessableEntity},
	}, public(func(ctx context.Context, in *listFeedbackInput) (*listFeedbackOutput, error) {
		f := feedback.Filter{Status: feedback.Status(in.Status), Cursor: in.Cursor, Limit: in.Limit}
		if in.TenantID != "" {
			id, err := uuid.Parse(in.TenantID)
			if err != nil {
				return nil, errTenantFilter
			}
			f.TenantID = &id
		}
		out, err := svc.List(ctx, f)
		return &listFeedbackOutput{Body: out}, err
	}))

	huma.Register(grp, huma.Operation{
		OperationID: "get-feedback", Method: http.MethodGet, Path: "/{feedback_id}", Summary: "Sugerencia con sus registros y su captura",
		Errors: []int{http.StatusNotFound},
	}, public(func(ctx context.Context, in *feedbackPath) (*feedbackDetailOutput, error) {
		out, err := svc.Get(ctx, in.ID)
		return &feedbackDetailOutput{Body: out}, err
	}))

	huma.Register(grp, huma.Operation{
		OperationID: "update-feedback", Method: http.MethodPatch, Path: "/{feedback_id}", Summary: "Cambiar en qué va una sugerencia",
		Errors: []int{http.StatusNotFound, http.StatusUnprocessableEntity},
	}, authed(func(ctx context.Context, p auth.Principal, in *updateFeedbackInput) (*feedbackOutput, error) {
		out, err := svc.SetStatus(ctx, p.User.ID, in.ID, in.Body.Status)
		return &feedbackOutput{Body: out}, err
	}))
}
