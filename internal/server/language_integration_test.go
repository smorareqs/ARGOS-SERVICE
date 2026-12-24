//go:build integration

package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/smorareqs/argos-service/internal/app"
	"github.com/smorareqs/argos-service/internal/core/jobs"
	"github.com/smorareqs/argos-service/internal/core/mail"
	"github.com/smorareqs/argos-service/internal/testutil"
)

// Idiomas (2026-12-23): los textos del servidor salen en el idioma de
// Accept-Language; los push, el socket y los correos, en el de la cuenta.

// fakeMail guarda el ultimo correo de cada direccion.
type fakeMail map[string]mail.Message

func (f fakeMail) Send(_ context.Context, _ string, m mail.Message) error {
	f[m.To] = m
	return nil
}

// runJobs corre con el worker real lo que haya en la cola y devuelve los correos.
func (e *env) runJobs() fakeMail {
	e.t.Helper()
	box := fakeMail{}
	mailer, err := mail.NewService(box, "ARGOS <no-reply@argos.gt>")
	if err != nil {
		e.t.Fatal(err)
	}
	worker := jobs.NewWorker(testDB, app.NewJobRegistry(e.svc, mailer), testutil.Logger, 1)
	for {
		ran, err := worker.RunOne(context.Background())
		if err != nil {
			e.t.Fatal(err)
		}
		if !ran {
			return box
		}
	}
}

func TestLanguage(t *testing.T) {
	e := setup(t)
	o := e.ops()
	push := &fakePush{}
	e.svc.Notifications.SetPush(push)

	// Errores: sin cabecera en espanol; con ella, en su idioma.
	wrong := map[string]any{"email": "ana@garrent.gt", "password": "otra", "device": device}
	for lang, want := range map[string]string{
		"": "Correo o contraseña incorrectos.", "es-GT,es;q=0.9,en;q=0.5": "Correo o contraseña incorrectos.",
		"en-US,en;q=0.9,es;q=0.8": "Wrong email or password.", "fr-FR,fr;q=0.9": "E-mail ou mot de passe incorrect.",
		"pt": "Correo o contraseña incorrectos.",
	} {
		e.lang = lang
		res := e.do(http.MethodPost, "/api/v1/auth/login", "", wrong)
		expect(t, res, http.StatusUnauthorized)
		if res.body["detail"] != want {
			t.Errorf("%q: %v", lang, res.body["detail"])
		}
	}
	e.lang = "en"
	res := e.do(http.MethodPost, "/api/v1/properties", o.admin, map[string]any{"code": "!", "name": "Casa", "type": "house"})
	expect(t, res, http.StatusUnprocessableEntity)
	res = e.do(http.MethodPost, "/api/v1/auth/password/change", o.admin, map[string]any{"current_password": "no-es-esta", "new_password": "Nueva.2026"})
	expect(t, res, http.StatusUnprocessableEntity)
	if first := res.body["errors"].([]any)[0].(map[string]any); first["message"] != "The current password isn't right." || first["location"] != "body.current_password" {
		t.Errorf("error de campo: %v", first)
	}

	// La cuenta empieza sin idioma; se elige en el perfil y se valida.
	me := e.do(http.MethodGet, "/api/v1/auth/me", o.admin, nil)
	expect(t, me, http.StatusOK)
	if lang, ok := me.body["user"].(map[string]any)["language"]; !ok || lang != nil {
		t.Errorf("idioma sin elegir: %v", lang)
	}
	if role := me.body["role"].(map[string]any)["name"]; role != "Administrator" {
		t.Errorf("rol del sistema: %v", role)
	}
	expect(t, e.do(http.MethodPatch, "/api/v1/auth/me", o.admin, map[string]any{"language": "pt"}), http.StatusUnprocessableEntity)
	for _, token := range []string{o.admin, o.cleaner} {
		res = e.do(http.MethodPatch, "/api/v1/auth/me", token, map[string]any{"language": "en"})
		expect(t, res, http.StatusOK)
		if res.body["language"] != "en" {
			t.Errorf("idioma guardado: %v", res.body)
		}
	}
	// Cambiar otra cosa no toca el idioma.
	res = e.do(http.MethodPatch, "/api/v1/auth/me", o.cleaner, map[string]any{"phone": "5555-1234"})
	expect(t, res, http.StatusOK)
	if res.body["language"] != "en" || res.body["phone"] != "5555-1234" {
		t.Errorf("el idioma se perdio: %v", res.body)
	}

	// Una tarea a Maria (en) y otra a Luis (sin idioma): bandeja, push y correo.
	p1 := o.property("TB-504", nil)
	o.assign(p1, "maria@garrent.gt")
	for _, token := range []string{o.cleaner, o.maint} {
		expect(t, e.do(http.MethodPost, "/api/v1/devices", token, map[string]any{"token": "tok-" + token[len(token)-8:], "platform": "android"}), http.StatusNoContent)
	}
	for kind, who := range map[string]string{"checkout_cleaning": "maria@garrent.gt", "maintenance": "luis@garrent.gt"} {
		o.assign(p1, who)
		expect(t, e.do(http.MethodPost, "/api/v1/tasks", o.super, map[string]any{
			"type": kind, "property_id": p1, "date": today(), "start": "11:00", "end": "15:00", "assignee_id": o.ids[who].String(),
		}), http.StatusCreated)
	}
	mails := e.runJobs()
	titles := map[string]bool{}
	for _, m := range push.sent {
		titles[m.Title] = true
	}
	if !titles["New task: check-out cleaning"] || !titles["Nueva tarea: mantenimiento"] || len(titles) != 2 {
		t.Errorf("push: %v", titles)
	}
	if m := mails["maria@garrent.gt"]; m.Subject != "New task: check-out cleaning · Garrent" || !strings.Contains(m.Text, "Open it in ARGOS") {
		t.Errorf("correo en ingles: %q", m.Subject)
	}
	if m := mails["luis@garrent.gt"]; m.Subject != "Nueva tarea: mantenimiento · Garrent" || !strings.Contains(m.Text, "Ábrelo en ARGOS") {
		t.Errorf("correo en espanol: %q", m.Subject)
	}

	// La bandeja y la historia de la tarea se leen en el idioma de la peticion.
	for lang, want := range map[string][2]string{
		"en": {"New task: check-out cleaning", "Assigned to "}, "es": {"Nueva tarea: limpieza de salida", "Asignada a "},
		"fr": {"Nouvelle tâche : ménage de départ", "Attribuée à "},
	} {
		e.lang = lang
		inbox := e.do(http.MethodGet, "/api/v1/notifications", o.cleaner, nil)
		expect(t, inbox, http.StatusOK)
		if got := items(inbox)[0]["title"]; got != want[0] {
			t.Errorf("%s: bandeja %v", lang, got)
		}
		list := e.do(http.MethodGet, "/api/v1/tasks?date="+today(), o.cleaner, nil)
		expect(t, list, http.StatusOK)
		raw, _ := json.Marshal(list.body)
		if !strings.Contains(string(raw), want[1]) {
			t.Errorf("%s: historia sin %q: %s", lang, want[1], raw)
		}
	}

	// Lo del servidor que se puede editar: guardar el formulario en ingles no
	// cambia el nombre de los demas, y la bitacora tambien se traduce.
	e.lang = "en"
	channels := e.do(http.MethodGet, "/api/v1/channels", o.admin, nil)
	expect(t, channels, http.StatusOK)
	direct := map[string]any{}
	for _, c := range items(channels) {
		if c["kind"] == "direct" {
			direct = c
		}
	}
	if direct["name"] != "Direct" {
		t.Fatalf("canal en ingles: %v", direct["name"])
	}
	expect(t, e.do(http.MethodPatch, "/api/v1/channels/"+direct["id"].(string), o.admin,
		map[string]any{"name": "Direct", "default_deposit_amount": 900}), http.StatusOK)
	for lang, want := range map[string]string{"en": "Direct", "es": "Directo", "fr": "Direct"} {
		e.lang = lang
		log := e.do(http.MethodGet, "/api/v1/audit?entity=booking_channel", o.admin, nil)
		expect(t, log, http.StatusOK)
		if got := items(log)[0]; got["entity_label"] != want || got["action"] != "channel.updated" {
			t.Errorf("%s: bitacora %v", lang, got)
		}
	}

	// Recuperar la contrasena: idioma de la cuenta; si no eligio, el de la pagina.
	e.lang = "en"
	expect(t, e.do(http.MethodPost, "/api/v1/auth/password/forgot", "", map[string]any{"email": "jorge@garrent.gt"}), http.StatusAccepted)
	e.lang = ""
	expect(t, e.do(http.MethodPost, "/api/v1/auth/password/forgot", "", map[string]any{"email": "maria@garrent.gt"}), http.StatusAccepted)
	expect(t, e.do(http.MethodPost, "/api/v1/auth/password/forgot", "", map[string]any{"email": "sofia@garrent.gt"}), http.StatusAccepted)
	res = e.do(http.MethodPatch, "/api/v1/auth/me", o.admin, map[string]any{"language": "fr"})
	expect(t, res, http.StatusOK)
	expect(t, e.do(http.MethodPost, "/api/v1/auth/password/forgot", "", map[string]any{"email": "ana@garrent.gt"}), http.StatusAccepted)
	mails = e.runJobs()
	for email, want := range map[string]string{
		"ana@garrent.gt":   "Réinitialisez votre mot de passe ARGOS",
		"jorge@garrent.gt": "Reset your ARGOS password", "maria@garrent.gt": "Reset your ARGOS password", "sofia@garrent.gt": "Restablece tu contraseña de ARGOS",
	} {
		if got := mails[email].Subject; got != want {
			t.Errorf("%s: %q", email, got)
		}
	}
}
