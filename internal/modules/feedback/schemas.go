package feedback

import (
	"time"

	"github.com/google/uuid"

	"github.com/smorareqs/argos-service/internal/core/reqlog"
)

// Status es en que va una sugerencia.
type Status string

// Estados de una sugerencia.
const (
	StatusNew       Status = "new"
	StatusReviewing Status = "reviewing"
	StatusDone      Status = "done"
	StatusDismissed Status = "dismissed"
)

// Activity es algo que paso en la pantalla poco antes de escribir la
// sugerencia. Lo arma el cliente y nunca lleva lo que la persona escribio.
type Activity struct {
	_          struct{}  `additionalProperties:"true"`
	At         time.Time `json:"at"`
	Kind       string    `json:"kind" enum:"nav,click,http,error,notice" doc:"nav: cambio de pantalla; click: botón tocado; http: petición a la API; error: falla del cliente; notice: aviso de error que vio la persona."`
	Text       string    `json:"text" doc:"Ruta, texto del botón o mensaje."`
	Detail     string    `json:"detail,omitempty" doc:"Traza de la falla o respuesta de error de la API."`
	Method     string    `json:"method,omitempty"`
	Status     int       `json:"status,omitempty" doc:"Código HTTP; 0 si no hubo respuesta."`
	DurationMS int64     `json:"duration_ms,omitempty"`
	RequestID  string    `json:"request_id,omitempty" doc:"El X-Request-Id que mandó el cliente."`
}

// failed indica si la entrada es una falla.
func (a Activity) failed() bool {
	return a.Kind == "error" || (a.Kind == "http" && (a.Status == 0 || a.Status >= 400))
}

// Create es el cuerpo de POST /feedback.
type Create struct {
	_           struct{} `additionalProperties:"true"`
	Title       string   `json:"title" minLength:"1" maxLength:"120"`
	Description string   `json:"description" minLength:"1" maxLength:"4000"`
	Route       string   `json:"route,omitempty" doc:"Ruta donde estaba, con sus parámetros."`
	Screen      string   `json:"screen,omitempty" doc:"Nombre de la pantalla y, si había uno abierto, del panel o diálogo."`
	Platform    string   `json:"platform,omitempty" enum:"web,android,ios" default:"web"`
	Viewport    string   `json:"viewport,omitempty" doc:"Tamaño de la ventana, p. ej. 1440x900."`
	AppVersion  string   `json:"app_version,omitempty"`
	// ScreenshotFileID: sin captura la sugerencia tambien se guarda.
	ScreenshotFileID *uuid.UUID `json:"screenshot_file_id,omitempty" format:"uuid" doc:"Archivo subido con /files/presign-upload (module feedback, kind screenshot)."`
	Activity         []Activity `json:"activity,omitempty" doc:"Lo último que pasó, de lo más viejo a lo más nuevo. Se guardan las últimas 100 entradas; lo largo se recorta."`
}

// Created confirma que la sugerencia se guardo.
type Created struct {
	ID        uuid.UUID `json:"id" format:"uuid"`
	CreatedAt time.Time `json:"created_at"`
}

// Company es la empresa de donde viene.
type Company struct {
	ID      uuid.UUID `json:"id" format:"uuid"`
	Name    string    `json:"name"`
	LogoURL *string   `json:"logo_url" nullable:"true"`
}

// Author es quien la escribio.
type Author struct {
	ID    uuid.UUID `json:"id" format:"uuid"`
	Name  string    `json:"name"`
	Email string    `json:"email"`
}

// Read es una sugerencia en la lista de la consola.
type Read struct {
	ID            uuid.UUID  `json:"id" format:"uuid"`
	Title         string     `json:"title"`
	Description   string     `json:"description"`
	Status        Status     `json:"status" enum:"new,reviewing,done,dismissed"`
	Company       Company    `json:"company"`
	Author        *Author    `json:"author" doc:"null si la cuenta ya no existe."`
	Role          string     `json:"role" i18n:"text" doc:"Rol que tenía al escribirla."`
	Route         string     `json:"route"`
	Screen        string     `json:"screen"`
	Platform      string     `json:"platform"`
	Errors        int        `json:"errors" doc:"Fallas que hubo justo antes."`
	HasScreenshot bool       `json:"has_screenshot"`
	HandledBy     *string    `json:"handled_by" nullable:"true" doc:"Quien cambió el estado por última vez."`
	HandledAt     *time.Time `json:"handled_at" nullable:"true"`
	CreatedAt     time.Time  `json:"created_at"`
}

// Detail agrega lo que se junto solo.
type Detail struct {
	Read
	ScreenshotURL       *string        `json:"screenshot_url" nullable:"true" doc:"Firmada por 5 minutos."`
	ScreenshotExpiresAt *time.Time     `json:"screenshot_expires_at" nullable:"true" doc:"La captura se borra a los 90 días."`
	Viewport            string         `json:"viewport"`
	UserAgent           string         `json:"user_agent"`
	AppVersion          string         `json:"app_version"`
	Language            string         `json:"language"`
	Activity            []Activity     `json:"activity"`
	ServerLog           []reqlog.Entry `json:"server_log" doc:"Peticiones con error que vio el servidor en los 15 minutos anteriores."`
}

// Counts son las sugerencias en cada estado.
type Counts struct {
	New       int `json:"new" db:"new"`
	Reviewing int `json:"reviewing" db:"reviewing"`
	Done      int `json:"done" db:"done"`
	Dismissed int `json:"dismissed" db:"dismissed"`
}

// List es una pagina de sugerencias.
type List struct {
	Items      []Read  `json:"items"`
	NextCursor *string `json:"next_cursor" nullable:"true"`
	Counts     Counts  `json:"counts" doc:"Por estado, con el mismo filtro de empresa."`
}

// Update es el cuerpo de PATCH /platform/feedback/{id}.
type Update struct {
	_      struct{} `additionalProperties:"true"`
	Status Status   `json:"status" enum:"new,reviewing,done,dismissed"`
}

// Filter son los filtros de la lista.
type Filter struct {
	Status   Status
	TenantID *uuid.UUID
	Cursor   string
	Limit    int
}
