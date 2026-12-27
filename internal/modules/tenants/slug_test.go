package tenants

import (
	"strings"
	"testing"
)

// El identificador sale del nombre de la empresa y siempre es valido.
func TestSlugFrom(t *testing.T) {
	for name, want := range map[string]string{
		"Casas del Lago":         "casas_del_lago",
		"  Área Única, S.A. ":    "area_unica_s_a",
		"Chalets Mont-Tremblant": "chalets_mont_tremblant",
		"東京":                     "empresa",
		"!":                      "empresa",
		"7 Mares":                "7_mares",
	} {
		if got := slugFrom(name); got != want {
			t.Errorf("slugFrom(%q) = %q; se esperaba %q", name, got, want)
		}
	}
	long := slugFrom(strings.Repeat("casa ", 60))
	if _, err := NormalizeSlug(long + "_9999"); err != nil {
		t.Errorf("un nombre largo deja lugar al sufijo: %q", long)
	}
}
