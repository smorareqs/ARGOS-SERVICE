package api

import (
	"errors"

	"github.com/danielgtaylor/huma/v2"

	"github.com/smorareqs/argos-service/internal/core/i18n"
)

// Translate es el transformador de respuestas que pone en el idioma de
// Accept-Language los textos del servidor: el mensaje de los errores y los
// campos con la etiqueta i18n. Es el unico punto donde se traduce la API.
func Translate(ctx huma.Context, _ string, v any) (any, error) {
	l := i18n.From(ctx.Context())
	if l == i18n.Default {
		return v, nil
	}
	if err, ok := v.(error); ok {
		// Cada error se construye para su peticion: se puede cambiar.
		var model *huma.ErrorModel
		if errors.As(err, &model) {
			model.Detail = i18n.Text(l, model.Detail)
			for _, d := range model.Errors {
				d.Message = i18n.Text(l, d.Message)
			}
		}
		return v, nil
	}
	return i18n.Value(l, v), nil
}
