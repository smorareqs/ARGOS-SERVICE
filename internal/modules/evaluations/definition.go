package evaluations

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Tipos de punto de un formato.
const (
	// ItemRating se califica con la escala del formato y suma al puntaje.
	ItemRating = "rating"
	// ItemChoice elige una opcion propia (no suma).
	ItemChoice = "choice"
	// ItemNumber es una nota suelta entre min y max (no suma).
	ItemNumber = "number"
	// ItemText es un comentario.
	ItemText = "text"
)

// EvaluationDefinition es el contenido de un formato de evaluacion: la escala, las
// secciones con sus puntos y los niveles del resultado.
type EvaluationDefinition struct {
	_                 struct{}            `additionalProperties:"true"`
	Instructions      string              `json:"instructions" required:"false" maxLength:"1000" doc:"Se muestra a quien evalua."`
	ShareWithEmployee bool                `json:"share_with_employee" required:"false" doc:"El colaborador la ve y da su acuse. Si es false, es interna."`
	AsksProperty      bool                `json:"asks_property" required:"false" doc:"Pide que unidad se reviso (opcional al evaluar)."`
	Scale             []ScaleLevel        `json:"scale" minItems:"2" maxItems:"10" doc:"De mayor a menor. La usan los puntos rating."`
	Sections          []EvaluationSection `json:"sections" minItems:"1" maxItems:"30"`
	Bands             []ResultBand        `json:"bands" required:"false" maxItems:"10" doc:"Niveles del resultado, de mayor a menor. Vacio = solo puntaje."`
}

// ScaleLevel es un valor de la escala.
type ScaleLevel struct {
	_           struct{} `additionalProperties:"true"`
	Points      int      `json:"points" minimum:"0" maximum:"100"`
	Label       string   `json:"label" required:"false" maxLength:"40"`
	Description string   `json:"description" required:"false" maxLength:"200"`
}

// EvaluationSection agrupa puntos.
type EvaluationSection struct {
	_     struct{}         `additionalProperties:"true"`
	ID    string           `json:"id" required:"false" maxLength:"36" doc:"Estable al editar. Sin id, lo pone la API."`
	Title string           `json:"title" minLength:"1" maxLength:"80"`
	Items []EvaluationItem `json:"items" minItems:"1" maxItems:"60"`
}

// EvaluationItem es un punto del formato.
type EvaluationItem struct {
	_         struct{} `additionalProperties:"true"`
	ID        string   `json:"id" required:"false" maxLength:"36" doc:"Estable al editar y unico en el formato. Sin id, lo pone la API."`
	Type      string   `json:"type" enum:"rating,choice,number,text"`
	Label     string   `json:"label" minLength:"1" maxLength:"160"`
	Help      string   `json:"help" required:"false" maxLength:"500"`
	Required  bool     `json:"required" required:"false" doc:"Un rating opcional sin calificar no cuenta en el maximo."`
	AllowNote bool     `json:"allow_note" required:"false" doc:"Permite una observacion junto a la respuesta."`
	Rubric    []string `json:"rubric" required:"false" maxItems:"10" doc:"rating: que significa cada valor, en el orden de scale. Vacio = sin descripcion."`
	Options   []string `json:"options" required:"false" maxItems:"12" doc:"choice: opciones, en orden."`
	Min       *int     `json:"min" required:"false" nullable:"true" minimum:"0" maximum:"100" doc:"number."`
	Max       *int     `json:"max" required:"false" nullable:"true" minimum:"1" maximum:"100" doc:"number."`
}

// ResultBand es un nivel del resultado: se alcanza desde MinPercent del maximo. Va en
// porcentaje para que siga valiendo si se agregan o se omiten puntos.
type ResultBand struct {
	_          struct{} `additionalProperties:"true"`
	MinPercent int      `json:"min_percent" minimum:"0" maximum:"100"`
	Label      string   `json:"label" minLength:"1" maxLength:"64"`
	Detail     string   `json:"detail" required:"false" maxLength:"200"`
	Tone       string   `json:"tone" enum:"success,warning,danger"`
}

// EvaluationAnswer es la respuesta a un punto.
type EvaluationAnswer struct {
	_      struct{} `additionalProperties:"true"`
	ItemID string   `json:"item_id" minLength:"1" maxLength:"36"`
	Value  *int     `json:"value" required:"false" nullable:"true" doc:"rating: puntos de la escala; choice: posicion de la opcion desde 0; number: la nota."`
	Text   *string  `json:"text" required:"false" nullable:"true" maxLength:"4000" doc:"text."`
	Note   *string  `json:"note" required:"false" nullable:"true" maxLength:"1000" doc:"Observacion, si el punto la permite."`
}

// result es el puntaje de una evaluacion.
type result struct {
	score, max int
	band       *ResultBand
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// normalize limpia y valida un formato: textos sin espacios de sobra, escala y
// niveles de mayor a menor, ids puestos y sin repetir, y cada punto solo con
// los campos de su tipo. field es el prefijo de los errores.
func (d EvaluationDefinition) normalize(field string) (EvaluationDefinition, error) {
	out := EvaluationDefinition{
		Instructions: strings.TrimSpace(d.Instructions), ShareWithEmployee: d.ShareWithEmployee, AsksProperty: d.AsksProperty,
		Sections: make([]EvaluationSection, 0, len(d.Sections)),
	}
	order, err := out.setScale(d.Scale, field)
	if err != nil {
		return out, err
	}
	seen, ratings := map[string]bool{}, 0
	for i, s := range d.Sections {
		at := fmt.Sprintf("%s.sections[%d]", field, i)
		sec := EvaluationSection{ID: stableID(s.ID, seen), Title: oneLine(s.Title), Items: make([]EvaluationItem, 0, len(s.Items))}
		if sec.Title == "" {
			return out, ErrSectionTitle.WithField(at + ".title")
		}
		if len(s.Items) == 0 {
			return out, ErrSectionEmpty.WithField(at + ".items")
		}
		for j, it := range s.Items {
			item, err := it.normalize(fmt.Sprintf("%s.items[%d]", at, j), order)
			if err != nil {
				return out, err
			}
			item.ID = stableID(it.ID, seen)
			if item.Type == ItemRating {
				ratings++
			}
			sec.Items = append(sec.Items, item)
		}
		out.Sections = append(out.Sections, sec)
	}
	if ratings == 0 {
		return out, ErrNoRatings.WithField(field + ".sections")
	}
	return out, out.setBands(d.Bands, field)
}

// setScale guarda la escala de mayor a menor y devuelve de que posicion venia
// cada valor (para reordenar igual las descripciones de cada punto).
func (d *EvaluationDefinition) setScale(scale []ScaleLevel, field string) ([]int, error) {
	if len(scale) < 2 {
		return nil, ErrScale.WithField(field + ".scale")
	}
	order := make([]int, len(scale))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return scale[b].Points - scale[a].Points })
	for i, from := range order {
		l := scale[from]
		if l.Points < 0 || (i > 0 && d.Scale[i-1].Points == l.Points) {
			return nil, ErrScale.WithField(fmt.Sprintf("%s.scale[%d].points", field, from))
		}
		d.Scale = append(d.Scale, ScaleLevel{Points: l.Points, Label: oneLine(l.Label), Description: oneLine(l.Description)})
	}
	if d.Scale[0].Points == 0 {
		return nil, ErrScale.WithField(field + ".scale")
	}
	return order, nil
}

func (d *EvaluationDefinition) setBands(bands []ResultBand, field string) error {
	d.Bands = make([]ResultBand, 0, len(bands))
	for i, b := range bands {
		b.Label, b.Detail = oneLine(b.Label), oneLine(b.Detail)
		if b.Label == "" {
			return ErrBandLabel.WithField(fmt.Sprintf("%s.bands[%d].label", field, i))
		}
		for _, other := range d.Bands {
			if other.MinPercent == b.MinPercent {
				return ErrBandRepeated.WithField(fmt.Sprintf("%s.bands[%d].min_percent", field, i))
			}
		}
		d.Bands = append(d.Bands, b)
	}
	slices.SortFunc(d.Bands, func(a, b ResultBand) int { return b.MinPercent - a.MinPercent })
	if n := len(d.Bands); n > 0 && d.Bands[n-1].MinPercent != 0 {
		return ErrBandFloor.WithField(field + ".bands")
	}
	return nil
}

func (it EvaluationItem) normalize(at string, order []int) (EvaluationItem, error) {
	out := EvaluationItem{
		Type: it.Type, Label: oneLine(it.Label), Help: strings.TrimSpace(it.Help), Required: it.Required, AllowNote: it.AllowNote,
		Rubric: []string{}, Options: []string{},
	}
	if out.Label == "" {
		return out, ErrItemLabel.WithField(at + ".label")
	}
	var err error
	switch it.Type {
	case ItemRating:
		out.Rubric, err = cleanRubric(it.Rubric, order, at)
	case ItemChoice:
		out.Options, err = cleanOptions(it.Options, at)
	case ItemNumber:
		if it.Min == nil || it.Max == nil || *it.Min < 0 || *it.Max <= *it.Min {
			return out, ErrNumberRange.WithField(at + ".max")
		}
		out.Min, out.Max = it.Min, it.Max
	case ItemText:
		out.AllowNote = false
	default:
		return out, ErrItemType.WithField(at + ".type")
	}
	return out, err
}

// cleanRubric deja las descripciones en el orden de la escala ya ordenada.
// Todas en blanco = sin descripciones.
func cleanRubric(rubric []string, order []int, at string) ([]string, error) {
	out := []string{}
	if !slices.ContainsFunc(rubric, func(s string) bool { return strings.TrimSpace(s) != "" }) {
		return out, nil
	}
	if len(rubric) != len(order) {
		return out, ErrRubric.WithField(at + ".rubric")
	}
	for _, from := range order {
		text := oneLine(rubric[from])
		if utf8.RuneCountInString(text) > 400 {
			return out, ErrRubricLong.WithField(at + ".rubric")
		}
		out = append(out, text)
	}
	return out, nil
}

func cleanOptions(options []string, at string) ([]string, error) {
	out := make([]string, 0, len(options))
	for _, o := range options {
		o = oneLine(o)
		if o == "" || slices.Contains(out, o) || utf8.RuneCountInString(o) > 80 {
			return out, ErrOptions.WithField(at + ".options")
		}
		out = append(out, o)
	}
	if len(out) < 2 {
		return out, ErrOptions.WithField(at + ".options")
	}
	return out, nil
}

// stableID conserva el id que vino si no se repite; si no, pone uno nuevo.
func stableID(id string, seen map[string]bool) string {
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 36 || seen[id] {
		id = uuid.NewString()
	}
	seen[id] = true
	return id
}

func (d EvaluationDefinition) itemCount() (items, ratings int) {
	for _, s := range d.Sections {
		for _, it := range s.Items {
			items++
			if it.Type == ItemRating {
				ratings++
			}
		}
	}
	return items, ratings
}

// grade valida las respuestas contra el formato y calcula el resultado. Los
// errores apuntan al punto: body.answers.<item_id>.
func (d EvaluationDefinition) grade(answers []EvaluationAnswer) ([]EvaluationAnswer, result, error) {
	given := make(map[string]EvaluationAnswer, len(answers))
	for _, a := range answers {
		given[a.ItemID] = a
	}
	var res result
	clean := []EvaluationAnswer{}
	for _, s := range d.Sections {
		for _, it := range s.Items {
			a, err := d.answer(it, given[it.ID])
			if err != nil {
				return nil, res, err
			}
			delete(given, it.ID)
			if a == nil {
				continue
			}
			clean = append(clean, *a)
			if it.Type == ItemRating && a.Value != nil {
				res.score += *a.Value
				res.max += d.Scale[0].Points
			}
		}
	}
	for id := range given {
		return nil, res, ErrUnknownItem.WithField("body.answers." + id)
	}
	if res.max == 0 {
		return nil, res, ErrNothingRated.WithField("body.answers")
	}
	for i := range d.Bands {
		if res.score*100 >= d.Bands[i].MinPercent*res.max {
			res.band = &d.Bands[i]
			break
		}
	}
	return clean, res, nil
}

// answer valida la respuesta a un punto. nil = opcional y sin responder.
func (d EvaluationDefinition) answer(it EvaluationItem, a EvaluationAnswer) (*EvaluationAnswer, error) {
	at := "body.answers." + it.ID
	out := EvaluationAnswer{ItemID: it.ID}
	if it.AllowNote {
		out.Note = cleanText(a.Note)
	}
	empty := a.Value == nil
	if it.Type == ItemText {
		out.Text = cleanText(a.Text)
		empty = out.Text == nil
	} else {
		out.Value = a.Value
	}
	if empty {
		if it.Required {
			return nil, ErrMissingAnswer.WithMessage("Falta responder “" + it.Label + "”.").WithField(at)
		}
		if out.Note == nil {
			return nil, nil //nolint:nilnil // sin respuesta no es un error en un punto opcional
		}
		return &out, nil
	}
	if !d.accepts(it, out.Value) {
		return nil, ErrInvalidAnswer.WithMessage("La respuesta de “" + it.Label + "” no es válida.").WithField(at)
	}
	return &out, nil
}

func (d EvaluationDefinition) accepts(it EvaluationItem, v *int) bool {
	switch it.Type {
	case ItemRating:
		return slices.ContainsFunc(d.Scale, func(l ScaleLevel) bool { return l.Points == *v })
	case ItemChoice:
		return *v >= 0 && *v < len(it.Options)
	case ItemNumber:
		return *v >= *it.Min && *v <= *it.Max
	default:
		return true
	}
}

func cleanText(p *string) *string {
	if p == nil {
		return nil
	}
	t := strings.TrimSpace(*p)
	if t == "" {
		return nil
	}
	return &t
}

func scoreText(score, maxScore int) string {
	return strconv.Itoa(score) + "/" + strconv.Itoa(maxScore)
}
