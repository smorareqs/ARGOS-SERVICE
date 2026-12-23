// Package branding describe la marca que una empresa pone sobre ARGOS: los
// cuatro colores de los que salen los demas tonos en la web y la app. Sin
// paleta, la empresa ve los colores de ARGOS.
package branding

import (
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/smorareqs/argos-service/internal/core/apperr"
)

// Contrastes minimos (WCAG 2.2): el color principal y el de los botones se
// usan como texto sobre blanco; el fondo lleva texto encima.
const (
	minText       = 4.5
	maxBackground = 1.35 // contraste con blanco: mas alto es un fondo oscuro
)

// Errores de la paleta.
var (
	ErrInvalidColor   = apperr.New(apperr.KindValidation, "Escribe el color como #RRGGBB, por ejemplo #12304E.")
	ErrTooLight       = apperr.New(apperr.KindValidation, "Ese color es muy claro para leerse sobre blanco. Elige uno más oscuro.")
	ErrDarkBackground = apperr.New(apperr.KindValidation, "El fondo debe ser un color claro para que se lea el texto.")
)

var hexColor = regexp.MustCompile(`^#[0-9A-F]{6}$`)

// Palette son los colores que elige la empresa, en #RRGGBB.
type Palette struct {
	Primary    string `json:"primary" maxLength:"7" doc:"Titulos, texto fuerte e iconos. Contraste de 4.5:1 o mas sobre blanco."`
	Accent     string `json:"accent" maxLength:"7" doc:"Detalles: indicadores, foco y graficos. No se usa para texto."`
	Action     string `json:"action" maxLength:"7" doc:"Boton principal (con texto blanco) y enlaces. Contraste de 4.5:1 o mas sobre blanco."`
	Background string `json:"background" maxLength:"7" doc:"Fondo de las pantallas: un tono claro."`
}

// Normalized valida la paleta y la devuelve en mayusculas. El error apunta al
// color que fallo, dentro de field (por ejemplo "body.brand").
func (p Palette) Normalized(field string) (Palette, error) {
	for _, c := range []struct {
		name  string
		value *string
		check func(contrast float64) *apperr.Error
	}{
		{"primary", &p.Primary, readable},
		{"accent", &p.Accent, func(float64) *apperr.Error { return nil }},
		{"action", &p.Action, readable},
		{"background", &p.Background, light},
	} {
		*c.value = strings.ToUpper(strings.TrimSpace(*c.value))
		if !hexColor.MatchString(*c.value) {
			return Palette{}, ErrInvalidColor.WithField(field + "." + c.name)
		}
		if err := c.check(contrastWithWhite(*c.value)); err != nil {
			return Palette{}, err.WithField(field + "." + c.name)
		}
	}
	return p, nil
}

func readable(contrast float64) *apperr.Error {
	if contrast < minText {
		return ErrTooLight
	}
	return nil
}

func light(contrast float64) *apperr.Error {
	if contrast > maxBackground {
		return ErrDarkBackground
	}
	return nil
}

// contrastWithWhite es la razon de contraste de WCAG entre hex y blanco.
func contrastWithWhite(hex string) float64 {
	luminance := 0.0
	for i, weight := range []float64{0.2126, 0.7152, 0.0722} {
		v, _ := strconv.ParseUint(hex[1+2*i:3+2*i], 16, 8)
		c := float64(v) / 255
		if c <= 0.04045 {
			c /= 12.92
		} else {
			c = math.Pow((c+0.055)/1.055, 2.4)
		}
		luminance += weight * c
	}
	return 1.05 / (luminance + 0.05)
}
