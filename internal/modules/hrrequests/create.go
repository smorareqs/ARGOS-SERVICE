package hrrequests

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/smorareqs/argos-service/internal/core/apperr"
	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/modules/audit"
	"github.com/smorareqs/argos-service/internal/modules/authz"
	"github.com/smorareqs/argos-service/internal/modules/employees"
)

// RequestCreate es el cuerpo de POST /hr/requests.
type RequestCreate struct {
	_              struct{}   `additionalProperties:"true"`
	EmployeeID     *uuid.UUID `json:"employee_id,omitempty" format:"uuid" doc:"Solo con hr.requests.manage; por defecto, quien pide."`
	Type           string     `json:"type" enum:"vacation,leave,shift_swap"`
	StartsOn       string     `json:"starts_on" format:"date" doc:"En un cambio de turno, el dia que das."`
	EndsOn         *string    `json:"ends_on,omitempty" format:"date" doc:"Por defecto, el mismo dia. No va en un cambio de turno."`
	StartTime      *string    `json:"start_time,omitempty" pattern:"^([01][0-9]|2[0-3]):[0-5][0-9]$" doc:"Permiso por horas: entrada."`
	EndTime        *string    `json:"end_time,omitempty" pattern:"^([01][0-9]|2[0-3]):[0-5][0-9]$" doc:"Permiso por horas: salida."`
	LeaveReason    *string    `json:"leave_reason,omitempty" enum:"medical,igss,personal,bereavement,marriage,birth,court,study,other"`
	PeerEmployeeID *uuid.UUID `json:"peer_employee_id,omitempty" format:"uuid" doc:"Cambio de turno: el compañero (de tu misma area)."`
	PeerDate       *string    `json:"peer_date,omitempty" format:"date" doc:"Cambio de turno: el dia del compañero que tomas (puede ser el mismo)."`
	Note           *string    `json:"note,omitempty" maxLength:"1000"`
	FileID         *uuid.UUID `json:"file_id,omitempty" format:"uuid" doc:"Constancia: archivo hr_requests/attachment ya subido por quien pide."`
}

// LeaveReason es un motivo de permiso con lo que se sugiere al aprobar
// (fase07.md §2; lo confirma RR. HH. del cliente).
type LeaveReason struct {
	Reason  string   `json:"reason" enum:"medical,igss,personal,bereavement,marriage,birth,court,study,other"`
	Label   string   `json:"label" i18n:"text"`
	WithPay bool     `json:"with_pay" doc:"Con goce de salario por defecto."`
	Days    *float64 `json:"days" nullable:"true" doc:"Dias que da la ley; null = el tiempo necesario o a criterio."`
}

func days(n float64) *float64 { return &n }

// LeaveReasons es el catalogo de motivos de permiso.
var LeaveReasons = []LeaveReason{
	{Reason: "medical", Label: "Cita médica", WithPay: true},
	{Reason: "igss", Label: "IGSS", WithPay: true},
	{Reason: "bereavement", Label: "Fallecimiento de familiar", WithPay: true, Days: days(3)},
	{Reason: "marriage", Label: "Matrimonio", WithPay: true, Days: days(5)},
	{Reason: "birth", Label: "Nacimiento de hijo", WithPay: true, Days: days(2)},
	{Reason: "court", Label: "Citación judicial", WithPay: true},
	{Reason: "personal", Label: "Asunto personal"},
	{Reason: "study", Label: "Estudios"},
	{Reason: "other", Label: "Otro"},
}

func reasonPay(reason string) bool {
	for _, r := range LeaveReasons {
		if r.Reason == reason {
			return r.WithPay
		}
	}
	return false
}

// MaxRequestDays es el largo maximo de una solicitud.
const MaxRequestDays = 90

var (
	ErrPeerArea = apperr.New(apperr.KindValidation, "Elige a alguien de tu misma área.")
	ErrPeerSelf = apperr.New(apperr.KindValidation, "El cambio de turno es con otra persona.")
)

// parsed son las fechas ya validadas de una solicitud.
type parsed struct {
	in        RequestCreate
	from, to  time.Time
	peerDate  time.Time
	hours     float64
	startTime *string
	endTime   *string
}

func parse(in RequestCreate) (parsed, error) {
	p := parsed{in: in}
	var err error
	if p.from, err = time.Parse(time.DateOnly, in.StartsOn); err != nil {
		return p, ErrDates.WithField("body.starts_on")
	}
	p.to = p.from
	if in.EndsOn != nil && in.Type != "shift_swap" {
		if p.to, err = time.Parse(time.DateOnly, *in.EndsOn); err != nil {
			return p, ErrDates.WithField("body.ends_on")
		}
	}
	if p.to.Before(p.from) {
		return p, ErrDates.WithField("body.ends_on")
	}
	if p.to.Sub(p.from) >= MaxRequestDays*24*time.Hour {
		return p, ErrTooLong.WithField("body.ends_on")
	}
	if in.Type != "leave" && (in.LeaveReason != nil || in.StartTime != nil || in.EndTime != nil) {
		return p, ErrNotLeave.WithField("body.leave_reason")
	}
	if in.Type != "shift_swap" && (in.PeerEmployeeID != nil || in.PeerDate != nil) {
		return p, ErrNoSwap.WithField("body.peer_employee_id")
	}
	switch in.Type {
	case "leave":
		if in.LeaveReason == nil {
			return p, ErrReason.WithField("body.leave_reason")
		}
		if (in.StartTime == nil) != (in.EndTime == nil) {
			return p, ErrHours.WithField("body.end_time")
		}
		if in.StartTime != nil {
			a, err1 := time.Parse("15:04", *in.StartTime)
			b, err2 := time.Parse("15:04", *in.EndTime)
			if err1 != nil || err2 != nil || !b.After(a) || !p.to.Equal(p.from) {
				return p, ErrHours.WithField("body.end_time")
			}
			p.hours = b.Sub(a).Hours()
			p.startTime, p.endTime = in.StartTime, in.EndTime
		}
	case "shift_swap":
		if in.PeerEmployeeID == nil {
			return p, ErrPeer.WithField("body.peer_employee_id")
		}
		if in.PeerDate == nil {
			return p, ErrPeerShift.WithField("body.peer_date")
		}
		if p.peerDate, err = time.Parse(time.DateOnly, *in.PeerDate); err != nil {
			return p, ErrDates.WithField("body.peer_date")
		}
	}
	return p, nil
}

// subject es el colaborador de la solicitud.
type subject struct {
	id, userID uuid.UUID
	area       string
	hireDate   time.Time
	terminated *time.Time
}

func loadSubject(ctx context.Context, q database.Querier, id uuid.UUID) (subject, error) {
	var s subject
	err := q.QueryRow(ctx, `SELECT id, user_id, area, hire_date, termination_date FROM employees WHERE id = $1`, id).
		Scan(&s.id, &s.userID, &s.area, &s.hireDate, &s.terminated)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, ErrEmployee.WithField("body.employee_id")
	}
	return s, err
}

// shiftDays cuenta los dias con turno; sin horario ni rotacion, de lunes a
// viernes.
func shiftDays(ps employees.PersonShifts, from, to time.Time) float64 {
	n := 0.0
	for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
		key := d.Format(time.DateOnly)
		if _, planned := ps.Plan[key]; planned || ps.Defined {
			if ps.Days[key] != nil {
				n++
			}
		} else if wd := d.Weekday(); wd != time.Saturday && wd != time.Sunday {
			n++
		}
	}
	return n
}

// Create registra una solicitud. Un cambio de turno queda esperando al
// compañero (hr_request.peer_needed); lo demas, a quien aprueba
// (hr_request.created).
func (s *Service) Create(ctx context.Context, actor authz.Actor, in RequestCreate) (EmployeeRequest, error) {
	p, err := parse(in)
	if err != nil {
		return EmployeeRequest{}, err
	}
	return database.InTxValue(ctx, s.db, func(q database.Querier) (EmployeeRequest, error) {
		sc, err := s.scopeOf(ctx, q, actor)
		if err != nil {
			return EmployeeRequest{}, err
		}
		subjectID, err := sc.subjectFor(in.EmployeeID)
		if err != nil {
			return EmployeeRequest{}, err
		}
		who, err := loadSubject(ctx, q, subjectID)
		if err != nil {
			return EmployeeRequest{}, err
		}
		if err := checkPast(p, sc.today); err != nil {
			return EmployeeRequest{}, err
		}
		if err := checkOverlap(ctx, q, who.id, p, nil); err != nil {
			return EmployeeRequest{}, err
		}
		shifts, err := employees.BaseShifts(ctx, q, []uuid.UUID{who.id}, p.from, p.to)
		if err != nil {
			return EmployeeRequest{}, err
		}
		n, withPay, status := 0.0, (*bool)(nil), "pending"
		switch in.Type {
		case "vacation":
			if n = shiftDays(shifts[who.id], p.from, p.to); n == 0 {
				return EmployeeRequest{}, ErrNoShiftDays.WithField("body.starts_on")
			}
			if err := s.checkBalance(ctx, q, who, n, nil, sc.today, who.userID == actor.UserID); err != nil {
				return EmployeeRequest{}, err
			}
			yes := true
			withPay = &yes
		case "leave":
			if p.hours > 0 {
				n = 1
				if p.hours <= 4 {
					n = 0.5
				}
			} else if n = shiftDays(shifts[who.id], p.from, p.to); n == 0 {
				return EmployeeRequest{}, ErrNoShiftDays.WithField("body.starts_on")
			}
			pay := reasonPay(*in.LeaveReason)
			withPay = &pay
		case "shift_swap":
			if err := checkSwap(ctx, q, who, p); err != nil {
				return EmployeeRequest{}, err
			}
			status = "awaiting_peer"
		}
		var id uuid.UUID
		if err := q.QueryRow(ctx, `
			INSERT INTO employee_requests (employee_id, type, status, starts_on, ends_on, start_time, end_time, days, leave_reason,
			                               with_pay, peer_employee_id, peer_date, note, created_by)
			VALUES ($1, $2, $3, $4, $5, $6::time, $7::time, $8, $9, $10, $11, $12, $13, $14) RETURNING id`,
			who.id, in.Type, status, p.from, p.to, p.startTime, p.endTime, n, in.LeaveReason, withPay,
			in.PeerEmployeeID, in.PeerDate, clean(in.Note), actor.UserID).Scan(&id); err != nil {
			return EmployeeRequest{}, err
		}
		if err := attach(ctx, q, actor, id, in.FileID); err != nil {
			return EmployeeRequest{}, err
		}
		r, err := s.visible(ctx, q, sc, id)
		if err != nil {
			return EmployeeRequest{}, err
		}
		if err := audit.Record(ctx, q, audit.Entry{
			Actor: &actor.UserID, Action: "hr_request.created", Entity: "employee_request", EntityID: &id,
			After: map[string]any{"number": r.Number, "employee": r.Employee.FullName, "type": r.Type, "starts_on": r.StartsOn,
				"ends_on": r.EndsOn, "days": r.Days},
		}); err != nil {
			return EmployeeRequest{}, err
		}
		if r.Status == "awaiting_peer" {
			return r, s.publish(ctx, q, actor, EventPeerNeeded, r, []uuid.UUID{r.Peer.UserID})
		}
		to, err := approvers(ctx, q, actor.TenantID, r)
		if err != nil {
			return EmployeeRequest{}, err
		}
		return r, s.publish(ctx, q, actor, EventCreated, r, to)
	})
}

// subjectFor decide de quien es la solicitud: la propia, o la de otro solo
// con hr.requests.manage.
func (sc scope) subjectFor(requested *uuid.UUID) (uuid.UUID, error) {
	if requested != nil && (sc.employee == nil || *requested != *sc.employee) {
		if !sc.all {
			return uuid.Nil, ErrForOthers
		}
		return *requested, nil
	}
	if sc.employee == nil {
		return uuid.Nil, ErrNoEmployee
	}
	return *sc.employee, nil
}

// checkPast: vacaciones y cambios de turno se piden por adelantado; un permiso
// puede registrarse hasta 30 dias despues (una incapacidad, una emergencia).
func checkPast(p parsed, today string) error {
	t, err := time.Parse(time.DateOnly, today)
	if err != nil {
		return err
	}
	limit := t
	if p.in.Type == "leave" {
		limit = t.AddDate(0, 0, -30)
	}
	if p.from.Before(limit) {
		return ErrPast.WithField("body.starts_on")
	}
	if p.in.Type == "shift_swap" && p.peerDate.Before(t) {
		return ErrPast.WithField("body.peer_date")
	}
	return nil
}

// checkOverlap: una ausencia no se cruza con otra pendiente o aprobada del
// mismo colaborador; un cambio de turno, con otro del mismo dia.
func checkOverlap(ctx context.Context, q database.Querier, employeeID uuid.UUID, p parsed, self *uuid.UUID) error {
	var clash bool
	var err error
	if p.in.Type == "shift_swap" {
		err = q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM employee_requests
			WHERE type = 'shift_swap' AND status IN ('awaiting_peer', 'pending', 'approved') AND ($4::uuid IS NULL OR id <> $4)
			  AND ((employee_id = $1 AND starts_on = $2) OR (peer_employee_id = $1 AND peer_date = $2)
			    OR (employee_id = $1 AND peer_date = $3) OR (peer_employee_id = $1 AND starts_on = $3)))`,
			employeeID, p.from, p.peerDate, self).Scan(&clash)
	} else {
		err = q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM employee_requests
			WHERE employee_id = $1 AND type IN ('vacation', 'leave') AND status IN ('pending', 'approved')
			  AND ($4::uuid IS NULL OR id <> $4) AND starts_on <= $3 AND ends_on >= $2)`,
			employeeID, p.from, p.to, self).Scan(&clash)
	}
	if err != nil {
		return err
	}
	if clash {
		return ErrOverlap.WithField("body.starts_on")
	}
	return nil
}

// checkSwap: compañero de la misma area; el colaborador trabaja el dia que da
// y el compañero el dia que le toma. Si los dias son distintos, cada uno debe
// descansar el dia que recibe, para no quedar con dos turnos.
func checkSwap(ctx context.Context, q database.Querier, who subject, p parsed) error {
	peer, err := loadSubject(ctx, q, *p.in.PeerEmployeeID)
	if errors.Is(err, ErrEmployee) {
		return ErrPeer.WithField("body.peer_employee_id")
	}
	if err != nil {
		return err
	}
	if peer.id == who.id {
		return ErrPeerSelf.WithField("body.peer_employee_id")
	}
	if peer.area != who.area {
		return ErrPeerArea.WithField("body.peer_employee_id")
	}
	if peer.terminated != nil && peer.terminated.Before(p.peerDate) {
		return ErrPeer.WithField("body.peer_employee_id")
	}
	err = checkOverlap(ctx, q, peer.id, parsed{in: RequestCreate{Type: "shift_swap"}, from: p.peerDate, peerDate: p.from}, nil)
	if errors.Is(err, ErrOverlap) {
		return ErrOverlap.WithField("body.peer_date")
	}
	if err != nil {
		return err
	}
	lo, hi := p.from, p.peerDate
	if hi.Before(lo) {
		lo, hi = hi, lo
	}
	shifts, err := employees.BaseShifts(ctx, q, []uuid.UUID{who.id, peer.id}, lo, hi)
	if err != nil {
		return err
	}
	give, take := p.from.Format(time.DateOnly), p.peerDate.Format(time.DateOnly)
	if shifts[who.id].Days[give] == nil {
		return ErrOwnShift.WithField("body.starts_on")
	}
	if shifts[peer.id].Days[take] == nil {
		return ErrPeerShift.WithField("body.peer_date")
	}
	if give != take && (shifts[peer.id].Days[give] != nil || shifts[who.id].Days[take] != nil) {
		return ErrSwapBusy.WithField("body.peer_date")
	}
	return nil
}

// attach liga la constancia: subida por quien pide, lista, del modulo
// hr_requests y sin otra entidad.
func attach(ctx context.Context, q database.Querier, actor authz.Actor, id uuid.UUID, file *uuid.UUID) error {
	if file == nil {
		return nil
	}
	tag, err := q.Exec(ctx, `
		UPDATE files SET entity_type = 'employee_request', entity_id = $1, updated_at = now()
		WHERE id = $2 AND module = 'hr_requests' AND kind = 'attachment' AND status = 'ready'
		  AND uploaded_by_user_id = $3 AND entity_id IS NULL`, id, *file, actor.UserID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrFile.WithField("body.file_id")
	}
	_, err = q.Exec(ctx, `UPDATE employee_requests SET file_id = $2 WHERE id = $1`, id, *file)
	return err
}

// balanceError es el 422 de "solo te quedan N dias".
func balanceError(available float64, own bool) error {
	var msg string
	switch {
	case available <= 0 && own:
		msg = "Aún no tienes días de vacaciones disponibles."
	case available <= 0:
		msg = "Aún no tiene días de vacaciones disponibles."
	default:
		who, unit := "te quedan", "días"
		if !own {
			who = "le quedan"
		}
		if available == 1 {
			who, unit = strings.TrimSuffix(who, "n"), "día"
		}
		msg = fmt.Sprintf("Solo %s %s %s de vacaciones.", who, strconv.FormatFloat(available, 'f', -1, 64), unit)
	}
	return apperr.New(apperr.KindValidation, msg).WithField("body.ends_on")
}

func clean(p *string) *string {
	if p == nil {
		return nil
	}
	v := strings.TrimSpace(*p)
	if v == "" {
		return nil
	}
	return &v
}
