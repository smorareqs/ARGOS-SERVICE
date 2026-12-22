package employees

import (
	"testing"
	"time"
)

func TestRotationOn(t *testing.T) {
	m, n := &Shift{Code: "M"}, &Shift{Code: "N"}
	start := time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC)
	r := rotation{start: start, slots: []*Shift{m, m, nil, n}}
	want := []*Shift{m, m, nil, n, m, m, nil, n}
	for i, w := range want {
		if got := r.on(start.AddDate(0, 0, i)); got != w {
			t.Errorf("dia %d = %v, se esperaba %v", i, got, w)
		}
	}
	// Antes del inicio el ciclo sigue hacia atras.
	if got := r.on(start.AddDate(0, 0, -1)); got != n {
		t.Errorf("dia -1 = %v", got)
	}
	if got := r.on(start.AddDate(0, 0, -4)); got != m {
		t.Errorf("dia -4 = %v", got)
	}
}

func TestShiftValidation(t *testing.T) {
	cases := []struct {
		d  shiftData
		ok bool
	}{
		{shiftData{Name: "Mañana", Code: "m", StartsAt: "07:00", EndsAt: "15:00"}, true},
		{shiftData{Name: "Guardia", Code: "24", StartsAt: "07:00", EndsAt: "07:00"}, true},
		{shiftData{Name: "X", Code: "M", StartsAt: "07:00", EndsAt: "15:00"}, false},
		{shiftData{Name: "Noche", Code: "N-1", StartsAt: "23:00", EndsAt: "07:00"}, false},
		{shiftData{Name: "Noche", Code: "NOCHE", StartsAt: "23:00", EndsAt: "07:00"}, false},
		{shiftData{Name: "Tarde", Code: "T", StartsAt: "25:00", EndsAt: "23:00"}, false},
	}
	for _, c := range cases {
		d := c.d
		if err := d.validate(); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c.d, err)
		}
	}
	d := shiftData{Name: "  Mañana   larga ", Code: " m ", StartsAt: "07:00", EndsAt: "15:00"}
	if err := d.validate(); err != nil || d.Name != "Mañana larga" || d.Code != "M" {
		t.Errorf("normaliza: %+v %v", d, err)
	}
}
