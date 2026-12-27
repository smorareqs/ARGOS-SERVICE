// Package mail envia correos transaccionales (invitaciones, recuperacion de
// contrasena, avisos de seguridad) a partir de plantillas embebidas.
//
// Los servicios no envian directamente: encolan un trabajo `send_email`
// (internal/core/jobs) en la misma transaccion que el cambio que lo origina, y
// el worker llama a Service.Send. En local y testing el Sender escribe el
// correo al log y a un archivo HTML; en despliegue usa Amazon SES.
package mail

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	htmltemplate "html/template"
	"io/fs"
	"path"
	"strings"
	texttemplate "text/template"

	"github.com/smorareqs/argos-service/internal/core/i18n"
)

//go:embed templates
var templatesFS embed.FS

// Plantillas disponibles. Cada una tiene templates/<nombre>.html (cuerpo HTML,
// dentro de layout.html) y templates/<nombre>.txt (asunto y texto plano), en
// espanol. Las traducidas estan en templates/<idioma>/ con el mismo nombre; las
// de los huespedes van solo en espanol.
const (
	TemplateInvitation      = "invitation"
	TemplatePasswordReset   = "password_reset"
	TemplatePasswordChanged = "password_changed"
	// Fase 4 (reservas): correos al huesped.
	TemplateReservationConfirmed = "reservation_confirmed"
	TemplateReservationReminder  = "reservation_reminder"
	TemplateReservationCancelled = "reservation_cancelled"
	TemplateDepositUpdate        = "deposit_update"
	// Fase 5 (RRHH): boleta lista y accion disciplinaria por leer.
	TemplatePayslipAvailable   = "payslip_available"
	TemplateDisciplinaryNotice = "disciplinary_notice"
	// Fase 6 (Persona A).
	TemplateBillingNotice        = "billing_notice"
	TemplateReservationRequested = "reservation_requested"
	// Solicitud de demo de la pagina publica (a la plataforma).
	TemplateDemoRequest = "demo_request"
	// Registro desde la pagina publica: el codigo, o el aviso de que ese correo
	// ya tiene cuenta.
	TemplateSignupCode     = "signup_code"
	TemplateSignupExisting = "signup_existing"
)

// ErrUnknownTemplate indica una plantilla que no existe.
var ErrUnknownTemplate = errors.New("plantilla de correo desconocida")

// Message es un correo listo para enviar.
type Message struct {
	To      string
	Subject string
	HTML    string
	Text    string
	// Template es el nombre de la plantilla de origen (solo para registro).
	Template string
}

// Sender entrega un mensaje.
type Sender interface {
	Send(ctx context.Context, from string, m Message) error
}

// Service renderiza plantillas y entrega los correos.
type Service struct {
	sender Sender
	from   string
	// Por idioma y nombre de plantilla.
	templates map[i18n.Lang]map[string]templatePair
}

type templatePair struct {
	html *htmltemplate.Template
	text *texttemplate.Template
}

// serverText son los datos de las plantillas que escribe el servidor en
// espanol (los demas son nombres, enlaces o mensajes de las personas).
var serverText = map[string]bool{
	"Title": true, "Body": true, "Summary": true, "Lines": true, "RoleName": true, "InviterName": true,
	"ExpiresOn": true, "When": true, "Date": true, "Period": true, "Range": true, "Nights": true,
	"TypeLabel": true, "SuspensionFrom": true, "SuspensionTo": true,
}

// NewService carga las plantillas embebidas.
func NewService(sender Sender, from string) (*Service, error) {
	s := &Service{sender: sender, from: from, templates: map[i18n.Lang]map[string]templatePair{}}
	for lang, dir := range map[i18n.Lang]string{i18n.Spanish: "templates", i18n.English: "templates/en", i18n.French: "templates/fr"} {
		set, err := loadTemplates(dir)
		if err != nil {
			return nil, err
		}
		s.templates[lang] = set
	}
	return s, nil
}

func loadTemplates(dir string) (map[string]templatePair, error) {
	names, err := fs.Glob(templatesFS, dir+"/*.txt")
	if err != nil {
		return nil, err
	}
	set := map[string]templatePair{}
	for _, file := range names {
		name := strings.TrimSuffix(path.Base(file), ".txt")
		txt, err := texttemplate.ParseFS(templatesFS, file)
		if err != nil {
			return nil, fmt.Errorf("plantilla %s: %w", file, err)
		}
		html, err := htmltemplate.New(name).Funcs(htmltemplate.FuncMap{"dict": dict}).
			ParseFS(templatesFS, dir+"/layout.html", dir+"/"+name+".html")
		if err != nil {
			return nil, fmt.Errorf("plantilla %s/%s.html: %w", dir, name, err)
		}
		set[name] = templatePair{html: html, text: txt}
	}
	return set, nil
}

// localize devuelve data con los textos del servidor en el idioma l.
func localize(l i18n.Lang, data map[string]any) map[string]any {
	out := make(map[string]any, len(data))
	for k, v := range data {
		if serverText[k] {
			switch t := v.(type) {
			case string:
				v = i18n.Text(l, t)
			case []any: // []string despues de pasar por la cola (JSON)
				lines := make([]any, len(t))
				for i, line := range t {
					if s, ok := line.(string); ok {
						line = i18n.Text(l, s)
					}
					lines[i] = line
				}
				v = lines
			}
		}
		out[k] = v
	}
	return out
}

// Render arma el mensaje de la plantilla con data en el idioma l. Una plantilla
// sin traduccion (las del huesped) sale entera en espanol.
func (s *Service) Render(l i18n.Lang, to, template string, data map[string]any) (Message, error) {
	pair, ok := s.templates[l][template]
	if !ok {
		l = i18n.Default
		if pair, ok = s.templates[l][template]; !ok {
			return Message{}, fmt.Errorf("%w: %s", ErrUnknownTemplate, template)
		}
	}
	data = localize(l, data)
	var subject, text, html bytes.Buffer
	if err := pair.text.ExecuteTemplate(&subject, "subject", data); err != nil {
		return Message{}, err
	}
	if err := pair.text.ExecuteTemplate(&text, "text", data); err != nil {
		return Message{}, err
	}
	if err := pair.html.ExecuteTemplate(&html, "layout", data); err != nil {
		return Message{}, err
	}
	return Message{
		To: to, Subject: strings.TrimSpace(subject.String()), Text: strings.TrimSpace(text.String()) + "\n",
		HTML: html.String(), Template: template,
	}, nil
}

// dict arma un mapa a partir de pares clave-valor (para pasar datos a
// subplantillas como "button").
func dict(pairs ...any) (map[string]any, error) {
	if len(pairs)%2 != 0 {
		return nil, errors.New("dict espera pares clave-valor")
	}
	out := make(map[string]any, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		key, ok := pairs[i].(string)
		if !ok {
			return nil, errors.New("las claves de dict son texto")
		}
		out[key] = pairs[i+1]
	}
	return out, nil
}

// Send renderiza y entrega el correo.
func (s *Service) Send(ctx context.Context, l i18n.Lang, to, template string, data map[string]any) error {
	m, err := s.Render(l, to, template, data)
	if err != nil {
		return err
	}
	return s.sender.Send(ctx, s.from, m)
}
