package evaluations

import (
	"embed"
	"encoding/json"
	"fmt"
	"sync"
)

// Plantillas de ARGOS: formatos listos que cualquier empresa copia y adapta.
// Los cuatro primeros salen de los que un cliente usaba en papel
// (2026-12-22), sin su nombre ni referencias a una plataforma. Para sumar uno,
// basta un archivo mas en catalog/ (el numero da el orden).

//go:embed catalog/*.json
var catalogFS embed.FS

// EvaluationCatalogTemplate es una plantilla de ARGOS.
type EvaluationCatalogTemplate struct {
	Key         string               `json:"key"`
	Name        string               `json:"name"`
	Description string               `json:"description"`
	Definition  EvaluationDefinition `json:"definition"`
	Adopted     bool                 `json:"adopted" doc:"La empresa ya tiene un formato que salio de esta plantilla."`
}

var loadCatalog = sync.OnceValues(func() ([]EvaluationCatalogTemplate, error) {
	files, err := catalogFS.ReadDir("catalog")
	if err != nil {
		return nil, err
	}
	out := make([]EvaluationCatalogTemplate, 0, len(files))
	for _, f := range files {
		raw, err := catalogFS.ReadFile("catalog/" + f.Name())
		if err != nil {
			return nil, err
		}
		var t EvaluationCatalogTemplate
		if err := json.Unmarshal(raw, &t); err != nil {
			return nil, fmt.Errorf("plantilla %s: %w", f.Name(), err)
		}
		if t.Definition, err = t.Definition.normalize("definition"); err != nil {
			return nil, fmt.Errorf("plantilla %s: %w", f.Name(), err)
		}
		out = append(out, t)
	}
	return out, nil
})
