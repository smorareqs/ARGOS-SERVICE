package tenants

import (
	"context"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/smorareqs/argos-service/internal/core/apperr"
	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/modules/auth"
	"github.com/smorareqs/argos-service/internal/modules/authz"
)

// SelfServeTrialDays son los dias de prueba de una empresa creada sin pasar
// por la plataforma (registro publico o empresa adicional).
const SelfServeTrialDays = 15

// maxCompanies frena a quien crea empresas sin parar: cada una es un schema.
const maxCompanies = 10

var (
	// ErrCompanyName indica un nombre muy corto o muy largo.
	ErrCompanyName = apperr.New(apperr.KindValidation, "Escribe el nombre de la empresa: entre 2 y 120 letras.")
	// ErrCompanyExists evita duplicarla con un doble clic.
	ErrCompanyExists = apperr.New(apperr.KindAlreadyExists, "Ya tienes una empresa con ese nombre.")
	// ErrTooManyCompanies indica que llego al tope por cuenta propia.
	ErrTooManyCompanies = apperr.New(apperr.KindAlreadyExists, "Llegaste al máximo de empresas por cuenta. Escríbenos y te ayudamos a agregar más.")
)

// CompanyCreate es el cuerpo de POST /tenants.
type CompanyCreate struct {
	_    struct{} `additionalProperties:"true"`
	Name string   `json:"name" minLength:"1" maxLength:"255" doc:"Nombre de la empresa (2 a 120 letras); se puede cambiar después en Configuración."`
}

// CompanyRead es la empresa recien creada.
type CompanyRead struct {
	ID   uuid.UUID `json:"id" format:"uuid" doc:"Para entrar: POST /auth/select-tenant con este id."`
	Name string    `json:"name"`
}

// AddCompany crea otra empresa de la misma persona, que queda como
// administradora. Nace vacia y con sus datos aparte (personal, propiedades,
// reservas, nomina, marca y suscripcion); de la empresa actual solo toma lo que
// evita configurarla de nuevo: zona horaria, moneda, plan y modulos.
func (s *Service) AddCompany(ctx context.Context, p auth.Principal, in CompanyCreate) (CompanyRead, error) {
	name := strings.Join(strings.Fields(in.Name), " ")
	if n := utf8.RuneCountInString(name); n < 2 || n > 120 {
		return CompanyRead{}, ErrCompanyName.WithField("body.name")
	}
	tenant, err := database.InTxValue(ctx, s.db, func(q database.Querier) (Tenant, error) {
		if err := s.LockCreation(ctx, q); err != nil {
			return Tenant{}, err
		}
		repo := NewRepository(q)
		if err := s.checkNewCompany(ctx, repo, p.User.ID, name); err != nil {
			return Tenant{}, err
		}
		from, err := repo.GetByID(ctx, p.Membership.TenantID)
		if err != nil {
			return Tenant{}, err
		}
		if from == nil {
			return Tenant{}, ErrTenantNotFound
		}
		plan, features, err := s.sameAs(ctx, q, *from)
		if err != nil {
			return Tenant{}, err
		}
		slug, err := s.FreeSlug(ctx, q, name)
		if err != nil {
			return Tenant{}, err
		}
		return s.CreateTx(ctx, q, &p.User.ID, TenantCreate{
			Name: name, Slug: slug, Features: features, Timezone: from.Timezone, Currency: from.Currency,
			AdminEmail: p.User.Email, PlanKey: plan, TrialDays: SelfServeTrialDays,
		})
	})
	if err != nil {
		return CompanyRead{}, err
	}
	s.log.InfoContext(ctx, "Empresa agregada desde otra", "tenant_id", tenant.ID, "from", p.Membership.TenantID)
	return CompanyRead{ID: tenant.ID, Name: tenant.Name}, nil
}

// checkNewCompany rechaza una empresa repetida o de mas para esa persona.
func (s *Service) checkNewCompany(ctx context.Context, repo *Repository, userID uuid.UUID, name string) error {
	mine, err := repo.AdminCompanies(ctx, userID)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(mine, func(other string) bool { return strings.EqualFold(other, name) }) {
		return ErrCompanyExists.WithField("body.name")
	}
	if len(mine) >= maxCompanies {
		return ErrTooManyCompanies
	}
	return nil
}

// sameAs devuelve el plan de la empresa y sus modulos encendidos que caben en
// el, menos las cerraduras: cada empresa contrata su proveedor.
func (s *Service) sameAs(ctx context.Context, q database.Querier, from Tenant) (string, map[string]bool, error) {
	features := make(map[string]bool, len(from.Features))
	for f, on := range from.Features {
		features[f] = on && f != string(authz.FeatureSmartLocks)
	}
	if s.billing == nil {
		return "", features, nil
	}
	plan, included, err := s.billing.PlanOf(ctx, q, from.ID)
	if err != nil || plan == "" {
		return "", features, err
	}
	for f := range features {
		features[f] = features[f] && included[f]
	}
	return plan, features, nil
}
