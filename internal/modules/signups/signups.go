// Package signups es el alta por cuenta propia desde la pagina publica: una
// persona escribe sus datos, confirma su correo con un codigo y entra a su
// empresa nueva con los dias de prueba. Nada (ni la cuenta, ni la empresa, ni
// su schema) existe hasta que el codigo es correcto.
package signups

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/smorareqs/argos-service/internal/core/apperr"
	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/core/i18n"
	"github.com/smorareqs/argos-service/internal/core/jobs"
	"github.com/smorareqs/argos-service/internal/core/mail"
	"github.com/smorareqs/argos-service/internal/modules/auth"
	"github.com/smorareqs/argos-service/internal/modules/authz"
	"github.com/smorareqs/argos-service/internal/modules/billing"
	"github.com/smorareqs/argos-service/internal/modules/tenants"
)

// TrialDays son los dias de prueba de quien se registra solo.
const TrialDays = tenants.SelfServeTrialDays

// defaultPlan es el plan que prueba quien no eligio uno.
const defaultPlan = "operacion"

const (
	codeTTL     = 15 * time.Minute
	maxAttempts = 5
	// Freno a los abusos: la ruta no pide sesion y manda correos.
	maxPerEmail = 5
	maxPerIP    = 10
	maxPerHour  = 200
)

// guatemala es la unica zona con nomina: sus reglas son las de ese pais.
const guatemala = "America/Guatemala"

var (
	// ErrTooMany corta una avalancha de registros.
	ErrTooMany = apperr.New(apperr.KindTooManyRequests, "Pediste demasiados códigos. Espera un rato e inténtalo de nuevo.")
	// ErrBlank indica un nombre o una empresa vacios.
	ErrBlank = apperr.New(apperr.KindValidation, "Escribe tu nombre y el de tu empresa.")
	// ErrWrongCode indica un codigo que no coincide.
	ErrWrongCode = apperr.New(apperr.KindValidation, "El código no es correcto. Usa el del último correo que te enviamos.")
	// ErrCodeExpired indica un codigo vencido, usado o con demasiados intentos.
	ErrCodeExpired = apperr.New(apperr.KindNotFound, "Este código ya no sirve. Pide uno nuevo.")
	// ErrPlanUnavailable indica un plan que no existe o ya no se ofrece.
	ErrPlanUnavailable = apperr.New(apperr.KindValidation, "Ese plan ya no está disponible. Elige otro.")
)

// SignupRequest es el cuerpo de POST /public/signups.
type SignupRequest struct {
	_        struct{} `additionalProperties:"true"`
	FullName string   `json:"full_name" minLength:"2" maxLength:"120"`
	Company  string   `json:"company" minLength:"2" maxLength:"120" doc:"Nombre de la empresa; se puede cambiar después en Configuración."`
	Email    string   `json:"email" minLength:"3" maxLength:"254"`
	Password string   `json:"password" minLength:"8" maxLength:"128"`
	PlanKey  string   `json:"plan_key,omitempty" maxLength:"32" doc:"Plan que se prueba (inicio, operacion o completo). Por defecto operacion."`
	Timezone string   `json:"timezone,omitempty" maxLength:"64" doc:"Zona horaria del dispositivo (IANA). Una desconocida se ignora."`
}

// SignupStarted es la respuesta de POST /public/signups.
type SignupStarted struct {
	ID        uuid.UUID `json:"id" format:"uuid" doc:"Identifica el registro al confirmar el código."`
	ExpiresAt time.Time `json:"expires_at" doc:"Hasta cuándo sirve el código."`
}

// SignupVerification es el cuerpo de POST /public/signups/{id}/verify.
type SignupVerification struct {
	_      struct{}    `additionalProperties:"true"`
	Code   string      `json:"code" minLength:"1" maxLength:"12" doc:"Los 6 dígitos del correo."`
	Device auth.Device `json:"device"`
}

// Service contiene los casos de uso.
type Service struct {
	db      *database.DB
	auth    *auth.Service
	tenants *tenants.Service
	webBase string
	log     *slog.Logger
	now     func() time.Time
}

// NewService crea el servicio.
func NewService(db *database.DB, a *auth.Service, t *tenants.Service, webBase string, log *slog.Logger) *Service {
	return &Service{db: db, auth: a, tenants: t, webBase: strings.TrimRight(webBase, "/"), log: log, now: time.Now}
}

// SetClock cambia el reloj (pruebas).
func (s *Service) SetClock(now func() time.Time) { s.now = now }

type signup struct {
	ID              uuid.UUID  `db:"id"`
	Email           string     `db:"email"`
	FullName        string     `db:"full_name"`
	Company         string     `db:"company"`
	PasswordHash    *string    `db:"password_hash"`
	PlanKey         string     `db:"plan_key"`
	Timezone        string     `db:"timezone"`
	Language        string     `db:"language"`
	CodeHash        string     `db:"code_hash"`
	Attempts        int        `db:"attempts"`
	ExistingAccount bool       `db:"existing_account"`
	ExpiresAt       time.Time  `db:"expires_at"`
	VerifiedAt      *time.Time `db:"verified_at"`
}

// Start guarda el registro y manda el codigo. Si el correo ya tiene cuenta la
// respuesta es identica (no revela quien usa ARGOS) y el correo lo invita a
// iniciar sesion.
func (s *Service) Start(ctx context.Context, in SignupRequest, ip string) (SignupStarted, error) {
	r, err := normalized(in)
	if err != nil {
		return SignupStarted{}, err
	}
	code, err := newCode()
	if err != nil {
		return SignupStarted{}, err
	}
	r.ID, r.ExpiresAt, r.Language = uuid.New(), s.now().Add(codeTTL), string(i18n.From(ctx))
	r.CodeHash = codeHash(r.ID, code)
	err = s.db.InTx(ctx, func(q database.Querier) error {
		if err := s.checkLimits(ctx, q, r.Email, ip); err != nil {
			return err
		}
		if err := checkPlan(ctx, q, r.PlanKey); err != nil {
			return err
		}
		// Se cifra siempre, para que el tiempo no delate un correo con cuenta.
		hash, err := auth.HashNewPassword(in.Password)
		if err != nil {
			return err
		}
		user, err := auth.NewRepository(q).GetByEmail(ctx, r.Email)
		if err != nil {
			return err
		}
		r.ExistingAccount = user != nil && (user.HashedPassword != nil || !user.IsActive)
		if !r.ExistingAccount {
			r.PasswordHash = &hash
		}
		if err := insert(ctx, q, r, ip); err != nil {
			return err
		}
		return jobs.EnqueueEmail(ctx, q, nil, s.email(r, code))
	})
	if err != nil {
		return SignupStarted{}, err
	}
	return SignupStarted{ID: r.ID, ExpiresAt: r.ExpiresAt.UTC()}, nil
}

// Verify comprueba el codigo y, en una sola transaccion, crea la cuenta y la
// empresa con su prueba y abre la sesion.
func (s *Service) Verify(ctx context.Context, id uuid.UUID, in SignupVerification, ip string) (auth.SessionResponse, error) {
	// El intento fallido se guarda: el error sale despues de confirmar.
	var rejected error
	out, err := database.InTxValue(ctx, s.db, func(q database.Querier) (auth.SessionResponse, error) {
		rejected = nil
		r, err := byID(ctx, q, id)
		if err != nil {
			return auth.SessionResponse{}, err
		}
		if r == nil || r.VerifiedAt != nil || r.Attempts >= maxAttempts || !s.now().Before(r.ExpiresAt) {
			rejected = ErrCodeExpired
			return auth.SessionResponse{}, nil
		}
		match := subtle.ConstantTimeCompare([]byte(codeHash(id, digits(in.Code))), []byte(r.CodeHash)) == 1
		if !match || r.PasswordHash == nil {
			rejected = ErrWrongCode.WithField("body.code")
			_, err := q.Exec(ctx, `UPDATE shared.signups SET attempts = attempts + 1 WHERE id = $1`, id)
			return auth.SessionResponse{}, err
		}
		return s.open(ctx, q, *r, in.Device, ip)
	})
	if err == nil {
		err = rejected
	}
	return out, err
}

// open crea la cuenta, la empresa y la sesion.
func (s *Service) open(ctx context.Context, q database.Querier, r signup, device auth.Device, ip string) (auth.SessionResponse, error) {
	if err := s.tenants.LockCreation(ctx, q); err != nil {
		return auth.SessionResponse{}, err
	}
	user, err := s.auth.RegisterTx(ctx, q, auth.NewAccount{
		Email: r.Email, FullName: r.FullName, PasswordHash: *r.PasswordHash, Language: r.Language,
	})
	if err != nil {
		return auth.SessionResponse{}, err
	}
	features, err := trialFeatures(ctx, q, r.PlanKey, r.Timezone)
	if err != nil {
		return auth.SessionResponse{}, err
	}
	slug, err := s.tenants.FreeSlug(ctx, q, r.Company)
	if err != nil {
		return auth.SessionResponse{}, err
	}
	tenant, err := s.tenants.CreateTx(ctx, q, &user.ID, tenants.TenantCreate{
		Name: r.Company, Slug: slug, Features: features, Timezone: r.Timezone, Currency: currency(r.Timezone),
		AdminEmail: r.Email, PlanKey: r.PlanKey, TrialDays: TrialDays,
	})
	if err != nil {
		return auth.SessionResponse{}, err
	}
	if _, err := q.Exec(ctx, `
		UPDATE shared.signups SET verified_at = $2, password_hash = NULL WHERE id = $1`, r.ID, s.now()); err != nil {
		return auth.SessionResponse{}, err
	}
	s.log.InfoContext(ctx, "Empresa registrada desde la web", "tenant_id", tenant.ID, "plan", r.PlanKey)
	return s.auth.EnterTx(ctx, q, user, tenant.ID, device, ip)
}

// normalized limpia y valida lo que escribio la persona.
func normalized(in SignupRequest) (signup, error) {
	r := signup{FullName: oneLine(in.FullName), Company: oneLine(in.Company), PlanKey: strings.TrimSpace(in.PlanKey)}
	if r.FullName == "" || r.Company == "" {
		return signup{}, ErrBlank
	}
	email, err := auth.NormalizeEmail(strings.TrimSpace(in.Email))
	if err != nil {
		return signup{}, auth.ErrInvalidEmail.WithField("body.email")
	}
	r.Email = email
	if r.PlanKey == "" {
		r.PlanKey = defaultPlan
	}
	// "Local" es valida para Go y no lo es para PostgreSQL.
	if tz := strings.TrimSpace(in.Timezone); tz != "" && tz != "Local" {
		if _, err := time.LoadLocation(tz); err == nil {
			r.Timezone = tz
		}
	}
	return r, nil
}

func (s *Service) checkLimits(ctx context.Context, q database.Querier, email, ip string) error {
	var byEmail, byIP, total int
	if err := q.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE lower(email) = lower($1))::int, count(*) FILTER (WHERE ip = $2)::int, count(*)::int
		FROM shared.signups WHERE created_at > $3`, email, ip, s.now().Add(-time.Hour)).Scan(&byEmail, &byIP, &total); err != nil {
		return err
	}
	if byEmail >= maxPerEmail || byIP >= maxPerIP || total >= maxPerHour {
		return ErrTooMany.WithRetryAfter(time.Hour)
	}
	return nil
}

func checkPlan(ctx context.Context, q database.Querier, key string) error {
	plan, err := billing.PlanByKey(ctx, q, key)
	if errors.Is(err, billing.ErrPlanNotFound) || (err == nil && !plan.IsActive) {
		return ErrPlanUnavailable.WithField("body.plan_key")
	}
	return err
}

// trialFeatures son los modulos encendidos al empezar: los del plan, menos las
// cerraduras (piden contratar un proveedor) y, fuera de Guatemala, la nomina.
func trialFeatures(ctx context.Context, q database.Querier, planKey, timezone string) (map[string]bool, error) {
	plan, err := billing.PlanByKey(ctx, q, planKey)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(plan.Limits.Features))
	for _, f := range plan.Limits.Features {
		out[f] = true
	}
	delete(out, string(authz.FeatureSmartLocks))
	if !inGuatemala(timezone) {
		delete(out, string(authz.FeaturePayroll))
	}
	return out, nil
}

func inGuatemala(timezone string) bool { return timezone == "" || timezone == guatemala }

func currency(timezone string) string {
	if inGuatemala(timezone) {
		return "GTQ"
	}
	return "USD"
}

func (s *Service) email(r signup, code string) jobs.Email {
	name, _, _ := strings.Cut(r.FullName, " ")
	if r.ExistingAccount {
		return jobs.Email{To: r.Email, Template: mail.TemplateSignupExisting, Language: r.Language, Data: map[string]any{
			"Link": s.webBase + "/login",
		}}
	}
	return jobs.Email{To: r.Email, Template: mail.TemplateSignupCode, Language: r.Language, Data: map[string]any{
		"Name": name, "Company": r.Company, "Code": code, "Minutes": int(codeTTL.Minutes()), "TrialDays": TrialDays,
	}}
}

func insert(ctx context.Context, q database.Querier, r signup, ip string) error {
	_, err := q.Exec(ctx, `
		INSERT INTO shared.signups (id, email, full_name, company, password_hash, plan_key, timezone, language,
		                            code_hash, existing_account, ip, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
		r.ID, r.Email, r.FullName, r.Company, r.PasswordHash, r.PlanKey, r.Timezone, r.Language,
		r.CodeHash, r.ExistingAccount, ip, r.ExpiresAt)
	return err
}

// byID devuelve el registro bloqueado (dos envios a la vez no crean dos
// empresas) o nil.
func byID(ctx context.Context, q database.Querier, id uuid.UUID) (*signup, error) {
	rows, err := q.Query(ctx, `
		SELECT id, email, full_name, company, password_hash, plan_key, timezone, language, code_hash, attempts,
		       existing_account, expires_at, verified_at
		FROM shared.signups WHERE id = $1 FOR UPDATE`, id)
	if err != nil {
		return nil, err
	}
	r, err := pgx.CollectOneRow(rows, pgx.RowToStructByName[signup])
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func newCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", fmt.Errorf("generando codigo: %w", err)
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

func codeHash(id uuid.UUID, code string) string {
	sum := sha256.Sum256([]byte(id.String() + ":" + code))
	return hex.EncodeToString(sum[:])
}

// digits acepta el codigo pegado con espacios o guiones.
func digits(s string) string {
	return strings.Map(func(r rune) rune {
		if r < '0' || r > '9' {
			return -1
		}
		return r
	}, s)
}

// oneLine quita saltos de linea y espacios de mas (van al correo).
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
