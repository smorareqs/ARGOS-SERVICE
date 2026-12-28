// Package feedback recibe las sugerencias de las empresas (boton flotante del
// panel, POST /feedback) y se las muestra a quien administra ARGOS con lo
// necesario para resolverlas: donde estaba la persona, que paso antes, que
// fallo en el servidor y una captura de su pantalla.
//
// Cada empresa lo tiene solo si la plataforma lo prende
// (shared.tenants.feedback_enabled).
package feedback

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/smorareqs/argos-service/internal/core/apperr"
	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/core/paging"
	"github.com/smorareqs/argos-service/internal/core/reqctx"
	"github.com/smorareqs/argos-service/internal/core/reqlog"
	"github.com/smorareqs/argos-service/internal/core/storage"
	"github.com/smorareqs/argos-service/internal/modules/authz"
)

const (
	// maxPerHour frena a quien manda sin parar.
	maxPerHour = 20
	// screenshotDays: pasado ese tiempo la captura se borra (job
	// retention_cleanup); el texto y los registros se quedan.
	screenshotDays = 90
	maxActivity    = 100
	maxText        = 500
	maxDetail      = 4000
)

// Errores del modulo.
var (
	ErrDisabled   = apperr.New(apperr.KindPermissionDenied, "Las sugerencias no están activas en tu empresa.")
	ErrTooMany    = apperr.New(apperr.KindTooManyRequests, "Mandaste muchas sugerencias seguidas. Intenta de nuevo en un rato.")
	ErrTitle      = apperr.New(apperr.KindValidation, "Escribe un título.").WithField("body.title")
	ErrText       = apperr.New(apperr.KindValidation, "Cuéntanos qué pasó o qué mejorarías.").WithField("body.description")
	ErrScreenshot = apperr.New(apperr.KindValidation, "La captura no se subió bien. Quítala o intenta de nuevo.").WithField("body.screenshot_file_id")
	ErrNotFound   = apperr.New(apperr.KindNotFound, "Esa sugerencia ya no existe.")
)

// Service contiene los casos de uso.
type Service struct {
	db      *database.DB
	storage *storage.Service
	errors  *reqlog.Recorder
	log     *slog.Logger
	now     func() time.Time
}

// NewService crea el servicio.
func NewService(db *database.DB, st *storage.Service, recent *reqlog.Recorder, log *slog.Logger) *Service {
	return &Service{db: db, storage: st, errors: recent, log: log, now: time.Now}
}

// Sender es quien escribe, dentro de su empresa.
type Sender struct {
	UserID     uuid.UUID
	Language   string
	Membership authz.MembershipView
}

// meta es lo que va en la columna context.
type meta struct {
	Platform   string `json:"platform"`
	Viewport   string `json:"viewport,omitempty"`
	UserAgent  string `json:"user_agent,omitempty"`
	AppVersion string `json:"app_version,omitempty"`
	Language   string `json:"language,omitempty"`
}

// Create guarda la sugerencia con los errores que el servidor le vio a la
// persona en los ultimos minutos.
func (s *Service) Create(ctx context.Context, who Sender, in Create) (Created, error) {
	if !who.Membership.TenantFeedback {
		return Created{}, ErrDisabled
	}
	title, text := strings.Join(strings.Fields(in.Title), " "), strings.TrimSpace(in.Description)
	if title == "" {
		return Created{}, ErrTitle
	}
	if text == "" {
		return Created{}, ErrText
	}
	activity, serverLog := trimActivity(in.Activity), s.errors.Recent(who.UserID.String())
	failures := 0
	for _, a := range activity {
		if a.failed() {
			failures++
		}
	}
	platform := in.Platform
	if platform == "" {
		platform = "web"
	}
	out, err := database.InTxValue(ctx, s.db, func(q database.Querier) (Created, error) {
		var sent int
		if err := q.QueryRow(ctx, `SELECT count(*) FROM shared.feedback WHERE user_id = $1 AND created_at > $2`,
			who.UserID, s.now().Add(-time.Hour)).Scan(&sent); err != nil {
			return Created{}, err
		}
		if sent >= maxPerHour {
			return Created{}, ErrTooMany
		}
		var out Created
		if err := q.QueryRow(ctx, `
			INSERT INTO shared.feedback (tenant_id, user_id, role_name, title, description, route, screen, context, activity,
			                             server_log, error_count)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11) RETURNING id, created_at`,
			who.Membership.TenantID, who.UserID, clip(who.Membership.RoleName, 120), title, text,
			clip(in.Route, maxText), clip(in.Screen, 200),
			meta{
				Platform: platform, Viewport: clip(in.Viewport, 20), UserAgent: reqctx.UserAgent(ctx),
				AppVersion: clip(in.AppVersion, 40), Language: who.Language,
			}, activity, serverLog, max(failures, len(serverLog))).Scan(&out.ID, &out.CreatedAt); err != nil {
			return Created{}, err
		}
		return out, s.attach(ctx, q, who, out.ID, in.ScreenshotFileID)
	})
	if err != nil {
		return Created{}, err
	}
	s.log.InfoContext(ctx, "sugerencia recibida", "feedback_id", out.ID, "tenant_id", who.Membership.TenantID,
		"captura", in.ScreenshotFileID != nil, "fallas", failures)
	out.CreatedAt = out.CreatedAt.UTC()
	return out, nil
}

// attach liga la captura (subida por la misma persona y sin usar) y le pone
// fecha de borrado.
func (s *Service) attach(ctx context.Context, q database.Querier, who Sender, id uuid.UUID, file *uuid.UUID) error {
	if file == nil {
		return nil
	}
	var key string
	expires := s.now().AddDate(0, 0, screenshotDays)
	err := q.QueryRow(ctx, `
		UPDATE files SET entity_type = 'feedback', entity_id = $1, expires_at = $4, updated_at = now()
		WHERE id = $2 AND module = 'feedback' AND kind = 'screenshot' AND status = 'ready'
		  AND uploaded_by_user_id = $3 AND entity_id IS NULL
		RETURNING s3_key`, id, *file, who.UserID, expires).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrScreenshot
	}
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, `UPDATE shared.feedback SET screenshot_key = $2, screenshot_expires_at = $3 WHERE id = $1`, id, key, expires)
	return err
}

// row es una sugerencia con los datos de su empresa y su autor.
type row struct {
	ID            uuid.UUID  `db:"id"`
	Title         string     `db:"title"`
	Description   string     `db:"description"`
	Status        Status     `db:"status"`
	TenantID      uuid.UUID  `db:"tenant_id"`
	TenantName    string     `db:"tenant_name"`
	TenantLogo    *string    `db:"tenant_logo"`
	UserID        *uuid.UUID `db:"user_id"`
	UserName      *string    `db:"user_name"`
	UserEmail     *string    `db:"user_email"`
	RoleName      string     `db:"role_name"`
	Route         string     `db:"route"`
	Screen        string     `db:"screen"`
	Context       meta       `db:"context"`
	ErrorCount    int        `db:"error_count"`
	ScreenshotKey *string    `db:"screenshot_key"`
	ExpiresAt     *time.Time `db:"screenshot_expires_at"`
	HandledBy     *string    `db:"handled_by_name"`
	HandledAt     *time.Time `db:"handled_at"`
	CreatedAt     time.Time  `db:"created_at"`
}

const selectRow = `
	SELECT f.id, f.title, f.description, f.status, f.tenant_id, t.name AS tenant_name, t.logo_key AS tenant_logo,
	       f.user_id, u.full_name AS user_name, u.email AS user_email, f.role_name, f.route, f.screen, f.context,
	       f.error_count, f.screenshot_key, f.screenshot_expires_at, coalesce(h.full_name, h.email) AS handled_by_name,
	       f.handled_at, f.created_at
	FROM shared.feedback f
	JOIN shared.tenants t ON t.id = f.tenant_id
	LEFT JOIN shared.users u ON u.id = f.user_id
	LEFT JOIN shared.users h ON h.id = f.handled_by`

// List devuelve las sugerencias de todas las empresas, de la mas nueva a la mas
// vieja, con cuantas hay en cada estado.
func (s *Service) List(ctx context.Context, f Filter) (List, error) {
	limit := paging.Limit(f.Limit)
	after, err := cursorOf(f.Cursor)
	if err != nil {
		return List{}, err
	}
	var out List
	rows, err := database.InTxValue(ctx, s.db, func(q database.Querier) ([]row, error) {
		counts, err := q.Query(ctx, `
			SELECT count(*) FILTER (WHERE status = 'new')::int AS new, count(*) FILTER (WHERE status = 'reviewing')::int AS reviewing,
			       count(*) FILTER (WHERE status = 'done')::int AS done, count(*) FILTER (WHERE status = 'dismissed')::int AS dismissed
			FROM shared.feedback WHERE ($1::uuid IS NULL OR tenant_id = $1)`, f.TenantID)
		if err != nil {
			return nil, err
		}
		if out.Counts, err = pgx.CollectOneRow(counts, pgx.RowToStructByName[Counts]); err != nil {
			return nil, err
		}
		rows, err := q.Query(ctx, selectRow+`
			WHERE ($1::uuid IS NULL OR f.tenant_id = $1) AND ($2 = '' OR f.status = $2)
			  AND ($3::timestamptz IS NULL OR (f.created_at, f.id) < ($3, $4))
			ORDER BY f.created_at DESC, f.id DESC LIMIT $5`, f.TenantID, string(f.Status), after.at, after.id, limit+1)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowToStructByName[row])
	})
	if err != nil {
		return List{}, err
	}
	rows, out.NextCursor = paging.Page(rows, limit, func(r row) []string {
		return []string{r.CreatedAt.UTC().Format(time.RFC3339Nano), r.ID.String()}
	})
	out.Items = make([]Read, 0, len(rows))
	for _, r := range rows {
		out.Items = append(out.Items, s.read(ctx, r))
	}
	return out, nil
}

// position es la ultima fila de la pagina anterior; vacia, la primera pagina.
type position struct {
	at *time.Time
	id *uuid.UUID
}

func cursorOf(raw string) (position, error) {
	key, err := paging.Decode(raw, 2)
	if err != nil || key == nil {
		return position{}, err
	}
	at, err := time.Parse(time.RFC3339Nano, key[0])
	if err != nil {
		return position{}, paging.ErrInvalidCursor
	}
	id, err := uuid.Parse(key[1])
	if err != nil {
		return position{}, paging.ErrInvalidCursor
	}
	return position{at: &at, id: &id}, nil
}

// Get devuelve una sugerencia con sus registros y la captura firmada.
func (s *Service) Get(ctx context.Context, id uuid.UUID) (Detail, error) {
	var activity []Activity
	var serverLog []reqlog.Entry
	r, err := database.InTxValue(ctx, s.db, func(q database.Querier) (row, error) {
		r, err := one(ctx, q, id)
		if err != nil {
			return row{}, err
		}
		return r, q.QueryRow(ctx, `SELECT activity, server_log FROM shared.feedback WHERE id = $1`, id).Scan(&activity, &serverLog)
	})
	if err != nil {
		return Detail{}, err
	}
	out := Detail{
		Read: s.read(ctx, r), Viewport: r.Context.Viewport, UserAgent: r.Context.UserAgent, AppVersion: r.Context.AppVersion,
		Language: r.Context.Language, Activity: activity, ServerLog: serverLog, ScreenshotExpiresAt: utc(r.ExpiresAt),
	}
	if out.HasScreenshot {
		url, err := s.storage.PresignDownload(ctx, r.TenantID, *r.ScreenshotKey, storage.DownloadTTL)
		if err != nil {
			return Detail{}, err
		}
		out.ScreenshotURL = &url
	}
	return out, nil
}

// SetStatus cambia en que va la sugerencia y deja quien lo hizo.
func (s *Service) SetStatus(ctx context.Context, actor, id uuid.UUID, status Status) (Read, error) {
	r, err := database.InTxValue(ctx, s.db, func(q database.Querier) (row, error) {
		if _, err := q.Exec(ctx, `
			UPDATE shared.feedback SET status = $2, handled_by = $3, handled_at = now(), updated_at = now()
			WHERE id = $1 AND status <> $2`, id, string(status), actor); err != nil {
			return row{}, err
		}
		return one(ctx, q, id)
	})
	if err != nil {
		return Read{}, err
	}
	return s.read(ctx, r), nil
}

func one(ctx context.Context, q database.Querier, id uuid.UUID) (row, error) {
	rows, err := q.Query(ctx, selectRow+` WHERE f.id = $1`, id)
	if err != nil {
		return row{}, err
	}
	r, err := pgx.CollectOneRow(rows, pgx.RowToStructByName[row])
	if errors.Is(err, pgx.ErrNoRows) {
		return row{}, ErrNotFound
	}
	return r, err
}

func (s *Service) read(ctx context.Context, r row) Read {
	out := Read{
		ID: r.ID, Title: r.Title, Description: r.Description, Status: r.Status,
		Company: Company{ID: r.TenantID, Name: r.TenantName, LogoURL: s.storage.LogoURL(ctx, r.TenantID, r.TenantLogo)},
		Role:    r.RoleName, Route: r.Route, Screen: r.Screen, Platform: r.Context.Platform, Errors: r.ErrorCount,
		HasScreenshot: r.ScreenshotKey != nil && r.ExpiresAt != nil && s.now().Before(*r.ExpiresAt),
		HandledBy:     r.HandledBy, HandledAt: utc(r.HandledAt), CreatedAt: r.CreatedAt.UTC(),
	}
	if r.UserID != nil && r.UserEmail != nil {
		out.Author = &Author{ID: *r.UserID, Name: *r.UserEmail, Email: *r.UserEmail}
		if r.UserName != nil && *r.UserName != "" {
			out.Author.Name = *r.UserName
		}
	}
	return out
}

// trimActivity deja las ultimas entradas y recorta lo largo: una sugerencia no
// se rechaza porque su registro pese de mas.
func trimActivity(in []Activity) []Activity {
	if len(in) > maxActivity {
		in = in[len(in)-maxActivity:]
	}
	out := make([]Activity, 0, len(in))
	for _, a := range in {
		a.At, a.Text, a.Detail = a.At.UTC(), clip(a.Text, maxText), clip(a.Detail, maxDetail)
		a.Method, a.RequestID = clip(a.Method, 10), clip(a.RequestID, 64)
		out = append(out, a)
	}
	return out
}

func clip(s string, n int) string {
	// PostgreSQL no guarda el caracter nulo en text ni en jsonb.
	s = strings.ReplaceAll(s, "\x00", "")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	v := t.UTC()
	return &v
}
