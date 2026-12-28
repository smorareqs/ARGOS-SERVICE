package i18n

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestFromHeader(t *testing.T) {
	for header, want := range map[string]Lang{
		"": Spanish, "en": English, "en-US,en;q=0.9,es;q=0.8": English, "es-GT,es;q=0.9,en;q=0.8": Spanish,
		"fr-FR, en;q=0.5": French, "fr": French, "pt-BR, en;q=0.5": English, "pt": Spanish, "es;q=0.2,EN;q=0.7": English, "en;q=x": Spanish, "*": Spanish,
	} {
		if got := FromHeader(header); got != want {
			t.Errorf("%q: %s, se esperaba %s", header, got, want)
		}
	}
}

func TestText(t *testing.T) {
	for es, want := range map[string]string{
		// exactas y desconocidas
		"La tarea no existe.":    "That task doesn't exist.",
		"Ana López":              "Ana López",
		"Una frase sin traducir": "Una frase sin traducir",
		// con huecos, por partes y con fechas
		"Nueva tarea: limpieza de salida":                                                                            "New task: check-out cleaning",
		"A-1 · Casa Azul · 26 nov 11:00–15:00":                                                                       "A-1 · Casa Azul · 26 Nov 11:00–15:00",
		"Limpieza de salida en A-1 · Casa ya no está en tu agenda":                                                   "Check-out cleaning at A-1 · Casa is no longer on your schedule",
		"Limpieza profunda en A-1 · Casa ahora es el 26 dic 11:00–15:00":                                             "Deep cleaning at A-1 · Casa is now on 26 Dec 11:00–15:00",
		"Repaso antes de llegada en A-1 · Casa ahora es el 26 dic 11:00–15:00: Cambió la salida de la reserva ARG-1": "Touch-up before arrival at A-1 · Casa is now on 26 Dec 11:00–15:00: The check-out for booking ARG-1 changed",
		"Limpieza de salida en A-1 · Casa del 3 ene: sin luz":                                                        "Check-out cleaning at A-1 · Casa on 3 Jan: sin luz",
		"A-1 · Casa · María la cerró; está lista para validar · Toallas: 2 de 3":                                     "A-1 · Casa · María closed it; it's ready to approve · Toallas: 2 of 3",
		"Luis · Toallas: faltan 1 (esperado 3, devolvió 2) · tarea #12":                                              "Luis · Toallas: 1 missing (expected 3, returned 2) · task #12",
		"Preventivo vencido: Limpieza · Cisterna, sin ubicación. Tocaba el 4 dic":                                    "Overdue preventive plan: Limpieza · Cisterna, no location. It was due on 4 Dec",
		"Bomba en CY-08C: fuera de servicio":                                                                         "Bomba at CY-08C: out of service",
		"Jabón: 0 de 10 unidades en Bodega central y 2 bodegas más":                                                  "Jabón: 0 of 10 unidades in Bodega central and 2 more storerooms",
		"Plan Operación · mensual · 1 dic 2026 al 31 dic 2026":                                                       "Operación plan · monthly · 1 Dec 2026 to 31 Dec 2026",
		"Se cruza con ARG-7K3P9Q de Ana López (5 dic al 8 dic).":                                                     "It overlaps ARG-7K3P9Q for Ana López (5 Dec to 8 Dec).",
		"El plan Inicio no incluye Cerraduras, Chat con huéspedes.":                                                  "The Inicio plan doesn't include Smart locks, Guest chat.",
		"Rol: Colaborador de limpieza":                                                                               "Role: Cleaner",
		"Quincena 16–31 dic 2026":                                                                                    "16–31 Dec 2026",
		"Noviembre 2026":                                                                                             "November 2026",
		"dic 2026":                                                                                                   "Dec 2026",
		"Período 28 nov – 12 dic 2026":                                                                               "28 Nov – 12 Dec 2026",
		"El canal falló (503). Se intenta de nuevo solo.":                                                            "The channel failed (503). It will try again on its own.",
		"Incidencia nueva · crítica":                                                                                 "New issue · critical",
		"#12 Preventivo: Bomba · CY-08C":                                                                             "#12 Preventive plan: Bomba · CY-08C",
		"Reprogramada para el 2026-12-24 de 11:00 a 15:00":                                                           "Rescheduled for 2026-12-24 from 11:00 to 15:00",
	} {
		if got := Text(English, es); got != want {
			t.Errorf("%q\n  dio %q\n  se esperaba %q", es, got, want)
		}
		if got := Text(Spanish, es); got != es {
			t.Errorf("en español no debe cambiar: %q", got)
		}
	}
}

// En frances: huecos con "de" ante vocal, meses con punto y el espacio que no se
// corta antes de los signos dobles.
func TestFrench(t *testing.T) {
	for es, want := range map[string]string{
		"La tarea no existe.":             "La tâche n'existe pas.",
		"Nueva tarea: limpieza de salida": "Nouvelle tâche : ménage de départ",
		"Limpieza profunda en A-1 · Casa ahora es el 26 dic 11:00–15:00": "Grand ménage (A-1 · Casa) passe au 26 déc. 11:00–15:00",
		"Limpieza de salida en A-1 · Casa del 3 ene: sin luz":            "Ménage de départ (A-1 · Casa) du 3 janv. : sin luz",
		"Ana López (5 dic al 8 dic)":                                     "Ana López (5 déc. au 8 déc.)",
		"ARG-7K3P9Q de Ana López (5 dic al 8 dic)":                       "ARG-7K3P9Q d'Ana López (5 déc. au 8 déc.)",
		"ARG-7K3P9Q de Marta Ruiz (5 dic al 8 dic)":                      "ARG-7K3P9Q de Marta Ruiz (5 déc. au 8 déc.)",
		"Vence el 5 dic.": "Échéance le 5 déc.",
		"Vence el 5 dic. Revisa el método de pago para evitar la suspensión.": "Échéance le 5 déc. Vérifiez le moyen de paiement pour éviter la suspension.",
		"Jabón: 0 de 10 unidades en Bodega central y 2 bodegas más":           "Jabón : 0 unidades sur 10 dans Bodega central et 2 entrepôts de plus",
		"Quincena 16–31 dic 2026":                                             "Quinzaine 16–31 déc. 2026",
		"Diciembre 2026":                                                      "Décembre 2026",
		"Agosto 2026":                                                         "Août 2026",
		"Nota del 5 dic.":                                                     "Nota del 5 déc.",
		"1 de noviembre de 2026 a las 14:05":                                  "1er novembre 2026 à 14:05",
		"del 16 de mayo de 2026 al 30 mayo":                                   "del 16 mai 2026 al 30 mayo",
		"Plan Inicio · mensual · 1 dic al 31 dic":                             "Forfait Inicio · mensuel · 1 déc. au 31 déc.",
	} {
		if got := Text(French, es); got != want {
			t.Errorf("%q\n  dio %q\n  se esperaba %q", es, got, want)
		}
	}
}

func TestAuto(t *testing.T) {
	for es, want := range map[string]string{
		"Preventivo: Limpieza de cisterna": "Preventive plan: Limpieza de cisterna",
		"Resuelta al cerrar la tarea #12.": "Resolved when task #12 was closed.",
		"Mantenimiento":                    "Mantenimiento", // lo pudo escribir una persona
		"El huésped pide toallas":          "El huésped pide toallas",
	} {
		if got := Auto(English, es); got != want {
			t.Errorf("%q: %q, se esperaba %q", es, got, want)
		}
	}
}

func TestKeep(t *testing.T) {
	stored := "Directo"
	shown := Auto(English, stored)
	if shown != "Direct" {
		t.Fatalf("Auto: %q", shown)
	}
	for _, c := range [][2]string{{"Direct", stored}, {" Direct ", stored}, {"Directo", stored}, {"Web", "Web"}} {
		if got := Keep(stored, shown, &c[0]); *got != c[1] {
			t.Errorf("Keep(%q) = %q", c[0], *got)
		}
	}
	if Keep(stored, shown, nil) != nil {
		t.Error("un campo que no se envio sigue sin enviarse")
	}
}

func TestValue(t *testing.T) {
	type item struct {
		Name  string
		Label string `i18n:"text"`
	}
	type base struct {
		Note *string `i18n:"auto"`
	}
	type page struct {
		base2 int
		base
		Items  []item
		ByKey  map[string]item
		First  *item
		Lines  []string       `i18n:"text"`
		Data   map[string]any `i18n:"auto"`
		Any    any
		Same   []string
		Parent *page
	}
	note := "Preventivo: Bomba"
	in := page{
		base: base{Note: &note}, base2: 7,
		Items: []item{{Name: "Alertas", Label: "Alertas"}}, ByKey: map[string]item{"a": {Label: "Stock bajo"}},
		First: &item{Label: "Alertas"}, Lines: []string{"Stock bajo"}, Same: []string{"Alertas"},
		Data: map[string]any{"reason": "Se canceló la reserva ARG-1", "n": 3}, Any: item{Label: "Alertas"},
		Parent: &page{Lines: []string{"Alertas"}},
	}
	copyOf := in
	out := Value(English, in).(page)
	if out.Items[0] != (item{Name: "Alertas", Label: "Alerts"}) || out.ByKey["a"].Label != "Low stock" || out.First.Label != "Alerts" ||
		out.Lines[0] != "Low stock" || out.Same[0] != "Alertas" || out.Any.(item).Label != "Alerts" || out.base2 != 7 ||
		out.Data["reason"] != "Booking ARG-1 was cancelled" || out.Data["n"] != 3 || out.Parent.Lines[0] != "Alerts" {
		t.Errorf("mal traducido: %+v", out)
	}
	if !reflect.DeepEqual(in, copyOf) || in.Items[0].Label != "Alertas" || in.Lines[0] != "Stock bajo" ||
		in.Data["reason"] != "Se canceló la reserva ARG-1" || in.First.Label != "Alertas" {
		t.Error("el valor original no debe cambiar")
	}
	if got := Value(Spanish, in).(page); got.Items[0].Label != "Alertas" {
		t.Error("en español no cambia")
	}
	if Value(English, nil) != nil {
		t.Error("nil sigue siendo nil")
	}
}

// Los huecos de la traduccion son los mismos que los de la frase, y todos los
// idiomas traducen las mismas.
func TestHoles(t *testing.T) {
	for _, m := range []map[string]string{en, enAuto, fr, frAuto} {
		for es, out := range m {
			if a, b := len(holeRe.FindAllString(es, -1)), len(holeRe.FindAllString(out, -1)); a != b || out == "" {
				t.Errorf("%q tiene %d huecos y su traduccion %d", es, a, b)
			}
		}
	}
	for _, pair := range [][2]map[string]string{{en, fr}, {fr, en}, {enAuto, frAuto}, {frAuto, enAuto}} {
		for es := range pair[0] {
			if _, ok := pair[1][es]; !ok {
				t.Errorf("%q no esta en todos los idiomas", es)
			}
		}
	}
}

var verbRe = regexp.MustCompile(`%[-+# 0]*\d*(?:\.\d+)?([a-zA-Z])`)

// sentence arma un ejemplo de la frase: literales, + y Sprintf con un valor de
// relleno en cada hueco.
func sentence(e ast.Expr) (string, bool) {
	switch v := e.(type) {
	case *ast.BasicLit:
		s, err := strconv.Unquote(v.Value)
		return s, err == nil
	case *ast.BinaryExpr:
		a, okA := sentence(v.X)
		b, okB := sentence(v.Y)
		if !okA {
			a = "3 dic"
		}
		if !okB {
			b = "3 dic"
		}
		return a + b, okA || okB
	case *ast.CallExpr:
		if f, ok := v.Fun.(*ast.SelectorExpr); ok && f.Sel.Name == "Sprintf" {
			s, ok := sentence(v.Args[0])
			return verbRe.ReplaceAllStringFunc(s, func(verb string) string {
				if verb[len(verb)-1] == 'd' {
					return "3"
				}
				return "3 dic"
			}), ok
		}
	}
	return "", false
}

// Todo mensaje de error y todo aviso escrito en el codigo tiene traduccion. Si
// falla, agrega la frase a en.go y a los demas idiomas.
func TestEveryMessageIsTranslated(t *testing.T) {
	seen := 0
	check := func(fset *token.FileSet, e ast.Expr) {
		s, ok := sentence(e)
		if !ok || !strings.ContainsAny(strings.ReplaceAll(s, "3 dic", ""), "abcdefghijklmnopqrstuvwxyz") {
			return
		}
		seen++
		for l, d := range dicts {
			if _, ok := d.all.lookup(d, s); !ok {
				t.Errorf("%s: falta traducir a %q: %q", fset.Position(e.Pos()), l, s)
			}
		}
	}
	err := filepath.WalkDir("../..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.CallExpr:
				f, ok := v.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if x, isIdent := f.X.(*ast.Ident); isIdent && x.Name == "apperr" && f.Sel.Name == "New" && len(v.Args) == 2 {
					check(fset, v.Args[1])
				}
				if f.Sel.Name == "WithMessage" && len(v.Args) == 1 {
					check(fset, v.Args[0])
				}
			case *ast.CompositeLit:
				if name := typeName(v.Type); name != "Notice" && name != "Raise" && name != "CheckoutResult" && name != "GuestLock" {
					return true
				}
				for _, el := range v.Elts {
					if kv, ok := el.(*ast.KeyValueExpr); ok {
						if k, ok := kv.Key.(*ast.Ident); ok && (k.Name == "Title" || k.Name == "Body" || k.Name == "Message") {
							check(fset, kv.Value)
						}
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen < 400 {
		t.Errorf("solo se revisaron %d mensajes: la busqueda dejo de encontrarlos", seen)
	}
}

func typeName(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.SelectorExpr:
		return v.Sel.Name
	}
	return ""
}
