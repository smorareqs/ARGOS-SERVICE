// Package reqlog recuerda por un rato las ultimas peticiones con error de cada
// persona. Con eso, una sugerencia (modulo feedback) llega con lo que el
// servidor vio en ese momento, incluida la causa de un 500, que nunca se le
// muestra a quien usa el sistema.
//
// Vive en memoria: se pierde al reiniciar y cada proceso solo sabe lo suyo. El
// registro completo sigue en los logs, con el mismo request_id.
package reqlog

import (
	"sync"
	"time"
)

// Limites: lo de hace mas de un rato ya no explica nada y la memoria no crece
// con el numero de personas.
const (
	window     = 15 * time.Minute
	perUser    = 30
	maxUsers   = 2000
	maxPath    = 300
	maxError   = 2000
	maxRequest = 64
)

// Entry es una peticion que termino en error.
type Entry struct {
	At         time.Time `json:"at"`
	Method     string    `json:"method"`
	Path       string    `json:"path"`
	Status     int       `json:"status"`
	DurationMS int64     `json:"duration_ms"`
	RequestID  string    `json:"request_id" doc:"El mismo X-Request-Id de los logs del servidor."`
	Error      string    `json:"error" doc:"La causa real, que no se le muestra a la persona."`
}

// Recorder guarda las entradas por usuario. Es seguro para uso concurrente.
type Recorder struct {
	mu    sync.Mutex
	users map[string][]Entry
	now   func() time.Time
}

// New crea un registro vacio.
func New() *Recorder {
	return &Recorder{users: map[string][]Entry{}, now: time.Now}
}

// Add anota una peticion fallida de userID. Sin usuario no anota nada.
func (r *Recorder) Add(userID string, e Entry) {
	if r == nil || userID == "" {
		return
	}
	e.Path, e.Error, e.RequestID = clip(e.Path, maxPath), clip(e.Error, maxError), clip(e.RequestID, maxRequest)
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, known := r.users[userID]; !known && len(r.users) >= maxUsers {
		r.sweep()
		if len(r.users) >= maxUsers {
			return
		}
	}
	list := append(r.fresh(userID), e)
	if len(list) > perUser {
		list = list[len(list)-perUser:]
	}
	r.users[userID] = list
}

// Recent devuelve lo de userID en los ultimos minutos, de lo mas viejo a lo mas
// nuevo. Nunca es nil.
func (r *Recorder) Recent(userID string) []Entry {
	if r == nil {
		return []Entry{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Entry{}, r.fresh(userID)...)
}

// fresh son las entradas de userID que siguen dentro de la ventana.
func (r *Recorder) fresh(userID string) []Entry {
	list, limit := r.users[userID], r.now().Add(-window)
	for len(list) > 0 && list[0].At.Before(limit) {
		list = list[1:]
	}
	return list
}

// sweep olvida a quienes ya no tienen nada reciente.
func (r *Recorder) sweep() {
	for id := range r.users {
		if len(r.fresh(id)) == 0 {
			delete(r.users, id)
		}
	}
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
