package api

import (
	"strings"
	"testing"

	"github.com/smorareqs/argos-service/internal/core/i18n"
)

func TestValidationMessage(t *testing.T) {
	for in, want := range map[string]string{
		"validation failed":                   "Revisa los datos: hay algo que corregir.",
		"expected length >= 1":                "Completa este dato.",
		"expected length >= 10":               "Escribe al menos 10 caracteres.",
		"expected length <= 80":               "Es muy largo: máximo 80 caracteres.",
		"expected array length >= 1":          "Completa este dato.",
		"expected number >= 0":                "Debe ser 0 o más.",
		"expected number > 0.5":               "Debe ser mayor que 0.5.",
		"expected integer":                    "Escribe un número.",
		"expected string to be RFC 3339 date": "La fecha o la hora no es válida.",
		"expected string to be RFC 5322 email: mail: missing '@' or angle-addr": "Escribe un correo válido.",
		"expected required property name to be present":                         "Completa este dato.",
		`expected value to be one of "a, b"`:                                    "Este dato no es válido.",
		"La propiedad no existe.":                                               "La propiedad no existe.",
	} {
		if got := validationMessage(in); got != want {
			t.Errorf("%q: %q, se esperaba %q", in, got, want)
		}
	}
}

// Todas las frases de validacion estan en los demas idiomas.
func TestValidationIsTranslated(t *testing.T) {
	for _, v := range validationText {
		s := strings.ReplaceAll(v.text, "$1", "5")
		for _, l := range []i18n.Lang{i18n.English, i18n.French} {
			if i18n.Text(l, s) == s {
				t.Errorf("falta traducir a %q: %q", l, s)
			}
		}
	}
}
