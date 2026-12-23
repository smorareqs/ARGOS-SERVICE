// Package evaluations lleva las evaluaciones del personal (fase07.md §4.8,
// parte de Persona A): formatos por empresa (propios o copiados de las
// plantillas de ARGOS), quien evalua a quien segun su area, el puntaje con su
// nivel y el acuse del colaborador. Nunca toca la nomina ni las metricas.
package evaluations

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/smorareqs/argos-service/internal/core/apperr"
	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/core/events"
	"github.com/smorareqs/argos-service/internal/core/paging"
	"github.com/smorareqs/argos-service/internal/modules/audit"
	"github.com/smorareqs/argos-service/internal/modules/authz"
	"github.com/smorareqs/argos-service/internal/modules/employees"
)

// Eventos (B manda el push y lo muestra en la app). Data es EvaluationEvent.
const (
	// EventShared: una evaluacion que el colaborador puede ver. Va al colaborador.
	EventShared = "evaluation.shared"
	// EventAcknowledged: el colaborador dio su acuse. Va a quien evaluo.
	EventAcknowledged = "evaluation.acknowledged"
)

// EvaluationEvent es el Data de los eventos evaluation.*.
type EvaluationEvent struct {
	Evaluation       EvaluationSummary
	RecipientUserIDs []uuid.UUID
}

// Errores del modulo.
var (
	ErrNotFound         = apperr.New(apperr.KindNotFound, "La evaluación no existe.")
	ErrTemplateNotFound = apperr.New(apperr.KindNotFound, "El formato no existe.")
	ErrCatalogNotFound  = apperr.New(apperr.KindNotFound, "Esa plantilla de ARGOS no existe.")
	ErrTemplateName     = apperr.New(apperr.KindValidation, "El nombre debe tener entre 2 y 128 caracteres.")
	ErrTemplateTaken    = apperr.New(apperr.KindValidation, "Ya hay un formato con ese nombre.")
	ErrScale            = apperr.New(apperr.KindValidation, "La escala necesita al menos dos valores distintos.")
	ErrSectionTitle     = apperr.New(apperr.KindValidation, "Ponle nombre a la sección.")
	ErrSectionEmpty     = apperr.New(apperr.KindValidation, "La sección no tiene puntos.")
	ErrItemLabel        = apperr.New(apperr.KindValidation, "Escribe qué se evalúa en este punto.")
	ErrItemType         = apperr.New(apperr.KindValidation, "Ese tipo de punto no existe.")
	ErrRubric           = apperr.New(apperr.KindValidation, "Describe cada valor de la escala.")
	ErrRubricLong       = apperr.New(apperr.KindValidation, "Cada descripción tiene hasta 400 caracteres.")
	ErrOptions          = apperr.New(apperr.KindValidation, "Pon al menos dos opciones distintas, de hasta 80 caracteres.")
	ErrNumberRange      = apperr.New(apperr.KindValidation, "La nota más alta debe ser mayor que la más baja.")
	ErrNoRatings        = apperr.New(apperr.KindValidation, "Agrega al menos un punto que se califique con la escala.")
	ErrBandLabel        = apperr.New(apperr.KindValidation, "Ponle nombre a cada nivel del resultado.")
	ErrBandRepeated     = apperr.New(apperr.KindValidation, "Dos niveles empiezan en el mismo porcentaje.")
	ErrBandFloor        = apperr.New(apperr.KindValidation, "El nivel más bajo debe empezar en 0 %.")
	ErrMissingAnswer    = apperr.New(apperr.KindValidation, "Falta una respuesta.")
	ErrInvalidAnswer    = apperr.New(apperr.KindValidation, "Una respuesta no es válida.")
	ErrUnknownItem      = apperr.New(apperr.KindValidation, "Una respuesta no corresponde a este formato.")
	ErrNothingRated     = apperr.New(apperr.KindValidation, "Califica al menos un punto.")
	ErrEmployee         = apperr.New(apperr.KindValidation, "Elige a un colaborador activo de tu área.")
	ErrSelf             = apperr.New(apperr.KindValidation, "No puedes evaluarte a ti.")
	ErrDate             = apperr.New(apperr.KindValidation, "La fecha no es válida o es futura.")
	ErrProperty         = apperr.New(apperr.KindValidation, "Esa propiedad no existe.")
	ErrNoProperty       = apperr.New(apperr.KindValidation, "Este formato no pide propiedad.")
	ErrNotEditor        = apperr.New(apperr.KindPermissionDenied, "Solo quien la hizo o RR. HH. puede cambiarla.")
	ErrLocked           = apperr.New(apperr.KindAlreadyExists, "El colaborador ya dio su acuse: la evaluación no se puede cambiar.")
	ErrAcknowledged     = apperr.New(apperr.KindAlreadyExists, "Ya diste acuse de esta evaluación.")
)

// EvaluationSummary es una evaluacion en una lista (sin el formato ni las respuestas).
type EvaluationSummary struct {
	ID                  uuid.UUID     `db:"id" json:"id" format:"uuid"`
	TemplateID          *uuid.UUID    `db:"template_id" json:"template_id" format:"uuid" nullable:"true" doc:"null = el formato se borro."`
	TemplateName        string        `db:"template_name" json:"template_name"`
	EmployeeID          uuid.UUID     `db:"employee_id" json:"employee_id" format:"uuid"`
	UserID              uuid.UUID     `db:"user_id" json:"user_id" format:"uuid"`
	EmployeeName        string        `db:"employee_name" json:"employee_name"`
	Position            string        `db:"position" json:"position"`
	Area                string        `db:"area" json:"area" enum:"housekeeping,maintenance,front_desk,security,admin,other"`
	EvaluatorID         *uuid.UUID    `db:"evaluator_id" json:"evaluator_id" format:"uuid" nullable:"true"`
	EvaluatorName       *string       `db:"evaluator_name" json:"evaluator_name" nullable:"true"`
	PropertyID          *uuid.UUID    `db:"property_id" json:"property_id" format:"uuid" nullable:"true"`
	PropertyCode        *string       `db:"property_code" json:"property_code" nullable:"true"`
	PropertyName        *string       `db:"property_name" json:"property_name" nullable:"true"`
	EvaluatedOn         string        `db:"evaluated_on" json:"evaluated_on" format:"date"`
	Score               int           `db:"score" json:"score"`
	MaxScore            int           `db:"max_score" json:"max_score"`
	Percent             int           `db:"-" json:"percent"`
	ResultLabel         *string       `db:"result_label" json:"result_label" nullable:"true" doc:"null = el formato no tiene niveles."`
	ResultTone          *string       `db:"result_tone" json:"result_tone" nullable:"true" enum:"success,warning,danger"`
	Shared              bool          `db:"shared" json:"shared" doc:"El colaborador la ve y da su acuse."`
	AcknowledgedAt      *time.Time    `db:"acknowledged_at" json:"acknowledged_at" nullable:"true"`
	AcknowledgementNote *string       `db:"acknowledgement_note" json:"acknowledgement_note" nullable:"true"`
	CreatedAt           time.Time     `db:"created_at" json:"created_at"`
	UpdatedAt           time.Time     `db:"updated_at" json:"updated_at"`
	Can                 EvaluationCan `db:"-" json:"can"`
}

// EvaluationCan dice que puede hacer quien la pide.
type EvaluationCan struct {
	Edit        bool `json:"edit" doc:"Cambiarla o borrarla."`
	Acknowledge bool `json:"acknowledge" doc:"Es suya y falta su acuse."`
}

// Evaluation es una evaluacion completa.
type Evaluation struct {
	EvaluationSummary
	Definition EvaluationDefinition `db:"definition" json:"definition" doc:"El formato tal como estaba al evaluar."`
	Answers    []EvaluationAnswer   `db:"answers" json:"answers"`
}

// EvaluationCreate registra una evaluacion.
type EvaluationCreate struct {
	_          struct{}  `additionalProperties:"true"`
	TemplateID uuid.UUID `json:"template_id" format:"uuid"`
	EmployeeID uuid.UUID `json:"employee_id" format:"uuid"`
	EvaluationContent
}

// EvaluationContent es lo que se puede cambiar despues.
type EvaluationContent struct {
	EvaluatedOn string             `json:"evaluated_on" format:"date"`
	PropertyID  *uuid.UUID         `json:"property_id,omitempty" format:"uuid" nullable:"true" doc:"Solo si el formato la pide (asks_property)."`
	Answers     []EvaluationAnswer `json:"answers" maxItems:"400"`
}

// EvaluationUpdate cambia una evaluacion sin acuse. Se califica con su propio formato.
type EvaluationUpdate struct {
	_ struct{} `additionalProperties:"true"`
	EvaluationContent
}

// EvaluationAcknowledge es el acuse del colaborador.
type EvaluationAcknowledge struct {
	_    struct{} `additionalProperties:"true"`
	Note *string  `json:"note,omitempty" maxLength:"2000" nullable:"true" doc:"Su comentario, si quiere dejarlo."`
}

// Filter filtra la lista.
type Filter struct {
	EmployeeID *uuid.UUID
	TemplateID *uuid.UUID
	Mine       bool
	Pending    bool
	Cursor     string
	Limit      int
}

// EvaluationPerson es alguien a quien el actor puede evaluar.
type EvaluationPerson struct {
	EmployeeID    uuid.UUID `db:"employee_id" json:"employee_id" format:"uuid"`
	UserID        uuid.UUID `db:"user_id" json:"user_id" format:"uuid"`
	FullName      string    `db:"full_name" json:"full_name"`
	Position      string    `db:"position" json:"position"`
	Area          string    `db:"area" json:"area" enum:"housekeeping,maintenance,front_desk,security,admin,other"`
	LastEvaluated *string   `db:"last_evaluated" json:"last_evaluated" format:"date" nullable:"true" doc:"Fecha de su ultima evaluacion."`
}

// Service contiene los casos de uso.
type Service struct {
	db  *database.DB
	bus *events.Bus
	log *slog.Logger
	now func() time.Time
}

// NewService crea el servicio.
func NewService(db *database.DB, bus *events.Bus, log *slog.Logger) *Service {
	return &Service{db: db, bus: bus, log: log, now: time.Now}
}

// --- Alcance -----------------------------------------------------------------------

// scope es lo que el actor ve y evalua.
type scope struct {
	actor authz.Actor
	all   bool     // hr.evaluations.manage
	areas []string // hr.evaluations.team: la suya, o todas si es de administracion
}

func scopeOf(ctx context.Context, q database.Querier, actor authz.Actor) (scope, error) {
	sc := scope{actor: actor, all: actor.Permissions[authz.HREvaluationsManage], areas: []string{}}
	if sc.all || !actor.Permissions[authz.HREvaluationsTeam] {
		return sc, nil
	}
	var area string
	err := q.QueryRow(ctx, `SELECT area FROM employees WHERE user_id = $1`, actor.UserID).Scan(&area)
	if errors.Is(err, pgx.ErrNoRows) {
		return sc, nil
	}
	if err != nil {
		return sc, err
	}
	sc.areas = employees.TeamAreas(area)
	return sc, nil
}

// sees: la propia solo si se compartio, aunque su rol vea las de otros.
func (sc scope) sees(e EvaluationSummary) bool {
	if e.UserID == sc.actor.UserID {
		return e.Shared
	}
	return sc.all || slices.Contains(sc.areas, e.Area) || sc.wrote(e)
}

func (sc scope) wrote(e EvaluationSummary) bool {
	return e.EvaluatorID != nil && *e.EvaluatorID == sc.actor.UserID
}

func (sc scope) finish(e *EvaluationSummary) {
	e.Percent = int(math.Round(float64(e.Score) * 100 / float64(e.MaxScore)))
	mine := e.UserID == sc.actor.UserID
	e.Can = EvaluationCan{
		Edit:        !mine && e.AcknowledgedAt == nil && (sc.all || sc.wrote(*e)),
		Acknowledge: mine && e.Shared && e.AcknowledgedAt == nil,
	}
}

// --- Lectura -----------------------------------------------------------------------

const summaryColumns = `
	e.id, e.template_id, e.template_name, e.employee_id, em.user_id, u.full_name AS employee_name, em.position, em.area,
	e.evaluator_id, ev.full_name AS evaluator_name, e.property_id, p.code AS property_code, p.name AS property_name,
	to_char(e.evaluated_on, 'YYYY-MM-DD') AS evaluated_on, e.score, e.max_score, e.result_label, e.result_tone, e.shared,
	e.acknowledged_at, e.acknowledgement_note, e.created_at, e.updated_at`

const fromEvaluations = `
	FROM evaluations e
	JOIN employees em ON em.id = e.employee_id
	JOIN shared.users u ON u.id = em.user_id
	LEFT JOIN shared.users ev ON ev.id = e.evaluator_id
	LEFT JOIN properties p ON p.id = e.property_id`

// List lista las evaluaciones que el actor ve, la mas reciente primero.
func (s *Service) List(ctx context.Context, actor authz.Actor, f Filter) ([]EvaluationSummary, *string, error) {
	key, err := paging.Decode(f.Cursor, 3)
	if err != nil {
		return nil, nil, err
	}
	limit := paging.Limit(f.Limit)
	var afterDay, afterAt, afterID *string
	if key != nil {
		afterDay, afterAt, afterID = &key[0], &key[1], &key[2]
	}
	list, err := database.InTxValue(ctx, s.db, func(q database.Querier) ([]EvaluationSummary, error) {
		sc, err := scopeOf(ctx, q, actor)
		if err != nil {
			return nil, err
		}
		rows, err := q.Query(ctx, `SELECT `+summaryColumns+fromEvaluations+`
			WHERE CASE WHEN em.user_id = $1 THEN e.shared
			           ELSE NOT $2::bool AND ($3::bool OR em.area = ANY($4::text[]) OR e.evaluator_id = $1) END
			  AND ($5::uuid IS NULL OR e.employee_id = $5)
			  AND ($6::uuid IS NULL OR e.template_id = $6)
			  AND (NOT $7::bool OR (e.shared AND e.acknowledged_at IS NULL))
			  AND ($8::date IS NULL OR (e.evaluated_on, e.created_at, e.id) < ($8::date, $9::timestamptz, $10::uuid))
			ORDER BY e.evaluated_on DESC, e.created_at DESC, e.id DESC LIMIT $11`,
			actor.UserID, f.Mine, sc.all, sc.areas, f.EmployeeID, f.TemplateID, f.Pending, afterDay, afterAt, afterID, limit+1)
		if err != nil {
			return nil, err
		}
		list, err := pgx.CollectRows(rows, pgx.RowToStructByName[EvaluationSummary])
		for i := range list {
			sc.finish(&list[i])
		}
		return list, err
	})
	if err != nil {
		return nil, nil, err
	}
	page, next := paging.Page(list, limit, func(e EvaluationSummary) []string {
		return []string{e.EvaluatedOn, e.CreatedAt.Format(time.RFC3339Nano), e.ID.String()}
	})
	return page, next, nil
}

// Get devuelve una evaluacion que el actor ve (404 si no).
func (s *Service) Get(ctx context.Context, actor authz.Actor, id uuid.UUID) (Evaluation, error) {
	return database.InTxValue(ctx, s.db, func(q database.Querier) (Evaluation, error) {
		sc, err := scopeOf(ctx, q, actor)
		if err != nil {
			return Evaluation{}, err
		}
		return visible(ctx, q, sc, id)
	})
}

func visible(ctx context.Context, q database.Querier, sc scope, id uuid.UUID) (Evaluation, error) {
	rows, err := q.Query(ctx, `SELECT `+summaryColumns+`, e.definition, e.answers`+fromEvaluations+` WHERE e.id = $1`, id)
	if err != nil {
		return Evaluation{}, err
	}
	e, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[Evaluation])
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !sc.sees(e.EvaluationSummary)) {
		return Evaluation{}, ErrNotFound
	}
	if err != nil {
		return Evaluation{}, err
	}
	sc.finish(&e.EvaluationSummary)
	return e, nil
}

// People son los colaboradores activos que el actor puede evaluar, con la fecha
// de su ultima evaluacion.
func (s *Service) People(ctx context.Context, actor authz.Actor) ([]EvaluationPerson, error) {
	return database.InTxValue(ctx, s.db, func(q database.Querier) ([]EvaluationPerson, error) {
		sc, err := scopeOf(ctx, q, actor)
		if err != nil {
			return nil, err
		}
		rows, err := q.Query(ctx, `
			SELECT em.id AS employee_id, em.user_id, u.full_name, em.position, em.area,
			       (SELECT to_char(max(e.evaluated_on), 'YYYY-MM-DD') FROM evaluations e WHERE e.employee_id = em.id) AS last_evaluated
			FROM employees em JOIN shared.users u ON u.id = em.user_id
			WHERE em.termination_date IS NULL AND em.user_id <> $1 AND ($2::bool OR em.area = ANY($3::text[]))
			ORDER BY lower(u.full_name)`, actor.UserID, sc.all, sc.areas)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowToStructByName[EvaluationPerson])
	})
}

// --- Cambios -----------------------------------------------------------------------

// Create registra una evaluacion con el formato vigente y, si se comparte, le
// avisa al colaborador.
func (s *Service) Create(ctx context.Context, actor authz.Actor, in EvaluationCreate) (Evaluation, error) {
	return database.InTxValue(ctx, s.db, func(q database.Querier) (Evaluation, error) {
		sc, err := scopeOf(ctx, q, actor)
		if err != nil {
			return Evaluation{}, err
		}
		if err := sc.canEvaluate(ctx, q, in.EmployeeID); err != nil {
			return Evaluation{}, err
		}
		t, err := templateByID(ctx, q, in.TemplateID)
		if err != nil {
			return Evaluation{}, err
		}
		answers, res, err := s.check(ctx, q, actor, t.Definition, in.EvaluationContent)
		if err != nil {
			return Evaluation{}, err
		}
		label, tone := res.columns()
		var id uuid.UUID
		if err := q.QueryRow(ctx, `
			INSERT INTO evaluations (template_id, template_name, definition, employee_id, evaluator_id, property_id, evaluated_on,
			                         answers, score, max_score, result_label, result_tone, shared)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13) RETURNING id`,
			t.ID, t.Name, t.Definition, in.EmployeeID, actor.UserID, in.PropertyID, in.EvaluatedOn,
			answers, res.score, res.max, label, tone, t.Definition.ShareWithEmployee).Scan(&id); err != nil {
			return Evaluation{}, err
		}
		e, err := visible(ctx, q, sc, id)
		if err != nil {
			return Evaluation{}, err
		}
		if err := audit.Record(ctx, q, audit.Entry{
			Actor: &actor.UserID, Action: "evaluation.created", Entity: "evaluation", EntityID: &id,
			PropertyID: e.PropertyID, After: snapshot(e.EvaluationSummary),
		}); err != nil {
			return Evaluation{}, err
		}
		if !e.Shared {
			return e, nil
		}
		return e, s.publish(ctx, q, actor, EventShared, e.EvaluationSummary, &e.UserID)
	})
}

// Update cambia una evaluacion mientras el colaborador no haya dado su acuse.
func (s *Service) Update(ctx context.Context, actor authz.Actor, id uuid.UUID, in EvaluationUpdate) (Evaluation, error) {
	return database.InTxValue(ctx, s.db, func(q database.Querier) (Evaluation, error) {
		sc, cur, err := s.editable(ctx, q, actor, id)
		if err != nil {
			return Evaluation{}, err
		}
		answers, res, err := s.check(ctx, q, actor, cur.Definition, in.EvaluationContent)
		if err != nil {
			return Evaluation{}, err
		}
		label, tone := res.columns()
		if _, err := q.Exec(ctx, `
			UPDATE evaluations SET property_id = $2, evaluated_on = $3, answers = $4, score = $5, max_score = $6,
			       result_label = $7, result_tone = $8, updated_at = now() WHERE id = $1`,
			id, in.PropertyID, in.EvaluatedOn, answers, res.score, res.max, label, tone); err != nil {
			return Evaluation{}, err
		}
		e, err := visible(ctx, q, sc, id)
		if err != nil {
			return Evaluation{}, err
		}
		return e, audit.Record(ctx, q, audit.Entry{
			Actor: &actor.UserID, Action: "evaluation.updated", Entity: "evaluation", EntityID: &id,
			PropertyID: e.PropertyID, Before: snapshot(cur.EvaluationSummary), After: snapshot(e.EvaluationSummary),
		})
	})
}

// Delete borra una evaluacion sin acuse (hecha por error).
func (s *Service) Delete(ctx context.Context, actor authz.Actor, id uuid.UUID) error {
	return s.db.InTx(ctx, func(q database.Querier) error {
		_, cur, err := s.editable(ctx, q, actor, id)
		if err != nil {
			return err
		}
		if _, err := q.Exec(ctx, `DELETE FROM evaluations WHERE id = $1`, id); err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Entry{
			Actor: &actor.UserID, Action: "evaluation.deleted", Entity: "evaluation", EntityID: &id,
			PropertyID: cur.PropertyID, Before: snapshot(cur.EvaluationSummary),
		})
	})
}

// Acknowledge registra el acuse del colaborador (una vez, solo las suyas).
func (s *Service) Acknowledge(ctx context.Context, actor authz.Actor, id uuid.UUID, in EvaluationAcknowledge) (Evaluation, error) {
	return database.InTxValue(ctx, s.db, func(q database.Querier) (Evaluation, error) {
		sc, cur, err := s.locked(ctx, q, actor, id)
		if err != nil {
			return Evaluation{}, err
		}
		if cur.UserID != actor.UserID {
			return Evaluation{}, ErrNotFound
		}
		if cur.AcknowledgedAt != nil {
			return Evaluation{}, ErrAcknowledged
		}
		note := cleanText(in.Note)
		if _, err := q.Exec(ctx, `UPDATE evaluations SET acknowledged_at = now(), acknowledgement_note = $2, updated_at = now()
			WHERE id = $1`, id, note); err != nil {
			return Evaluation{}, err
		}
		e, err := visible(ctx, q, sc, id)
		if err != nil {
			return Evaluation{}, err
		}
		if err := audit.Record(ctx, q, audit.Entry{
			Actor: &actor.UserID, Action: "evaluation.acknowledged", Entity: "evaluation", EntityID: &id,
			After: map[string]any{"note": note != nil},
		}); err != nil {
			return Evaluation{}, err
		}
		return e, s.publish(ctx, q, actor, EventAcknowledged, e.EvaluationSummary, e.EvaluatorID)
	})
}

// canEvaluate: a un colaborador activo de su area (o de todas), nunca a si mismo.
func (sc scope) canEvaluate(ctx context.Context, q database.Querier, employeeID uuid.UUID) error {
	var user uuid.UUID
	var area string
	err := q.QueryRow(ctx, `SELECT user_id, area FROM employees WHERE id = $1 AND termination_date IS NULL`, employeeID).Scan(&user, &area)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrEmployee.WithField("body.employee_id")
	}
	if err != nil {
		return err
	}
	if user == sc.actor.UserID {
		return ErrSelf.WithField("body.employee_id")
	}
	if !sc.all && !slices.Contains(sc.areas, area) {
		return ErrEmployee.WithField("body.employee_id")
	}
	return nil
}

// check valida fecha, propiedad y respuestas.
func (s *Service) check(ctx context.Context, q database.Querier, actor authz.Actor, def EvaluationDefinition, in EvaluationContent) ([]EvaluationAnswer, result, error) {
	var res result
	on, err := time.Parse(time.DateOnly, in.EvaluatedOn)
	if err != nil {
		return nil, res, ErrDate.WithField("body.evaluated_on")
	}
	var future bool
	if err := q.QueryRow(ctx, `
		SELECT $1::date > ($2::timestamptz AT TIME ZONE coalesce(
		         (SELECT timezone FROM shared.tenants WHERE schema_name = current_schema()), 'America/Guatemala'))::date`,
		on, s.now()).Scan(&future); err != nil {
		return nil, res, err
	}
	if future {
		return nil, res, ErrDate.WithField("body.evaluated_on")
	}
	if err := checkProperty(ctx, q, actor, def, in.PropertyID); err != nil {
		return nil, res, err
	}
	return def.grade(in.Answers)
}

func checkProperty(ctx context.Context, q database.Querier, actor authz.Actor, def EvaluationDefinition, id *uuid.UUID) error {
	if id == nil {
		return nil
	}
	if !def.AsksProperty {
		return ErrNoProperty.WithField("body.property_id")
	}
	props, err := authz.ResolvePropertyScope(ctx, q, actor)
	if err != nil {
		return err
	}
	var exists bool
	if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM properties WHERE id = $1 AND deleted_at IS NULL)`, *id).Scan(&exists); err != nil {
		return err
	}
	if !exists || !props.Allows(*id) {
		return ErrProperty.WithField("body.property_id")
	}
	return nil
}

func (r result) columns() (label, tone *string) {
	if r.band == nil {
		return nil, nil
	}
	return &r.band.Label, &r.band.Tone
}

// locked bloquea la evaluacion y la devuelve si el actor la ve.
func (s *Service) locked(ctx context.Context, q database.Querier, actor authz.Actor, id uuid.UUID) (scope, Evaluation, error) {
	if _, err := q.Exec(ctx, `SELECT 1 FROM evaluations WHERE id = $1 FOR UPDATE`, id); err != nil {
		return scope{}, Evaluation{}, err
	}
	sc, err := scopeOf(ctx, q, actor)
	if err != nil {
		return scope{}, Evaluation{}, err
	}
	e, err := visible(ctx, q, sc, id)
	return sc, e, err
}

// editable es locked si ademas el actor puede cambiarla.
func (s *Service) editable(ctx context.Context, q database.Querier, actor authz.Actor, id uuid.UUID) (scope, Evaluation, error) {
	sc, e, err := s.locked(ctx, q, actor, id)
	switch {
	case err != nil:
		return sc, e, err
	case e.UserID == actor.UserID || (!sc.all && !sc.wrote(e.EvaluationSummary)):
		return sc, e, ErrNotEditor
	case e.AcknowledgedAt != nil:
		return sc, e, ErrLocked
	}
	return sc, e, nil
}

func (s *Service) publish(ctx context.Context, q database.Querier, actor authz.Actor, typ string, e EvaluationSummary, to *uuid.UUID) error {
	recipients := []uuid.UUID{}
	if to != nil && *to != actor.UserID {
		recipients = append(recipients, *to)
	}
	return s.bus.Publish(ctx, q, events.Event{
		Type: typ, TenantID: actor.TenantID, ActorID: &actor.UserID, Data: EvaluationEvent{Evaluation: e, RecipientUserIDs: recipients},
	})
}

func snapshot(e EvaluationSummary) map[string]any {
	return map[string]any{
		"employee": e.EmployeeName, "template": e.TemplateName, "evaluated_on": e.EvaluatedOn,
		"score": scoreText(e.Score, e.MaxScore), "result": e.ResultLabel,
	}
}
