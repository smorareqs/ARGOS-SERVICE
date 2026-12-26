package api

import (
	"regexp"
	"strings"

	"github.com/danielgtaylor/huma/v2"
)

// validationText pasa a una frase de ARGOS lo que huma dice en ingles cuando un
// dato no cumple el esquema ("expected length >= 1"). Va en el orden en que se
// prueba; los huecos se llenan con lo que capturo la expresion.
var validationText = []struct {
	re   *regexp.Regexp
	text string
}{
	{regexp.MustCompile(`^validation failed$`), "Revisa los datos: hay algo que corregir."},
	{regexp.MustCompile(`^request body is required$`), "Faltan los datos."},
	{regexp.MustCompile(`^request body is too large`), "Los datos pesan demasiado."},
	{regexp.MustCompile(`^expected (?:length|array length) >= 1$|^expected required property .* to be present$|^required \w+ parameter is missing$`), "Completa este dato."},
	{regexp.MustCompile(`^expected length >= (\d+)$`), "Escribe al menos $1 caracteres."},
	{regexp.MustCompile(`^expected length <= (\d+)$`), "Es muy largo: máximo $1 caracteres."},
	{regexp.MustCompile(`^expected array length >= (\d+)$`), "Elige al menos $1."},
	{regexp.MustCompile(`^expected array length <= (\d+)$`), "Son demasiados: máximo $1."},
	{regexp.MustCompile(`^expected number >= (\S+)$`), "Debe ser $1 o más."},
	{regexp.MustCompile(`^expected number > (\S+)$`), "Debe ser mayor que $1."},
	{regexp.MustCompile(`^expected number <= (\S+)$`), "Debe ser $1 o menos."},
	{regexp.MustCompile(`^expected number < (\S+)$`), "Debe ser menor que $1."},
	{regexp.MustCompile(`^expected (?:number|integer)$|^invalid (?:integer|float|floating value)$`), "Escribe un número."},
	{regexp.MustCompile(`^expected string to be RFC \d+ (?:date|time|date-time)$|^invalid date/time for format`), "La fecha o la hora no es válida."},
	{regexp.MustCompile(`^expected string to be RFC 5322 email`), "Escribe un correo válido."},
	{regexp.MustCompile(`^expected string to be RFC 3986`), "Escribe una dirección web válida."},
	{regexp.MustCompile(`^expected array items to be unique$`), "Hay datos repetidos."},
	{regexp.MustCompile(`^expected |^unexpected property$|^invalid (?:boolean|value|url)`), "Este dato no es válido."},
}

// humanize deja en espanol los mensajes de validacion de huma. Los de ARGOS ya
// lo estan y no se tocan.
func humanize(model *huma.ErrorModel) {
	model.Detail = validationMessage(model.Detail)
	for _, d := range model.Errors {
		d.Message = validationMessage(d.Message)
	}
}

func validationMessage(s string) string {
	for _, v := range validationText {
		if m := v.re.FindStringSubmatch(s); m != nil {
			if len(m) > 1 {
				return strings.ReplaceAll(v.text, "$1", m[1])
			}
			return v.text
		}
	}
	return s
}
