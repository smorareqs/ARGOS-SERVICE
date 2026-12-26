package v1

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/smorareqs/argos-service/internal/modules/demorequests"
)

type demoRequestInput struct{ Body demorequests.Request }

func registerDemoRequests(v1 huma.API, svc *demorequests.Service) {
	huma.Register(v1, huma.Operation{
		OperationID: "request-demo", Method: http.MethodPost, Path: "/public/demo-requests", Summary: "Solicitar una demo",
		Description: "Desde la página pública, sin sesión. Avisa por correo a quienes administran ARGOS y queda en la bitácora de plataforma. " +
			"Repetir el mismo correo el mismo día se acepta sin avisar otra vez.",
		Tags: []string{"publico"}, DefaultStatus: http.StatusNoContent,
		Errors: []int{http.StatusUnprocessableEntity, http.StatusTooManyRequests},
	}, func(ctx context.Context, in *demoRequestInput) (*struct{}, error) {
		if err := svc.Create(ctx, in.Body); err != nil {
			return nil, httpError(ctx, err)
		}
		return nil, nil
	})
}
