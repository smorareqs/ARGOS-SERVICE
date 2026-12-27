package mail

import (
	"context"
	"strings"
	"testing"

	"github.com/smorareqs/argos-service/internal/core/i18n"
)

type captureSender struct{ last Message }

func (c *captureSender) Send(_ context.Context, _ string, m Message) error {
	c.last = m
	return nil
}

func TestRenderTemplates(t *testing.T) {
	sender := &captureSender{}
	svc, err := NewService(sender, "ARGOS <no-reply@argos.gt>")
	if err != nil {
		t.Fatal(err)
	}
	data := map[string]any{
		"InviterName": "Ana López", "TenantName": "Garrent", "RoleName": "Supervisor",
		"Link": "http://localhost:4200/invitacion?token=abc", "ExpiresOn": "28 de noviembre",
		"Message": "<script>alert(1)</script>",
	}
	if err := svc.Send(context.Background(), i18n.Spanish, "jorge@garrent.gt", TemplateInvitation, data); err != nil {
		t.Fatal(err)
	}
	m := sender.last
	if m.Subject != "Ana López te invitó a Garrent en ARGOS" {
		t.Errorf("asunto: %q", m.Subject)
	}
	if !strings.Contains(m.HTML, `href="http://localhost:4200/invitacion?token=abc"`) {
		t.Error("el HTML debe llevar el enlace")
	}
	if strings.Contains(m.HTML, "<script>") {
		t.Error("el mensaje del invitador debe ir escapado en el HTML")
	}
	if !strings.Contains(m.Text, "http://localhost:4200/invitacion?token=abc") {
		t.Error("el texto plano debe llevar el enlace")
	}

	for _, name := range []string{TemplatePasswordReset, TemplatePasswordChanged} {
		if _, err := svc.Render(i18n.Spanish, "x@y.gt", name, map[string]any{"Name": "Ana", "Link": "http://l", "Minutes": 60, "When": "hoy"}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := svc.Render(i18n.Spanish, "x@y.gt", "no_existe", nil); err == nil {
		t.Error("una plantilla desconocida debe fallar")
	}
}

func TestReservationTemplates(t *testing.T) {
	svc, err := NewService(&captureSender{}, "ARGOS <no-reply@argos.gt>")
	if err != nil {
		t.Fatal(err)
	}
	stay := func() map[string]any {
		return map[string]any{
			"TenantName": "Garrent", "GuestName": "Lucía", "Code": "ARG-7K3P9Q", "PropertyName": "Torre Botánica 1102",
			"Place": "Torre Botánica 1102 · Zona 10", "CheckIn": "sábado 5 de diciembre", "CheckOut": "martes 8 de diciembre",
			"CheckInTime": "15:00", "CheckOutTime": "11:00", "Nights": 3, "Instructions": "Pide la llave en recepción.",
			"AppCode": "482913", "AppLink": "argos://guest?token=x",
		}
	}
	for _, name := range []string{TemplateReservationConfirmed, TemplateReservationReminder, TemplateReservationCancelled} {
		m, err := svc.Render(i18n.Spanish, "lucia@correo.com", name, stay())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.Contains(m.Subject, "ARG-7K3P9Q") && !strings.Contains(m.Subject, "Torre Botánica 1102") {
			t.Errorf("%s: asunto %q", name, m.Subject)
		}
		if !strings.Contains(m.HTML, "ARG-7K3P9Q") || !strings.Contains(m.Text, "ARG-7K3P9Q") {
			t.Errorf("%s: falta el código de la reserva", name)
		}
	}
	confirmed, _ := svc.Render(i18n.Spanish, "lucia@correo.com", TemplateReservationConfirmed, stay())
	if !strings.Contains(confirmed.HTML, "482913") || !strings.Contains(confirmed.HTML, "Pide la llave") {
		t.Error("la confirmación debe llevar el código de la app y las instrucciones")
	}
	for kind, subject := range map[string]string{
		"received": "Recibimos tu depósito · ARG-7K3P9Q", "returned": "Te devolvimos tu depósito · ARG-7K3P9Q",
		"retained": "Movimiento en tu depósito · ARG-7K3P9Q",
	} {
		data := stay()
		data["Kind"], data["Amount"], data["Balance"], data["HasBalance"] = kind, "Q 1,200.00", "Q 0.00", false
		m, err := svc.Render(i18n.Spanish, "lucia@correo.com", TemplateDepositUpdate, data)
		if err != nil {
			t.Fatalf("depósito %s: %v", kind, err)
		}
		if m.Subject != subject || !strings.Contains(m.HTML, "Q 1,200.00") {
			t.Errorf("depósito %s: asunto %q", kind, m.Subject)
		}
	}
}

// Cada plantilla del equipo tiene su version en cada idioma y sus datos se
// traducen; las del huesped, que no tiene idioma, salen en espanol.
func TestTemplatesByLanguage(t *testing.T) {
	svc, err := NewService(&captureSender{}, "ARGOS <no-reply@argos.gt>")
	if err != nil {
		t.Fatal(err)
	}
	data := map[string]any{
		"Name": "Ana", "TenantName": "Garrent", "Link": "http://l", "InviterName": "El equipo de ARGOS", "RoleName": "Ama de llaves",
		"ExpiresOn": "28 de noviembre de 2026", "Message": "Hola, 5 dic", "Minutes": 60, "When": "21 de noviembre de 2026 a las 14:05",
		"Title": "Nueva tarea: limpieza de salida", "Body": "A-1 · Casa · 26 nov 11:00–15:00", "Period": "Quincena 16–30 nov 2026",
		"Range": "del 16 de noviembre de 2026 al 30 de noviembre de 2026", "Net": "Q 1,200.00", "TypeLabel": "una suspensión",
		"Date": "3 de noviembre de 2026", "Suspension": true, "SuspensionFrom": "4 de noviembre de 2026", "SuspensionTo": "5 de noviembre de 2026",
		"Summary": "emitimos la factura ARG-2026-000001 por Q 690.00.", "Lines": []any{"Vence el 5 dic 2026."},
		"FullName": "Marta Diaz", "Company": "Casas del Lago", "Email": "marta@lago.gt", "Phone": "5555", "Properties": "11-50", "Guest": "Lucía", "Property": "A-1 · Casa", "Nights": "3 noches", "Code": "ARG-7K3P9Q", "KeyName": "Sitio", "TrialDays": 15,
	}
	for lang, subjects := range map[i18n.Lang]map[string]string{
		i18n.English: {
			TemplateInvitation:           "The ARGOS team invited you to Garrent on ARGOS",
			TemplatePasswordReset:        "Reset your ARGOS password",
			TemplatePasswordChanged:      "Your ARGOS password changed",
			"notification":               "New task: check-out cleaning · Garrent",
			TemplatePayslipAvailable:     "Your payslip for 16–30 Nov 2026 is ready",
			TemplateDisciplinaryNotice:   "You have a disciplinary action to read · Garrent",
			TemplateBillingNotice:        "New task: check-out cleaning · Garrent",
			TemplateReservationRequested: "Booking to confirm: A-1 · Casa, from 16 November 2026 to 30 November 2026",
			TemplateDemoRequest:          "Demo request: Casas del Lago",
			TemplateSignupCode:           "ARG-7K3P9Q is your ARGOS code",
			TemplateSignupExisting:       "You already have an ARGOS account",
		},
		i18n.French: {
			TemplateInvitation:           "L'équipe ARGOS vous invite à rejoindre Garrent sur ARGOS",
			TemplatePasswordReset:        "Réinitialisez votre mot de passe ARGOS",
			TemplatePasswordChanged:      "Votre mot de passe ARGOS a changé",
			"notification":               "Nouvelle tâche : ménage de départ · Garrent",
			TemplatePayslipAvailable:     "Votre bulletin est prêt · Quinzaine 16–30 nov. 2026",
			TemplateDisciplinaryNotice:   "Vous avez une mesure disciplinaire à lire · Garrent",
			TemplateBillingNotice:        "Nouvelle tâche : ménage de départ · Garrent",
			TemplateReservationRequested: "Réservation à confirmer : A-1 · Casa, du 16 novembre 2026 au 30 novembre 2026",
			TemplateDemoRequest:          "Demande de démo : Casas del Lago",
		},
	} {
		for name, want := range subjects {
			m, err := svc.Render(lang, "x@y.gt", name, data)
			if err != nil {
				t.Fatalf("%s %s: %v", lang, name, err)
			}
			if m.Subject != want {
				t.Errorf("%s %s: asunto %q", lang, name, m.Subject)
			}
			for _, es := range []string{"Hola ", " el ", "contraseña", "noviembre", "Vence", "noches", `lang="es"`} {
				if strings.Contains(strings.ReplaceAll(m.HTML+m.Text, "Hola, 5 dic", ""), es) {
					t.Errorf("%s %s: queda %q en español", lang, name, es)
				}
			}
		}
		invite, _ := svc.Render(lang, "x@y.gt", TemplateInvitation, data)
		if !strings.Contains(invite.Text, "Hola, 5 dic") {
			t.Errorf("%s: el mensaje de quien invita no se traduce", lang)
		}
	}
	guest, err := svc.Render(i18n.English, "x@y.gt", TemplateReservationCancelled, map[string]any{"GuestName": "Lucía", "Code": "ARG-1"})
	if err != nil || !strings.Contains(guest.HTML, `lang="es"`) {
		t.Errorf("el correo del huésped va en español: %v", err)
	}
}
