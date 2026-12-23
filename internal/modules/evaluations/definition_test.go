package evaluations

import (
	"errors"
	"slices"
	"testing"

	"github.com/smorareqs/argos-service/internal/core/apperr"
)

func template(t *testing.T, key string) EvaluationDefinition {
	t.Helper()
	list, err := loadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list {
		if c.Key == key {
			return c.Definition
		}
	}
	t.Fatalf("no existe la plantilla %s", key)
	return EvaluationDefinition{}
}

// fill responde todo el formato; los rating suman exactamente total puntos.
func fill(t *testing.T, d EvaluationDefinition, total int) []EvaluationAnswer {
	t.Helper()
	low, high := d.Scale[len(d.Scale)-1].Points, d.Scale[0].Points
	_, ratings := d.itemCount()
	extra := total - ratings*low
	out := []EvaluationAnswer{}
	for _, s := range d.Sections {
		for _, it := range s.Items {
			a := EvaluationAnswer{ItemID: it.ID}
			switch it.Type {
			case ItemRating:
				up := min(extra, high-low)
				extra -= up
				v := low + up
				a.Value = &v
			case ItemChoice:
				v := 0
				a.Value = &v
			case ItemNumber:
				a.Value = it.Max
			default:
				continue
			}
			out = append(out, a)
		}
	}
	if extra != 0 {
		t.Fatalf("%d puntos no caben en el formato", total)
	}
	return out
}

// Las plantillas de ARGOS dan el mismo maximo y los mismos cortes que los
// formatos en papel de los que salieron.
func TestCatalogMatchesPaperForms(t *testing.T) {
	cases := []struct {
		key          string
		max, ratings int
		cuts         map[int]string // puntos -> nivel
	}{
		{"weekly_performance", 20, 5, map[int]string{20: "Excelente", 17: "Excelente", 16: "Bueno", 13: "Bueno", 12: "Crítico", 5: "Crítico"}},
		{"attitude", 65, 13, map[int]string{65: "", 13: ""}},
		{"cleaning_quality", 60, 12, map[int]string{60: "Excelente", 54: "Excelente", 53: "Regular", 42: "Regular", 41: "Inaceptable", 12: "Inaceptable"}},
		{"laundry_quality", 24, 8, map[int]string{24: "Excelente", 21: "Excelente", 20: "Bueno", 16: "Bueno", 15: "Crítico", 8: "Crítico"}},
	}
	for _, c := range cases {
		d := template(t, c.key)
		if _, n := d.itemCount(); n != c.ratings {
			t.Errorf("%s: %d criterios, se esperaban %d", c.key, n, c.ratings)
		}
		for points, want := range c.cuts {
			_, res, err := d.grade(fill(t, d, points))
			if err != nil {
				t.Fatalf("%s con %d puntos: %v", c.key, points, err)
			}
			got := ""
			if res.band != nil {
				got = res.band.Label
			}
			if res.score != points || res.max != c.max || got != want {
				t.Errorf("%s: %d/%d %q, se esperaba %d/%d %q", c.key, res.score, res.max, got, points, c.max, want)
			}
		}
	}
}

func intp(v int) *int       { return &v }
func strp(v string) *string { return &v }

func sample() EvaluationDefinition {
	return EvaluationDefinition{
		Scale: []ScaleLevel{{Points: 1, Label: "Mal"}, {Points: 3, Label: " Muy   bien "}, {Points: 2, Label: "Bien"}},
		Sections: []EvaluationSection{{Title: "Sala", Items: []EvaluationItem{
			{ID: "a", Type: ItemRating, Label: "Piso", Required: true, Rubric: []string{"sucio", "brilla", "limpio"}},
			{ID: "a", Type: ItemRating, Label: "Vidrios", AllowNote: true},
			{ID: "n", Type: ItemNumber, Label: "Nota", Min: intp(1), Max: intp(10)},
			{ID: "t", Type: ItemText, Label: "Notas", Required: true},
		}}},
		Bands: []ResultBand{{MinPercent: 0, Label: "Bajo", Tone: "danger"}, {MinPercent: 80, Label: "Alto", Tone: "success"}},
	}
}

// La escala, sus descripciones y los niveles quedan de mayor a menor, y un id
// repetido se cambia.
func TestNormalizeOrdersAndFixesIDs(t *testing.T) {
	d, err := sample().normalize("body.definition")
	if err != nil {
		t.Fatal(err)
	}
	if d.Scale[0].Points != 3 || d.Scale[0].Label != "Muy bien" || d.Scale[2].Points != 1 {
		t.Errorf("escala: %+v", d.Scale)
	}
	items := d.Sections[0].Items
	if !slices.Equal(items[0].Rubric, []string{"brilla", "limpio", "sucio"}) {
		t.Errorf("descripciones: %v", items[0].Rubric)
	}
	if d.Bands[0].Label != "Alto" {
		t.Errorf("niveles: %+v", d.Bands)
	}
	if items[0].ID != "a" || items[1].ID == "a" || items[1].ID == "" || d.Sections[0].ID == "" {
		t.Errorf("ids: %q %q %q", items[0].ID, items[1].ID, d.Sections[0].ID)
	}
}

func TestNormalizeRejects(t *testing.T) {
	cases := []struct {
		name  string
		edit  func(*EvaluationDefinition)
		want  error
		field string
	}{
		{"escala de un valor", func(d *EvaluationDefinition) { d.Scale = d.Scale[:1] }, ErrScale, "d.scale"},
		{"puntos repetidos", func(d *EvaluationDefinition) { d.Scale[0].Points = 3 }, ErrScale, "d.scale[1].points"},
		{"seccion sin nombre", func(d *EvaluationDefinition) { d.Sections[0].Title = "  " }, ErrSectionTitle, "d.sections[0].title"},
		{"seccion vacia", func(d *EvaluationDefinition) { d.Sections[0].Items = nil }, ErrSectionEmpty, "d.sections[0].items"},
		{"descripciones incompletas", func(d *EvaluationDefinition) { d.Sections[0].Items[0].Rubric = []string{"x"} }, ErrRubric, "d.sections[0].items[0].rubric"},
		{"una sola opcion", func(d *EvaluationDefinition) {
			d.Sections[0].Items[2] = EvaluationItem{Type: ItemChoice, Label: "Turno", Options: []string{"Día"}}
		}, ErrOptions, "d.sections[0].items[2].options"},
		{"rango al reves", func(d *EvaluationDefinition) { d.Sections[0].Items[2].Min = intp(10) }, ErrNumberRange, "d.sections[0].items[2].max"},
		{"nada que calificar", func(d *EvaluationDefinition) { d.Sections[0].Items = d.Sections[0].Items[2:] }, ErrNoRatings, "d.sections"},
		{"niveles sin piso", func(d *EvaluationDefinition) { d.Bands = d.Bands[1:] }, ErrBandFloor, "d.bands"},
		{"niveles repetidos", func(d *EvaluationDefinition) { d.Bands[1].MinPercent = 0 }, ErrBandRepeated, "d.bands[1].min_percent"},
	}
	for _, c := range cases {
		d := sample()
		c.edit(&d)
		_, err := d.normalize("d")
		var e *apperr.Error
		if !errors.Is(err, c.want) || !errors.As(err, &e) || e.Field != c.field {
			t.Errorf("%s: %v (%+v)", c.name, err, e)
		}
	}
}

func TestGrade(t *testing.T) {
	d, err := sample().normalize("d")
	if err != nil {
		t.Fatal(err)
	}
	optional := d.Sections[0].Items[1].ID
	note := EvaluationAnswer{ItemID: "t", Text: strp("  Todo bien ")}

	// Un criterio opcional sin calificar no baja el resultado.
	clean, res, err := d.grade([]EvaluationAnswer{{ItemID: "a", Value: intp(3)}, note})
	if err != nil || res.score != 3 || res.max != 3 || res.band.Label != "Alto" || len(clean) != 2 || *clean[1].Text != "Todo bien" {
		t.Fatalf("opcional omitido: %+v %v %v", res, clean, err)
	}
	// Con observacion pero sin calificar tampoco cuenta.
	clean, res, err = d.grade([]EvaluationAnswer{{ItemID: "a", Value: intp(3)}, {ItemID: optional, Note: strp("No hay vidrios")}, note})
	if err != nil || res.max != 3 || len(clean) != 3 {
		t.Fatalf("solo observacion: %+v %v %v", res, clean, err)
	}
	// La nota suelta no suma.
	_, res, err = d.grade([]EvaluationAnswer{{ItemID: "a", Value: intp(1)}, {ItemID: optional, Value: intp(2)}, {ItemID: "n", Value: intp(10)}, note})
	if err != nil || res.score != 3 || res.max != 6 || res.band.Label != "Bajo" {
		t.Fatalf("nota suelta: %+v %v", res, err)
	}

	bad := []struct {
		name    string
		answers []EvaluationAnswer
		field   string
	}{
		{"falta un obligatorio", []EvaluationAnswer{note}, "body.answers.a"},
		{"texto obligatorio en blanco", []EvaluationAnswer{{ItemID: "a", Value: intp(3)}, {ItemID: "t", Text: strp("  ")}}, "body.answers.t"},
		{"fuera de la escala", []EvaluationAnswer{{ItemID: "a", Value: intp(4)}, note}, "body.answers.a"},
		{"fuera del rango", []EvaluationAnswer{{ItemID: "a", Value: intp(3)}, {ItemID: "n", Value: intp(11)}, note}, "body.answers.n"},
		{"punto de otro formato", []EvaluationAnswer{{ItemID: "a", Value: intp(3)}, note, {ItemID: "zz", Value: intp(1)}}, "body.answers.zz"},
	}
	for _, c := range bad {
		_, _, err := d.grade(c.answers)
		var e *apperr.Error
		if !errors.As(err, &e) || e.Kind != apperr.KindValidation || e.Field != c.field {
			t.Errorf("%s: %v (%+v)", c.name, err, e)
		}
	}
}
