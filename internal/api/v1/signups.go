package v1

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/smorareqs/argos-service/internal/api"
	"github.com/smorareqs/argos-service/internal/modules/signups"
)

type (
	signupInput  struct{ Body signups.SignupRequest }
	signupOutput struct{ Body signups.SignupStarted }
	verifyInput  struct {
		ID   uuid.UUID `path:"id" format:"uuid"`
		Body signups.SignupVerification
	}
)

func registerSignups(v1 huma.API, svc *signups.Service) {
	huma.Register(v1, huma.Operation{
		OperationID: "start-signup", Method: http.MethodPost, Path: "/public/signups", Summary: "Crear cuenta: pedir el código",
		Description: "Desde la página pública, sin sesión. Guarda los datos y manda un código de 6 dígitos al correo (sirve 15 minutos y 5 intentos). " +
			"Para otro código se repite la llamada: la respuesta trae un id nuevo. La respuesta es la misma si el correo ya tiene cuenta; en ese caso el correo invita a iniciar sesión. " +
			"El correo sale en el idioma de Accept-Language.",
		Tags: []string{"publico"}, DefaultStatus: http.StatusCreated,
		Errors: []int{http.StatusUnprocessableEntity, http.StatusTooManyRequests},
	}, public(func(ctx context.Context, in *signupInput) (*signupOutput, error) {
		out, err := svc.Start(ctx, in.Body, api.ClientIP(ctx))
		return &signupOutput{Body: out}, err
	}))

	huma.Register(v1, huma.Operation{
		OperationID: "verify-signup", Method: http.MethodPost, Path: "/public/signups/{id}/verify", Summary: "Crear cuenta: confirmar el código",
		Description: "Con el código correcto crea la cuenta y la empresa con 15 días de prueba, y abre la sesión como administrador. Responde como el login. " +
			"404 si el código venció, ya se usó o tuvo demasiados intentos: hay que pedir otro.",
		Tags:   []string{"publico"},
		Errors: []int{http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity},
	}, public(func(ctx context.Context, in *verifyInput) (*sessionOutput, error) {
		out, err := svc.Verify(ctx, in.ID, in.Body, api.ClientIP(ctx))
		return &sessionOutput{Body: out}, err
	}))
}
