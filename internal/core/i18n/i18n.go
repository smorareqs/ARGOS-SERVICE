// Package i18n traduce al idioma de quien lee los textos que escribe el
// servidor: errores, avisos, alertas, estados y correos.
//
// El codigo y la base de datos siguen en espanol: se traduce al salir, asi un
// mismo aviso se lee en el idioma de cada persona y lo ya guardado tambien se
// traduce. La clave es la frase en espanol; si falta la traduccion se ve la
// frase en espanol. Lo que escriben las personas nunca se traduce.
package i18n

import (
	"context"
	"net/http"
	"strconv"
	"strings"
)

// Lang es un idioma de ARGOS (codigo ISO 639-1).
type Lang string

// Idiomas disponibles. Agregar uno es agregar su diccionario en dicts.
const (
	Spanish Lang = "es"
	English Lang = "en"
	French  Lang = "fr"
)

// Default es el idioma de quien no ha elegido uno.
const Default = Spanish

var dicts = map[Lang]*dictionary{
	English: newDictionary(en, enAuto, englishDates, nil),
	French:  newDictionary(fr, frAuto, frenchDates, frenchJoin),
}

// Valid dice si s es un idioma disponible.
func Valid(s string) bool {
	_, ok := dicts[Lang(s)]
	return ok || Lang(s) == Default
}

// OrDefault es el idioma guardado en la cuenta, o el de siempre si no hay.
func OrDefault(saved *string) Lang {
	if saved != nil && Valid(*saved) {
		return Lang(*saved)
	}
	return Default
}

// FromHeader elige el idioma de una cabecera Accept-Language ("en-GB,en;q=0.8").
// Sin cabecera, o sin un idioma disponible, es el de siempre.
func FromHeader(header string) Lang {
	best, bestQ := Default, 0.0
	for _, part := range strings.Split(header, ",") {
		tag, params, _ := strings.Cut(part, ";")
		base, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(tag)), "-")
		if !Valid(base) {
			continue
		}
		q := 1.0
		if v, ok := strings.CutPrefix(strings.TrimSpace(params), "q="); ok {
			parsed, err := strconv.ParseFloat(v, 64)
			if err != nil {
				continue
			}
			q = parsed
		}
		if q > bestQ {
			best, bestQ = Lang(base), q
		}
	}
	return best
}

type ctxKey struct{}

// With devuelve ctx con el idioma de quien lee.
func With(ctx context.Context, l Lang) context.Context {
	return context.WithValue(ctx, ctxKey{}, l)
}

// From es el idioma de la peticion (Default fuera de una).
func From(ctx context.Context) Lang {
	if l, ok := ctx.Value(ctxKey{}).(Lang); ok {
		return l
	}
	return Default
}

// Middleware pone en el contexto el idioma de Accept-Language.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if l := FromHeader(r.Header.Get("Accept-Language")); l != Default {
			r = r.WithContext(With(r.Context(), l))
		}
		next.ServeHTTP(w, r)
	})
}

// Text traduce un texto escrito por el servidor.
func Text(l Lang, s string) string {
	if d := dicts[l]; d != nil && s != "" {
		return d.text(s)
	}
	return s
}

// Keep sirve al guardar un campo que se lee traducido: si lo enviado es shown,
// la traduccion que vio quien edita, devuelve stored. Asi, quien cambia en
// ingles otra cosa del mismo formulario no toca el texto de los demas.
func Keep(stored, shown string, sent *string) *string {
	if sent != nil && strings.TrimSpace(*sent) == shown {
		return &stored
	}
	return sent
}

// Auto traduce un campo que tambien escriben las personas: solo cambia los
// textos automaticos conocidos (enAuto).
func Auto(l Lang, s string) string {
	if d := dicts[l]; d != nil && s != "" {
		if t, ok := d.auto.lookup(d, s); ok {
			return t
		}
	}
	return s
}
