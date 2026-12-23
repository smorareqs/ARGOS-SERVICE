package branding

import (
	"errors"
	"math"
	"testing"

	"github.com/smorareqs/argos-service/internal/core/apperr"
)

func TestNormalized(t *testing.T) {
	ok := Palette{Primary: "#12304e", Accent: " #709AA4 ", Action: "#12304E", Background: "#F4F3F2"}
	with := func(change func(*Palette)) Palette {
		p := ok
		change(&p)
		return p
	}
	cases := []struct {
		name  string
		in    Palette
		err   error
		field string
	}{
		{"valida", ok, nil, ""},
		{"sin numeral", with(func(p *Palette) { p.Accent = "709AA4" }), ErrInvalidColor, "body.brand.accent"},
		{"vacio", with(func(p *Palette) { p.Primary = "" }), ErrInvalidColor, "body.brand.primary"},
		{"css inyectado", with(func(p *Palette) { p.Background = "red;}*{" }), ErrInvalidColor, "body.brand.background"},
		{"principal claro", with(func(p *Palette) { p.Primary = "#709AA4" }), ErrTooLight, "body.brand.primary"},
		{"boton claro", with(func(p *Palette) { p.Action = "#C5873C" }), ErrTooLight, "body.brand.action"},
		{"fondo oscuro", with(func(p *Palette) { p.Background = "#12304E" }), ErrDarkBackground, "body.brand.background"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.in.Normalized("body.brand")
			if tc.err == nil {
				if err != nil || got.Primary != "#12304E" || got.Accent != "#709AA4" {
					t.Fatalf("Normalized = %+v, %v", got, err)
				}
				return
			}
			var e *apperr.Error
			if !errors.Is(err, tc.err) || !errors.As(err, &e) || e.Field != tc.field {
				t.Fatalf("error = %v (%+v), se esperaba %v en %s", err, e, tc.err, tc.field)
			}
		})
	}
}

func TestContrastWithWhite(t *testing.T) {
	for hex, want := range map[string]float64{"#000000": 21, "#FFFFFF": 1, "#767676": 4.54} {
		if got := contrastWithWhite(hex); math.Abs(got-want) > 0.01 {
			t.Errorf("contrastWithWhite(%s) = %.2f, se esperaba %.2f", hex, got, want)
		}
	}
}
