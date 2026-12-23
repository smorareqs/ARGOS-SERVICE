package evaluations

import (
	"context"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/modules/audit"
	"github.com/smorareqs/argos-service/internal/modules/authz"
)

// EvaluationTemplate es un formato de la empresa.
type EvaluationTemplate struct {
	ID               uuid.UUID            `db:"id" json:"id" format:"uuid"`
	Name             string               `db:"name" json:"name"`
	Description      *string              `db:"description" json:"description" nullable:"true"`
	CatalogKey       *string              `db:"catalog_key" json:"catalog_key" nullable:"true" doc:"Plantilla de ARGOS de la que salio; null = propia."`
	Definition       EvaluationDefinition `db:"definition" json:"definition"`
	EvaluationsCount int                  `db:"evaluations_count" json:"evaluations_count"`
	CreatedAt        time.Time            `db:"created_at" json:"created_at"`
	UpdatedAt        time.Time            `db:"updated_at" json:"updated_at"`
}

// EvaluationTemplateInput crea o reemplaza un formato.
type EvaluationTemplateInput struct {
	_           struct{}             `additionalProperties:"true"`
	Name        string               `json:"name" minLength:"1" maxLength:"128"`
	Description *string              `json:"description,omitempty" maxLength:"500" nullable:"true"`
	Definition  EvaluationDefinition `json:"definition"`
}

const selectTemplate = `
	SELECT t.id, t.name, t.description, t.catalog_key, t.definition, t.created_at, t.updated_at,
	       (SELECT count(*) FROM evaluations e WHERE e.template_id = t.id)::int AS evaluations_count
	FROM evaluation_templates t`

// Catalog lista las plantillas de ARGOS y marca las que la empresa ya copio.
func (s *Service) Catalog(ctx context.Context) ([]EvaluationCatalogTemplate, error) {
	list, err := loadCatalog()
	if err != nil {
		return nil, err
	}
	return database.InTxValue(ctx, s.db, func(q database.Querier) ([]EvaluationCatalogTemplate, error) {
		rows, err := q.Query(ctx, `SELECT DISTINCT catalog_key FROM evaluation_templates WHERE catalog_key IS NOT NULL`)
		if err != nil {
			return nil, err
		}
		keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, err
		}
		adopted := map[string]bool{}
		for _, k := range keys {
			adopted[k] = true
		}
		out := make([]EvaluationCatalogTemplate, len(list))
		for i, t := range list {
			t.Adopted = adopted[t.Key]
			out[i] = t
		}
		return out, nil
	})
}

// Adopt copia una plantilla de ARGOS a los formatos de la empresa. Si el nombre
// ya existe, agrega un numero.
func (s *Service) Adopt(ctx context.Context, actor authz.Actor, key string) (EvaluationTemplate, error) {
	list, err := loadCatalog()
	if err != nil {
		return EvaluationTemplate{}, err
	}
	for _, t := range list {
		if t.Key == key {
			return database.InTxValue(ctx, s.db, func(q database.Querier) (EvaluationTemplate, error) {
				name := t.Name
				for n := 2; ; n++ {
					taken, err := nameTaken(ctx, q, name, nil)
					if err != nil {
						return EvaluationTemplate{}, err
					}
					if !taken {
						break
					}
					name = fmt.Sprintf("%s (%d)", t.Name, n)
				}
				return insertTemplate(ctx, q, actor, name, &t.Description, &t.Key, t.Definition)
			})
		}
	}
	return EvaluationTemplate{}, ErrCatalogNotFound
}

// Templates lista los formatos de la empresa.
func (s *Service) Templates(ctx context.Context) ([]EvaluationTemplate, error) {
	return database.InTxValue(ctx, s.db, func(q database.Querier) ([]EvaluationTemplate, error) {
		rows, err := q.Query(ctx, selectTemplate+` ORDER BY lower(t.name)`)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowToStructByName[EvaluationTemplate])
	})
}

// CreateTemplate da de alta un formato propio.
func (s *Service) CreateTemplate(ctx context.Context, actor authz.Actor, in EvaluationTemplateInput) (EvaluationTemplate, error) {
	name, def, err := in.clean()
	if err != nil {
		return EvaluationTemplate{}, err
	}
	return database.InTxValue(ctx, s.db, func(q database.Querier) (EvaluationTemplate, error) {
		if err := uniqueName(ctx, q, name, nil); err != nil {
			return EvaluationTemplate{}, err
		}
		return insertTemplate(ctx, q, actor, name, in.Description, nil, def)
	})
}

// UpdateTemplate reemplaza un formato. Las evaluaciones hechas conservan el
// que usaron.
func (s *Service) UpdateTemplate(ctx context.Context, actor authz.Actor, id uuid.UUID, in EvaluationTemplateInput) (EvaluationTemplate, error) {
	name, def, err := in.clean()
	if err != nil {
		return EvaluationTemplate{}, err
	}
	return database.InTxValue(ctx, s.db, func(q database.Querier) (EvaluationTemplate, error) {
		cur, err := templateByID(ctx, q, id)
		if err != nil {
			return EvaluationTemplate{}, err
		}
		if err := uniqueName(ctx, q, name, &id); err != nil {
			return EvaluationTemplate{}, err
		}
		if _, err := q.Exec(ctx, `
			UPDATE evaluation_templates SET name = $2, description = $3, definition = $4, updated_at = now() WHERE id = $1`,
			id, name, cleanText(in.Description), def); err != nil {
			return EvaluationTemplate{}, err
		}
		t, err := templateByID(ctx, q, id)
		if err != nil {
			return EvaluationTemplate{}, err
		}
		return t, audit.Record(ctx, q, audit.Entry{
			Actor: &actor.UserID, Action: "evaluation_template.updated", Entity: "evaluation_template", EntityID: &id,
			Before: templateSnapshot(cur), After: templateSnapshot(t),
		})
	})
}

// DeleteTemplate borra un formato; las evaluaciones hechas con el quedan.
func (s *Service) DeleteTemplate(ctx context.Context, actor authz.Actor, id uuid.UUID) error {
	return s.db.InTx(ctx, func(q database.Querier) error {
		cur, err := templateByID(ctx, q, id)
		if err != nil {
			return err
		}
		if _, err := q.Exec(ctx, `DELETE FROM evaluation_templates WHERE id = $1`, id); err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Entry{
			Actor: &actor.UserID, Action: "evaluation_template.deleted", Entity: "evaluation_template", EntityID: &id,
			Before: templateSnapshot(cur),
		})
	})
}

func (in EvaluationTemplateInput) clean() (string, EvaluationDefinition, error) {
	name := oneLine(in.Name)
	if n := utf8.RuneCountInString(name); n < 2 || n > 128 {
		return "", EvaluationDefinition{}, ErrTemplateName.WithField("body.name")
	}
	def, err := in.Definition.normalize("body.definition")
	return name, def, err
}

func insertTemplate(ctx context.Context, q database.Querier, actor authz.Actor, name string, description, key *string, def EvaluationDefinition) (EvaluationTemplate, error) {
	var id uuid.UUID
	if err := q.QueryRow(ctx, `
		INSERT INTO evaluation_templates (name, description, catalog_key, definition, created_by)
		VALUES ($1, $2, $3, $4, $5) RETURNING id`,
		name, cleanText(description), key, def, actor.UserID).Scan(&id); err != nil {
		return EvaluationTemplate{}, err
	}
	t, err := templateByID(ctx, q, id)
	if err != nil {
		return EvaluationTemplate{}, err
	}
	return t, audit.Record(ctx, q, audit.Entry{
		Actor: &actor.UserID, Action: "evaluation_template.created", Entity: "evaluation_template", EntityID: &id,
		After: templateSnapshot(t),
	})
}

func templateByID(ctx context.Context, q database.Querier, id uuid.UUID) (EvaluationTemplate, error) {
	rows, err := q.Query(ctx, selectTemplate+` WHERE t.id = $1`, id)
	if err != nil {
		return EvaluationTemplate{}, err
	}
	t, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[EvaluationTemplate])
	if errors.Is(err, pgx.ErrNoRows) {
		return EvaluationTemplate{}, ErrTemplateNotFound
	}
	return t, err
}

func nameTaken(ctx context.Context, q database.Querier, name string, except *uuid.UUID) (bool, error) {
	var taken bool
	err := q.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM evaluation_templates WHERE lower(name) = lower($1) AND ($2::uuid IS NULL OR id <> $2))`,
		name, except).Scan(&taken)
	return taken, err
}

func uniqueName(ctx context.Context, q database.Querier, name string, except *uuid.UUID) error {
	taken, err := nameTaken(ctx, q, name, except)
	if err == nil && taken {
		return ErrTemplateTaken.WithField("body.name")
	}
	return err
}

func templateSnapshot(t EvaluationTemplate) map[string]any {
	items, ratings := t.Definition.itemCount()
	return map[string]any{
		"name": t.Name, "items": items, "ratings": ratings, "share_with_employee": t.Definition.ShareWithEmployee,
	}
}
