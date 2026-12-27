//go:build integration

package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"
)

func (e *env) signup(body map[string]any) response {
	e.t.Helper()
	raw, _ := json.Marshal(body)
	return e.raw(http.MethodPost, "/api/v1/public/signups", nil, raw)
}

func (e *env) verifySignup(id, code string) response {
	e.t.Helper()
	raw, _ := json.Marshal(map[string]any{"code": code, "device": map[string]any{"id": "web-1", "platform": "web"}})
	return e.raw(http.MethodPost, "/api/v1/public/signups/"+id+"/verify", nil, raw)
}

// lastSignupEmail devuelve la plantilla y el codigo del ultimo correo.
func lastSignupEmail(t *testing.T, to string) (template, code string) {
	t.Helper()
	if err := testDB.Pool().QueryRow(context.Background(), `
		SELECT payload->>'template', coalesce(payload->'data'->>'Code', '') FROM shared.jobs
		WHERE type = 'send_email' AND payload->>'to' = $1 ORDER BY created_at DESC LIMIT 1`, to).Scan(&template, &code); err != nil {
		t.Fatal(err)
	}
	return template, code
}

func wrongCode(code string) string {
	if code == "000000" {
		return "000001"
	}
	return "000000"
}

func signupBody(company, email string) map[string]any {
	return map[string]any{"full_name": "Marta Díaz", "company": company, "email": email, "password": "una-clave-larga"}
}

// Registrarse crea la cuenta y la empresa solo con el codigo del correo, con
// 15 dias de prueba y los modulos del plan elegido.
func TestSignup(t *testing.T) {
	e := setup(t)
	body := signupBody("Casas del Lago", "marta@lago.example")
	body["plan_key"], body["timezone"] = "completo", "America/Toronto"
	res := e.signup(body)
	expect(t, res, http.StatusCreated)
	id := res.body["id"].(string)
	template, code := lastSignupEmail(t, "marta@lago.example")
	if template != "signup_code" || len(code) != 6 {
		t.Fatalf("correo: %s %q", template, code)
	}
	var tenants int
	count := func() int {
		if err := testDB.Pool().QueryRow(context.Background(), `SELECT count(*) FROM shared.tenants`).Scan(&tenants); err != nil {
			t.Fatal(err)
		}
		return tenants
	}
	if count() != 0 {
		t.Fatal("sin confirmar el correo no existe la empresa")
	}

	expect(t, e.verifySignup(id, wrongCode(code)), http.StatusUnprocessableEntity)
	res = e.verifySignup(id, code[:3]+" "+code[3:])
	expect(t, res, http.StatusOK)
	token, _ := res.body["access_token"].(string)
	if token == "" || res.body["status"] != "authenticated" {
		t.Fatalf("abre la sesion: %v", res.body)
	}
	expect(t, e.verifySignup(id, code), http.StatusNotFound)

	me := e.do(http.MethodGet, "/api/v1/auth/me", token, nil)
	expect(t, me, http.StatusOK)
	tenant := me.body["tenant"].(map[string]any)
	if tenant["name"] != "Casas del Lago" {
		t.Fatalf("empresa: %v", tenant)
	}
	settings := e.do(http.MethodGet, "/api/v1/tenants/"+tenant["id"].(string)+"/settings", token, nil)
	expect(t, settings, http.StatusOK)
	features := settings.body["features"].(map[string]any)
	if settings.body["currency"] != "USD" || settings.body["timezone"] != "America/Toronto" ||
		features["reservations"] != true || features["guest_chat"] != true || features["payroll"] != false || features["smart_locks"] != false {
		t.Fatalf("ajustes: %v", settings.body)
	}
	var plan, status string
	var trial time.Time
	if err := testDB.Pool().QueryRow(context.Background(), `
		SELECT p.key, s.status, s.trial_ends_at FROM shared.subscriptions s JOIN shared.plans p ON p.id = s.plan_id`).
		Scan(&plan, &status, &trial); err != nil {
		t.Fatal(err)
	}
	if left := time.Until(trial).Hours() / 24; plan != "completo" || status != "trialing" || left < 14.9 || left > 15.1 {
		t.Fatalf("prueba: %s %s %.1f dias", plan, status, left)
	}
	var kept bool
	if err := testDB.Pool().QueryRow(context.Background(),
		`SELECT bool_or(password_hash IS NOT NULL) FROM shared.signups`).Scan(&kept); err != nil || kept {
		t.Fatalf("la contraseña no se queda en el registro: %v %v", kept, err)
	}

	// La cuenta entra despues con su contrasena.
	expect(t, e.do(http.MethodPost, "/api/v1/auth/login", "", map[string]any{
		"email": "marta@lago.example", "password": "una-clave-larga", "device": map[string]any{"id": "web-1", "platform": "web"},
	}), http.StatusOK)

	// Otra empresa con el mismo nombre recibe otro identificador.
	res = e.signup(signupBody("Casas del Lago", "otra@lago.example"))
	expect(t, res, http.StatusCreated)
	_, code = lastSignupEmail(t, "otra@lago.example")
	expect(t, e.verifySignup(res.body["id"].(string), code), http.StatusOK)
	var slugs []string
	if err := testDB.Pool().QueryRow(context.Background(),
		`SELECT array_agg(slug ORDER BY slug) FROM shared.tenants`).Scan(&slugs); err != nil {
		t.Fatal(err)
	}
	if len(slugs) != 2 || slugs[0] != "casas_del_lago" || slugs[1] != "casas_del_lago_2" {
		t.Fatalf("identificadores: %v", slugs)
	}
}

// Un correo con cuenta recibe la misma respuesta, pero ningun codigo le sirve.
func TestSignupExistingAccount(t *testing.T) {
	e := setup(t)
	res := e.signup(signupBody("Otra", platformEmail))
	expect(t, res, http.StatusCreated)
	if res.body["id"] == "" || res.body["expires_at"] == nil || len(res.body) != 2 {
		t.Fatalf("la respuesta no distingue: %v", res.body)
	}
	if template, code := lastSignupEmail(t, platformEmail); template != "signup_existing" || code != "" {
		t.Fatalf("correo: %s %q", template, code)
	}
	expect(t, e.verifySignup(res.body["id"].(string), "123456"), http.StatusUnprocessableEntity)
}

// Cinco codigos equivocados cierran el registro; pedir demasiados da 429.
func TestSignupLimits(t *testing.T) {
	e := setup(t)
	res := e.signup(signupBody("Casas", "ana@casas.example"))
	expect(t, res, http.StatusCreated)
	id := res.body["id"].(string)
	_, code := lastSignupEmail(t, "ana@casas.example")
	for range 5 {
		expect(t, e.verifySignup(id, wrongCode(code)), http.StatusUnprocessableEntity)
	}
	expect(t, e.verifySignup(id, code), http.StatusNotFound)
	for range 4 {
		expect(t, e.signup(signupBody("Casas", "Ana@casas.example")), http.StatusCreated)
	}
	expect(t, e.signup(signupBody("Casas", "ana@casas.example")), http.StatusTooManyRequests)

	bad := signupBody("Casas", "luis@casas.example")
	bad["plan_key"] = "no_existe"
	expect(t, e.signup(bad), http.StatusUnprocessableEntity)
	bad = signupBody("Casas", "no-es-un-correo")
	expect(t, e.signup(bad), http.StatusUnprocessableEntity)
	bad = signupBody("   ", "luis@casas.example")
	expect(t, e.signup(bad), http.StatusUnprocessableEntity)

	// Uno vencido ya no sirve.
	res = e.signup(signupBody("Casas", "luis@casas.example"))
	expect(t, res, http.StatusCreated)
	_, code = lastSignupEmail(t, "luis@casas.example")
	e.svc.Signups.SetClock(func() time.Time { return time.Now().Add(16 * time.Minute) })
	expect(t, e.verifySignup(res.body["id"].(string), code), http.StatusNotFound)
}

// Varias personas confirman a la vez: todas entran, cada una a su empresa, sin
// interbloquearse al crear los schemas.
func TestSignupsAtTheSameTime(t *testing.T) {
	const people = 3
	e := setup(t)
	var ids, codes [people]string
	for i := range people {
		email := "persona" + strconv.Itoa(i) + "@lago.example"
		res := e.signup(signupBody("Casas del Lago", email))
		expect(t, res, http.StatusCreated)
		ids[i] = res.body["id"].(string)
		_, codes[i] = lastSignupEmail(t, email)
	}
	var results [people]response
	var wg sync.WaitGroup
	for i := range people {
		wg.Go(func() { results[i] = e.verifySignup(ids[i], codes[i]) })
	}
	wg.Wait()
	for _, res := range results {
		expect(t, res, http.StatusOK)
	}
	var slugs int
	if err := testDB.Pool().QueryRow(context.Background(), `SELECT count(DISTINCT slug) FROM shared.tenants`).Scan(&slugs); err != nil || slugs != people {
		t.Fatalf("empresas: %d %v", slugs, err)
	}
}
