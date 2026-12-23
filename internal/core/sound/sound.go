// Package sound es el catalogo de sonidos de aviso de la app. Los archivos
// viven en la app (Android: res/raw/<clave>.wav; iOS: <clave>.wav en el
// bundle): agregar uno aqui exige publicar una version nueva de la app.
package sound

import (
	"slices"

	"github.com/smorareqs/argos-service/internal/core/apperr"
)

// Claves con tratamiento propio.
const (
	// Default es el sonido de ARGOS.
	Default = "argos"
	// System es el sonido de avisos del telefono.
	System = "system"
	// Silent no suena (el aviso igual aparece).
	Silent = "silent"
)

// All es el catalogo, en el orden en que se muestra.
var All = []string{Default, "brisa", "campana", "gota", System, Silent}

// ErrInvalid: la clave no esta en el catalogo.
var ErrInvalid = apperr.New(apperr.KindValidation, "Ese sonido no existe.")

// Valid indica si la clave esta en el catalogo.
func Valid(key string) bool { return slices.Contains(All, key) }

// Channel es el canal de avisos de Android. El sonido de un canal no se puede
// cambiar despues de creado: por eso hay uno por sonido (los crea la app).
// argos_default ya existia en las primeras versiones, con el del telefono.
func Channel(key string) string {
	if key == System {
		return "argos_default"
	}
	if !Valid(key) {
		key = Default
	}
	return "argos_" + key
}
