package i18n

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// dictionary son las frases de un idioma: las exactas y las que llevan huecos.
type dictionary struct {
	all, auto phrases
	dates     func(string) string
}

// phrases es un grupo de frases.
type phrases struct {
	exact    map[string]string
	patterns []pattern
}

// pattern es una frase con huecos: {} cualquier texto, {n} un numero y {d} una
// fecha corta o larga.
type pattern struct {
	re *regexp.Regexp
	// hint es el trozo fijo mas largo: si el texto no lo tiene, ni se prueba.
	hint   string
	weight int
	// out alterna texto fijo y numero de hueco.
	out []piece
}

type piece struct {
	text string
	hole int // 0 = texto fijo
}

const dateRe = `\d{1,2}(?:–\d{1,2})? [a-z]{3}(?: \d{4})?|\d{1,2} de [a-z]+ de \d{4}`

var holeRe = regexp.MustCompile(`\{(\w?)\}`)

func newDictionary(all, auto map[string]string, dates func(string) string) *dictionary {
	merged := make(map[string]string, len(all)+len(auto))
	for _, m := range []map[string]string{all, auto} {
		for k, v := range m {
			merged[k] = v
		}
	}
	return &dictionary{all: newPhrases(merged), auto: newPhrases(auto), dates: dates}
}

func newPhrases(m map[string]string) phrases {
	p := phrases{exact: map[string]string{}}
	for key, value := range m {
		if holeRe.MatchString(key) {
			p.patterns = append(p.patterns, newPattern(key, value))
			continue
		}
		p.exact[key] = value
	}
	// La mas especifica primero; a igual largo, un orden fijo.
	sort.Slice(p.patterns, func(i, j int) bool {
		a, b := p.patterns[i], p.patterns[j]
		if a.weight != b.weight {
			return a.weight > b.weight
		}
		return a.re.String() < b.re.String()
	})
	return p
}

func newPattern(key, value string) pattern {
	var p pattern
	expr := strings.Builder{}
	expr.WriteString(`(?s)^`)
	last := 0
	fixed := func(s string) {
		expr.WriteString(regexp.QuoteMeta(s))
		p.weight += len(s)
		if len(s) > len(p.hint) {
			p.hint = s
		}
	}
	for _, m := range holeRe.FindAllStringSubmatchIndex(key, -1) {
		fixed(key[last:m[0]])
		switch key[m[2]:m[3]] {
		case "n":
			expr.WriteString(`(-?\d+(?:[.,]\d+)*)`)
		case "d":
			expr.WriteString(`(` + dateRe + `)`)
		default:
			expr.WriteString(`(.+?)`)
		}
		last = m[1]
	}
	fixed(key[last:])
	expr.WriteString(`$`)
	p.re = regexp.MustCompile(expr.String())

	last = 0
	next := 1
	for _, m := range holeRe.FindAllStringSubmatchIndex(value, -1) {
		p.out = append(p.out, piece{text: value[last:m[0]]})
		hole, err := strconv.Atoi(value[m[2]:m[3]])
		if err != nil {
			hole = next
		}
		next++
		p.out = append(p.out, piece{hole: hole})
		last = m[1]
	}
	p.out = append(p.out, piece{text: value[last:]})
	return p
}

// lookup busca la frase entera; los huecos se traducen a su vez.
func (p phrases) lookup(d *dictionary, s string) (string, bool) {
	if t, ok := p.exact[s]; ok {
		return t, true
	}
	for _, pt := range p.patterns {
		if !strings.Contains(s, pt.hint) {
			continue
		}
		m := pt.re.FindStringSubmatch(s)
		if m == nil {
			continue
		}
		var out strings.Builder
		for _, piece := range pt.out {
			if piece.hole == 0 {
				out.WriteString(piece.text)
				continue
			}
			out.WriteString(d.text(m[piece.hole]))
		}
		return out.String(), true
	}
	return "", false
}

// text traduce la frase entera, o sus partes si va separada con " · " o es una
// lista de frases conocidas. Lo que no se conoce solo cambia sus fechas.
func (d *dictionary) text(s string) string {
	if t, ok := d.all.lookup(d, s); ok {
		return t
	}
	if parts := strings.Split(s, " · "); len(parts) > 1 {
		for i := range parts {
			parts[i] = d.text(parts[i])
		}
		return strings.Join(parts, " · ")
	}
	if parts := strings.Split(s, ", "); len(parts) > 1 {
		for i := range parts {
			t, ok := d.all.exact[parts[i]]
			if !ok {
				return d.dates(s)
			}
			parts[i] = t
		}
		return strings.Join(parts, ", ")
	}
	return d.dates(s)
}

var (
	longMonths  = []string{"enero", "febrero", "marzo", "abril", "mayo", "junio", "julio", "agosto", "septiembre", "octubre", "noviembre", "diciembre"}
	englishLong = []string{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"}

	longDateRe  = regexp.MustCompile(`\b(\d{1,2}) de (` + strings.Join(longMonths, "|") + `) de (\d{4})(?: a las (\d{2}:\d{2}))?`)
	shortDateRe = regexp.MustCompile(`(\d) (ene|feb|mar|abr|may|jun|jul|ago|sep|oct|nov|dic)\b`)
	monthYearRe = regexp.MustCompile(`^(ene|feb|mar|abr|may|jun|jul|ago|sep|oct|nov|dic|` + strings.Join(longMonths, "|") + `|` + strings.Join(titled(longMonths), "|") + `) (\d{4})$`)
)

func titled(words []string) []string {
	out := make([]string, len(words))
	for i, w := range words {
		out[i] = strings.ToUpper(w[:1]) + w[1:]
	}
	return out
}

// englishMonth traduce un mes corto o largo ("dic" → "Dec").
func englishMonth(es string) string {
	es = strings.ToLower(es)
	for i, m := range longMonths {
		if es == m {
			return englishLong[i]
		}
		if es == m[:3] {
			return englishLong[i][:3]
		}
	}
	return es
}

// englishDates cambia las fechas en espanol que haya en s: "5 dic 2026",
// "28 de noviembre de 2026 a las 14:05" y "Diciembre 2026".
func englishDates(s string) string {
	s = longDateRe.ReplaceAllStringFunc(s, func(m string) string {
		p := longDateRe.FindStringSubmatch(m)
		out := p[1] + " " + englishMonth(p[2]) + " " + p[3]
		if p[4] != "" {
			out += " at " + p[4]
		}
		return out
	})
	s = shortDateRe.ReplaceAllStringFunc(s, func(m string) string {
		p := shortDateRe.FindStringSubmatch(m)
		return p[1] + " " + englishMonth(p[2])
	})
	return monthYearRe.ReplaceAllStringFunc(s, func(m string) string {
		p := monthYearRe.FindStringSubmatch(m)
		return englishMonth(p[1]) + " " + p[2]
	})
}
