// Package demorequests recibe las solicitudes de demo de la pagina publica
// (POST /public/demo-requests). Quedan en la bitacora de plataforma y se avisa
// por correo a quienes administran ARGOS.
package demorequests

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/smorareqs/argos-service/internal/core/apperr"
	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/core/jobs"
	"github.com/smorareqs/argos-service/internal/core/mail"
	"github.com/smorareqs/argos-service/internal/modules/audit"
)

// ActionRequested es la accion en la bitacora de plataforma.
const ActionRequested = "demo.requested"

// Freno a los abusos: la ruta no pide sesion y manda correos.
const (
	repeatWindow = 24 * time.Hour
	maxPerHour   = 60
)

var (
	// ErrTooMany corta una avalancha de solicitudes.
	ErrTooMany = apperr.New(apperr.KindTooManyRequests, "Estamos recibiendo muchas solicitudes. Intenta de nuevo en unos minutos.")
	// ErrBlank indica un nombre o una empresa vacios.
	ErrBlank = apperr.New(apperr.KindValidation, "Escribe tu nombre y el de tu empresa.")
)

// Request es el cuerpo de POST /public/demo-requests.
type Request struct {
	FullName   string  `json:"full_name" minLength:"2" maxLength:"120"`
	Company    string  `json:"company" minLength:"2" maxLength:"120"`
	Email      string  `json:"email" format:"email" maxLength:"160"`
	Phone      *string `json:"phone,omitempty" maxLength:"32" nullable:"true"`
	Properties string  `json:"properties" enum:"1-10,11-50,51-200,200+" doc:"Cuantas propiedades administra."`
}

// Service contiene los casos de uso.
type Service struct {
	db      *database.DB
	webBase string
	log     *slog.Logger
	now     func() time.Time
}

// NewService crea el servicio.
func NewService(db *database.DB, webBase string, log *slog.Logger) *Service {
	return &Service{db: db, webBase: strings.TrimRight(webBase, "/"), log: log, now: time.Now}
}

type person struct {
	Email string `db:"email"`
	Name  string `db:"name"`
}

// Create guarda la solicitud y avisa. Repetir el mismo correo el mismo dia se
// acepta sin volver a avisar.
func (s *Service) Create(ctx context.Context, in Request) error {
	name, company, email := oneLine(in.FullName), oneLine(in.Company), strings.ToLower(strings.TrimSpace(in.Email))
	if name == "" || company == "" {
		return ErrBlank
	}
	phone := ""
	if in.Phone != nil {
		phone = oneLine(*in.Phone)
	}
	return s.db.InTx(ctx, func(q database.Querier) error {
		var repeated bool
		var lastHour int
		if err := q.QueryRow(ctx, `
			SELECT coalesce(bool_or(metadata->>'email' = $2), false), count(*) FILTER (WHERE created_at > $3)::int
			FROM shared.platform_audit_log WHERE action = $1 AND created_at > $4`,
			ActionRequested, email, s.now().Add(-time.Hour), s.now().Add(-repeatWindow)).Scan(&repeated, &lastHour); err != nil {
			return err
		}
		if repeated {
			return nil
		}
		if lastHour >= maxPerHour {
			return ErrTooMany
		}
		if err := audit.RecordPlatform(ctx, q, audit.PlatformEntry{
			Action: ActionRequested, Entity: "demo_request",
			Metadata: map[string]any{"full_name": name, "company": company, "email": email, "phone": phone, "properties": in.Properties},
		}); err != nil {
			return err
		}
		rows, err := q.Query(ctx, `
			SELECT email, coalesce(split_part(full_name, ' ', 1), '') AS name FROM shared.users WHERE is_platform_admin AND is_active`)
		if err != nil {
			return err
		}
		admins, err := pgx.CollectRows(rows, pgx.RowToStructByName[person])
		if err != nil {
			return err
		}
		for _, a := range admins {
			if err := jobs.EnqueueEmail(ctx, q, nil, jobs.Email{To: a.Email, Template: mail.TemplateDemoRequest, Data: map[string]any{
				"Name": a.Name, "FullName": name, "Company": company, "Email": email, "Phone": phone,
				"Properties": in.Properties, "Link": s.webBase + "/plataforma/bitacora",
			}}); err != nil {
				return err
			}
		}
		s.log.InfoContext(ctx, "solicitud de demo recibida", "avisos", len(admins))
		return nil
	})
}

// oneLine quita saltos de linea y espacios de mas (van al asunto del correo).
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
