package attendance

import (
	"testing"
	"time"

	"github.com/smorareqs/argos-service/internal/modules/employees"
	"github.com/smorareqs/argos-service/internal/modules/hrrequests"
)

func TestTurnFor(t *testing.T) {
	loc := time.FixedZone("GT", -6*3600)
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, loc)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	shift := func(from, to string) *employees.Shift { return &employees.Shift{StartsAt: from, EndsAt: to} }
	ptr := func(s string) *string { return &s }
	day := func(date string, sh *employees.Shift, abs *hrrequests.Absence) hrrequests.RosterDay {
		return hrrequests.RosterDay{Date: date, Shift: sh, Absence: abs}
	}
	cases := []struct {
		name string
		days []hrrequests.RosterDay
		in   string
		want string // vacio = ningun turno
	}{
		{"turno de hoy", []hrrequests.RosterDay{day("2026-12-22", shift("07:00", "15:00"), nil)}, "2026-12-22 07:25", "2026-12-22 07:00"},
		{"descanso", []hrrequests.RosterDay{day("2026-12-22", nil, nil)}, "2026-12-22 07:25", ""},
		{"noche, marca pasada la medianoche", []hrrequests.RosterDay{
			day("2026-12-21", shift("22:00", "06:00"), nil), day("2026-12-22", shift("22:00", "06:00"), nil),
		}, "2026-12-22 00:30", "2026-12-21 22:00"},
		{"noche, llega temprano", []hrrequests.RosterDay{
			day("2026-12-21", shift("22:00", "06:00"), nil), day("2026-12-22", shift("22:00", "06:00"), nil),
		}, "2026-12-22 21:50", "2026-12-22 22:00"},
		{"24 h seguidos, relevo temprano", []hrrequests.RosterDay{
			day("2026-12-21", shift("07:00", "07:00"), nil), day("2026-12-22", shift("07:00", "07:00"), nil),
		}, "2026-12-22 06:50", "2026-12-22 07:00"},
		{"turno que empieza a medianoche", []hrrequests.RosterDay{day("2026-12-23", shift("00:00", "08:00"), nil)}, "2026-12-22 23:50", "2026-12-23 00:00"},
		{"llega cuando su turno ya termino", []hrrequests.RosterDay{day("2026-12-22", shift("07:00", "12:00"), nil)}, "2026-12-22 13:00", "2026-12-22 07:00"},
		{"permiso por horas al inicio", []hrrequests.RosterDay{
			day("2026-12-22", shift("07:00", "15:00"), &hrrequests.Absence{StartTime: ptr("07:00"), EndTime: ptr("10:00")}),
		}, "2026-12-22 10:05", "2026-12-22 10:00"},
		{"permiso por horas a medio turno", []hrrequests.RosterDay{
			day("2026-12-22", shift("07:00", "15:00"), &hrrequests.Absence{StartTime: ptr("11:00"), EndTime: ptr("12:00")}),
		}, "2026-12-22 07:20", "2026-12-22 07:00"},
		{"vacaciones", []hrrequests.RosterDay{day("2026-12-22", shift("07:00", "15:00"), &hrrequests.Absence{})}, "2026-12-22 07:20", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			turns, err := turnsOf(c.days, loc)
			if err != nil {
				t.Fatal(err)
			}
			got := turnFor(turns, at(c.in))
			if c.want == "" {
				if got != nil {
					t.Fatalf("turno inesperado: %v", got.start)
				}
				return
			}
			if got == nil || !got.start.Equal(at(c.want)) {
				t.Fatalf("turno = %v, esperaba %s", got, c.want)
			}
		})
	}
}
