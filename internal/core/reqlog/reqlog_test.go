package reqlog

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRecorder(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	r := New()
	r.now = func() time.Time { return now }

	r.Add("", Entry{At: now, Path: "/sin-usuario"})
	r.Add("ana", Entry{At: now.Add(-20 * time.Minute), Path: "/viejo"})
	r.Add("ana", Entry{At: now, Path: "/tasks", Status: 500, Error: strings.Repeat("ñ", 5000)})
	r.Add("beto", Entry{At: now, Path: "/de-beto"})

	got := r.Recent("ana")
	if len(got) != 1 || got[0].Path != "/tasks" || len([]rune(got[0].Error)) != maxError+1 {
		t.Fatalf("solo lo reciente de ana, recortado: %d entradas", len(got))
	}
	if len(r.Recent("")) != 0 || r.Recent("nadie") == nil {
		t.Error("sin entradas devuelve una lista vacia, no nil")
	}

	for i := range 50 {
		r.Add("ana", Entry{At: now, Path: strconv.Itoa(i)})
	}
	got = r.Recent("ana")
	if len(got) != perUser || got[len(got)-1].Path != "49" {
		t.Errorf("deben quedar las ultimas %d: %d", perUser, len(got))
	}

	// Con el cupo de personas lleno entra otra en cuanto las demas vencen.
	for i := range maxUsers {
		r.Add("u"+strconv.Itoa(i), Entry{At: now})
	}
	r.Add("tarde", Entry{At: now})
	if len(r.users) != maxUsers || len(r.Recent("tarde")) != 0 {
		t.Errorf("el cupo no se respeta: %d", len(r.users))
	}
	now = now.Add(window + time.Second)
	r.Add("tarde", Entry{At: now})
	if len(r.users) != 1 || len(r.Recent("tarde")) != 1 {
		t.Errorf("no se limpio lo vencido: %d", len(r.users))
	}

	var none *Recorder
	none.Add("ana", Entry{})
	if none.Recent("ana") == nil {
		t.Error("sin registro devuelve una lista vacia")
	}
}
