// Package hrrequests lleva las solicitudes del colaborador (vacaciones,
// permisos para ausentarse y cambios de turno) con aprobacion por area, el
// saldo de vacaciones y el cuadro de turnos (fase07.md §4.3 y §4.4, parte de
// Persona A). Pedido del cliente en la demo del 2026-12-04.
package hrrequests

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/smorareqs/argos-service/internal/core/apperr"
	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/core/events"
	"github.com/smorareqs/argos-service/internal/core/paging"
	"github.com/smorareqs/argos-service/internal/core/storage"
	"github.com/smorareqs/argos-service/internal/modules/authz"
	"github.com/smorareqs/argos-service/internal/modules/employees"
)

// Eventos (B manda el push y lo muestra en la app). Data es
// EmployeeRequestEvent.
const (
	// EventCreated: la solicitud espera aprobacion (al crearla o cuando el
	// compañero acepta el cambio de turno). Va a quienes la pueden aprobar.
	EventCreated = "hr_request.created"
	// EventPeerNeeded: un cambio de turno espera que el compañero acepte.
	EventPeerNeeded = "hr_request.peer_needed"
	// EventDecided: aprobada o rechazada (tambien cuando el compañero rechaza).
	// Va al colaborador y, en un cambio de turno, al compañero.
	EventDecided = "hr_request.decided"
	// EventCancelled: va al colaborador, al compañero y a quien la habia
	// aprobado, menos a quien cancela.
	EventCancelled = "hr_request.cancelled"
)

// EmployeeRequestEvent es el Data de los eventos hr_request.*.
type EmployeeRequestEvent struct {
	Request          EmployeeRequest
	RecipientUserIDs []uuid.UUID
}

// Person es el colaborador de la solicitud.
type Person struct {
	ID       uuid.UUID `json:"id" format:"uuid" doc:"Id de la ficha laboral."`
	UserID   uuid.UUID `json:"user_id" format:"uuid"`
	FullName string    `json:"full_name"`
	Position string    `json:"position"`
	Area     string    `json:"area" enum:"housekeeping,maintenance,front_desk,security,admin,other"`
}

// Peer es el compañero de un cambio de turno.
type Peer struct {
	ID       uuid.UUID `json:"id" format:"uuid"`
	UserID   uuid.UUID `json:"user_id" format:"uuid"`
	FullName string    `json:"full_name"`
}

// Can dice que puede hacer quien pide la solicitud con ella.
type Can struct {
	Approve bool `json:"approve"`
	Reject  bool `json:"reject"`
	Cancel  bool `json:"cancel"`
	Respond bool `json:"respond" doc:"Es el compañero y el cambio espera su respuesta."`
}

// EmployeeRequest es una solicitud.
type EmployeeRequest struct {
	ID              uuid.UUID  `db:"id" json:"id" format:"uuid"`
	Number          int        `db:"number" json:"number"`
	Type            string     `db:"type" json:"type" enum:"vacation,leave,shift_swap"`
	Status          string     `db:"status" json:"status" enum:"awaiting_peer,pending,approved,rejected,cancelled"`
	Employee        Person     `db:"employee" json:"employee"`
	StartsOn        string     `db:"starts_on" json:"starts_on" format:"date" doc:"En un cambio de turno, el dia que el colaborador da."`
	EndsOn          string     `db:"ends_on" json:"ends_on" format:"date"`
	StartTime       *string    `db:"start_time" json:"start_time" nullable:"true" doc:"Permiso por horas (HH:MM)."`
	EndTime         *string    `db:"end_time" json:"end_time" nullable:"true"`
	Days            float64    `db:"days" json:"days" doc:"Dias con turno que cubre (medio dia en permisos de hasta 4 h)."`
	LeaveReason     *string    `db:"leave_reason" json:"leave_reason" nullable:"true" enum:"medical,igss,personal,bereavement,marriage,birth,court,study,other"`
	WithPay         *bool      `db:"with_pay" json:"with_pay" nullable:"true"`
	Peer            *Peer      `db:"peer" json:"peer" doc:"Solo en un cambio de turno; si no, null."`
	PeerDate        *string    `db:"peer_date" json:"peer_date" format:"date" nullable:"true" doc:"Dia del compañero que el colaborador toma."`
	PeerRespondedAt *time.Time `db:"peer_responded_at" json:"peer_responded_at" nullable:"true"`
	Note            *string    `db:"note" json:"note" nullable:"true"`
	DecisionNote    *string    `db:"decision_note" json:"decision_note" nullable:"true"`
	DecidedByName   *string    `db:"decided_by_name" json:"decided_by_name" nullable:"true"`
	DecidedAt       *time.Time `db:"decided_at" json:"decided_at" nullable:"true"`
	FileURL         *string    `db:"-" json:"file_url" nullable:"true" doc:"Constancia, URL firmada (15 min)."`
	CreatedAt       time.Time  `db:"created_at" json:"created_at"`
	UpdatedAt       time.Time  `db:"updated_at" json:"updated_at"`
	Can             Can        `db:"-" json:"can"`

	decidedBy *uuid.UUID
	fileKey   *string
}

// Filter filtra la lista.
type Filter struct {
	Status     string
	Type       string
	EmployeeID *uuid.UUID
	Mine       bool
	Cursor     string
	Limit      int
}

// Errores del modulo.
var (
	ErrNotFound       = apperr.New(apperr.KindNotFound, "La solicitud no existe.")
	ErrNoEmployee     = apperr.New(apperr.KindValidation, "Necesitas una ficha laboral para hacer solicitudes.")
	ErrEmployee       = apperr.New(apperr.KindValidation, "Elige un colaborador con ficha laboral.")
	ErrForOthers      = apperr.New(apperr.KindPermissionDenied, "Solo RR. HH. puede hacer una solicitud por otra persona.")
	ErrDates          = apperr.New(apperr.KindValidation, "Revisa las fechas: el fin no puede ser antes del inicio.")
	ErrTooLong        = apperr.New(apperr.KindValidation, "Una solicitud cubre hasta 90 días.")
	ErrPast           = apperr.New(apperr.KindValidation, "Esa fecha ya pasó.")
	ErrOverlap        = apperr.New(apperr.KindValidation, "Se cruza con otra solicitud pendiente o aprobada.")
	ErrNoShiftDays    = apperr.New(apperr.KindValidation, "En esas fechas no hay días con turno.")
	ErrHours          = apperr.New(apperr.KindValidation, "Para un permiso por horas indica entrada y salida del mismo día.")
	ErrReason         = apperr.New(apperr.KindValidation, "Indica el motivo del permiso.")
	ErrNotLeave       = apperr.New(apperr.KindValidation, "El motivo y las horas solo van en un permiso.")
	ErrPeer           = apperr.New(apperr.KindValidation, "Elige al compañero con quien cambias el turno.")
	ErrNoSwap         = apperr.New(apperr.KindValidation, "El compañero y su día solo van en un cambio de turno.")
	ErrOwnShift       = apperr.New(apperr.KindValidation, "Ese día no tienes turno que cambiar.")
	ErrPeerShift      = apperr.New(apperr.KindValidation, "Tu compañero no tiene turno ese día.")
	ErrSwapBusy       = apperr.New(apperr.KindValidation, "Para cambiar días distintos, tu compañero debe descansar el día que le das y tú el día que tomas.")
	ErrNotPending     = apperr.New(apperr.KindAlreadyExists, "La solicitud ya no está pendiente.")
	ErrNotAwaiting    = apperr.New(apperr.KindAlreadyExists, "El cambio de turno ya no espera tu respuesta.")
	ErrOwnApproval    = apperr.New(apperr.KindPermissionDenied, "No puedes decidir sobre tu propia solicitud.")
	ErrNotApprover    = apperr.New(apperr.KindPermissionDenied, "Esta solicitud la aprueba otra área.")
	ErrRejectNote     = apperr.New(apperr.KindValidation, "Escribe el motivo del rechazo.")
	ErrCannotCancel   = apperr.New(apperr.KindAlreadyExists, "Ya no se puede cancelar: empezó o ya se decidió.")
	ErrFile           = apperr.New(apperr.KindValidation, "La constancia no se subió bien. Vuelve a adjuntarla.")
	ErrDaysEdit       = apperr.New(apperr.KindValidation, "Los días van de 0 a 90, en medios días.")
	ErrRosterRange    = apperr.New(apperr.KindValidation, "El cuadro de turnos abarca hasta 62 días.")
	ErrRosterDate     = apperr.New(apperr.KindValidation, "La fecha no es válida (AAAA-MM-DD).")
	ErrNotEmployee    = apperr.New(apperr.KindNotFound, "No tienes ficha laboral en esta empresa.")
	ErrPersonNotFound = apperr.New(apperr.KindNotFound, "Ese colaborador no existe.")
	ErrCancelOwner    = apperr.New(apperr.KindPermissionDenied, "Solo quien la pidió o RR. HH. puede cancelarla.")
)

// Service contiene los casos de uso.
type Service struct {
	db      *database.DB
	storage *storage.Service
	bus     *events.Bus
	log     *slog.Logger
	now     func() time.Time
}

// NewService crea el servicio.
func NewService(db *database.DB, st *storage.Service, bus *events.Bus, log *slog.Logger) *Service {
	return &Service{db: db, storage: st, bus: bus, log: log, now: time.Now}
}

// --- Alcance -----------------------------------------------------------------------

// scope es lo que el actor ve y aprueba.
type scope struct {
	actor authz.Actor
	all   bool     // hr.requests.manage: ve y aprueba todas
	areas []string // hr.requests.team: aprueba las de estas areas
	// planAreas: areas cuyo cuadro arma dia por dia (hr.schedules.manage:
	// todas; hr.schedules.team: la suya, o todas si es de administracion).
	planAreas []string
	employee  *uuid.UUID // su ficha, si tiene
	area      string
	today     string
}

// teamAreas son las areas que aprueba quien tiene hr.requests.team: la suya;
// administracion (supervisores) ve todas.
func teamAreas(area string) []string {
	if area == "admin" {
		return employees.Areas
	}
	return []string{area}
}

func (s *Service) scopeOf(ctx context.Context, q database.Querier, actor authz.Actor) (scope, error) {
	sc := scope{actor: actor, all: actor.Permissions[authz.HRRequestsManage], areas: []string{}, planAreas: []string{}}
	if actor.Permissions[authz.HRSchedulesManage] {
		sc.planAreas = employees.Areas
	}
	today, err := s.today(ctx, q)
	if err != nil {
		return sc, err
	}
	sc.today = today
	var id uuid.UUID
	err = q.QueryRow(ctx, `SELECT id, area FROM employees WHERE user_id = $1`, actor.UserID).Scan(&id, &sc.area)
	if errors.Is(err, pgx.ErrNoRows) {
		return sc, nil
	}
	if err != nil {
		return sc, err
	}
	sc.employee = &id
	if actor.Permissions[authz.HRRequestsTeam] {
		sc.areas = teamAreas(sc.area)
	}
	if actor.Permissions[authz.HRSchedulesTeam] && !actor.Permissions[authz.HRSchedulesManage] {
		sc.planAreas = teamAreas(sc.area)
	}
	return sc, nil
}

// markPlannable marca las filas del cuadro que el actor puede armar.
func (sc scope) markPlannable(people []RosterPerson) {
	for i := range people {
		people[i].CanPlan = slices.Contains(sc.planAreas, people[i].Area)
	}
}

// approves dice si el actor decide sobre la solicitud (nunca la propia).
func (sc scope) approves(r EmployeeRequest) bool {
	if r.Employee.UserID == sc.actor.UserID {
		return false
	}
	return sc.all || slices.Contains(sc.areas, r.Employee.Area)
}

func (sc scope) sees(r EmployeeRequest) bool {
	return sc.all || r.Employee.UserID == sc.actor.UserID || (r.Peer != nil && r.Peer.UserID == sc.actor.UserID) ||
		slices.Contains(sc.areas, r.Employee.Area)
}

func (sc scope) can(r EmployeeRequest) Can {
	decide := r.Status == "pending" && sc.approves(r)
	open := r.Status == "awaiting_peer" || r.Status == "pending" || (r.Status == "approved" && r.StartsOn > sc.today)
	return Can{
		Approve: decide, Reject: decide,
		Cancel:  open && (sc.all || r.Employee.UserID == sc.actor.UserID),
		Respond: r.Status == "awaiting_peer" && r.Peer != nil && r.Peer.UserID == sc.actor.UserID,
	}
}

func (s *Service) today(ctx context.Context, q database.Querier) (string, error) {
	var d string
	err := q.QueryRow(ctx, `
		SELECT to_char(($1::timestamptz AT TIME ZONE coalesce(
		         (SELECT timezone FROM shared.tenants WHERE schema_name = current_schema()), 'America/Guatemala'))::date,
		       'YYYY-MM-DD')`, s.now()).Scan(&d)
	return d, err
}

// --- Lectura -----------------------------------------------------------------------

const selectRequest = `
	SELECT r.id, r.number, r.type, r.status,
	       jsonb_build_object('id', em.id, 'user_id', em.user_id, 'full_name', u.full_name, 'position', em.position,
	                          'area', em.area) AS employee,
	       to_char(r.starts_on, 'YYYY-MM-DD') AS starts_on, to_char(r.ends_on, 'YYYY-MM-DD') AS ends_on,
	       to_char(r.start_time, 'HH24:MI') AS start_time, to_char(r.end_time, 'HH24:MI') AS end_time,
	       r.days::float8 AS days, r.leave_reason, r.with_pay,
	       CASE WHEN pe.id IS NULL THEN NULL
	            ELSE jsonb_build_object('id', pe.id, 'user_id', pe.user_id, 'full_name', pu.full_name) END AS peer,
	       to_char(r.peer_date, 'YYYY-MM-DD') AS peer_date, r.peer_responded_at, r.note, r.decision_note,
	       r.decided_by, db.full_name AS decided_by_name, r.decided_at, f.s3_key AS file_key, r.created_at, r.updated_at
	FROM employee_requests r
	JOIN employees em ON em.id = r.employee_id
	JOIN shared.users u ON u.id = em.user_id
	LEFT JOIN employees pe ON pe.id = r.peer_employee_id
	LEFT JOIN shared.users pu ON pu.id = pe.user_id
	LEFT JOIN shared.users db ON db.id = r.decided_by
	LEFT JOIN files f ON f.id = r.file_id AND f.status = 'ready'`

func (s *Service) query(ctx context.Context, q database.Querier, sc scope, where string, args ...any) ([]EmployeeRequest, error) {
	rows, err := q.Query(ctx, selectRequest+` WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EmployeeRequest{}
	for rows.Next() {
		var r EmployeeRequest
		if err := rows.Scan(&r.ID, &r.Number, &r.Type, &r.Status, &r.Employee, &r.StartsOn, &r.EndsOn, &r.StartTime, &r.EndTime,
			&r.Days, &r.LeaveReason, &r.WithPay, &r.Peer, &r.PeerDate, &r.PeerRespondedAt, &r.Note, &r.DecisionNote,
			&r.decidedBy, &r.DecidedByName, &r.DecidedAt, &r.fileKey, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Can = sc.can(out[i])
		if out[i].fileKey != nil {
			url, err := s.storage.PresignDownload(ctx, sc.actor.TenantID, *out[i].fileKey, 15*time.Minute)
			if err != nil {
				return nil, err
			}
			out[i].FileURL = &url
		}
	}
	return out, nil
}

// List lista las solicitudes que el actor ve, las mas recientes primero.
func (s *Service) List(ctx context.Context, actor authz.Actor, f Filter) ([]EmployeeRequest, *string, error) {
	key, err := paging.Decode(f.Cursor, 2)
	if err != nil {
		return nil, nil, err
	}
	limit := paging.Limit(f.Limit)
	var afterAt, afterID *string
	if key != nil {
		afterAt, afterID = &key[0], &key[1]
	}
	list, err := database.InTxValue(ctx, s.db, func(q database.Querier) ([]EmployeeRequest, error) {
		sc, err := s.scopeOf(ctx, q, actor)
		if err != nil {
			return nil, err
		}
		return s.query(ctx, q, sc, `($1::bool OR em.user_id = $2 OR pe.user_id = $2 OR em.area = ANY($3::text[]))
			AND (NOT $4::bool OR em.user_id = $2 OR pe.user_id = $2)
			AND ($5 = '' OR r.status = $5) AND ($6 = '' OR r.type = $6)
			AND ($7::uuid IS NULL OR r.employee_id = $7 OR r.peer_employee_id = $7)
			AND ($8::timestamptz IS NULL OR (r.created_at, r.id) < ($8::timestamptz, $9::uuid))
			ORDER BY r.created_at DESC, r.id DESC LIMIT $10`,
			sc.all, actor.UserID, sc.areas, f.Mine, f.Status, f.Type, f.EmployeeID, afterAt, afterID, limit+1)
	})
	if err != nil {
		return nil, nil, err
	}
	page, next := paging.Page(list, limit, func(r EmployeeRequest) []string {
		return []string{r.CreatedAt.Format(time.RFC3339Nano), r.ID.String()}
	})
	return page, next, nil
}

// Get devuelve una solicitud que el actor ve (404 si no).
func (s *Service) Get(ctx context.Context, actor authz.Actor, id uuid.UUID) (EmployeeRequest, error) {
	return database.InTxValue(ctx, s.db, func(q database.Querier) (EmployeeRequest, error) {
		sc, err := s.scopeOf(ctx, q, actor)
		if err != nil {
			return EmployeeRequest{}, err
		}
		return s.visible(ctx, q, sc, id)
	})
}

func (s *Service) visible(ctx context.Context, q database.Querier, sc scope, id uuid.UUID) (EmployeeRequest, error) {
	list, err := s.query(ctx, q, sc, `r.id = $1`, id)
	if err != nil {
		return EmployeeRequest{}, err
	}
	if len(list) == 0 || !sc.sees(list[0]) {
		return EmployeeRequest{}, ErrNotFound
	}
	return list[0], nil
}

// lock bloquea la fila para decidir sobre ella.
func lock(ctx context.Context, q database.Querier, id uuid.UUID) error {
	var x uuid.UUID
	err := q.QueryRow(ctx, `SELECT id FROM employee_requests WHERE id = $1 FOR UPDATE`, id).Scan(&x)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}
