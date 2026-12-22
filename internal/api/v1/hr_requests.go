package v1

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/smorareqs/argos-service/internal/api"
	"github.com/smorareqs/argos-service/internal/modules/auth"
	"github.com/smorareqs/argos-service/internal/modules/authz"
	"github.com/smorareqs/argos-service/internal/modules/employees"
	"github.com/smorareqs/argos-service/internal/modules/hrrequests"
)

// Turnos, cuadro de turnos y solicitudes del colaborador (fase07.md §4.3 y
// §4.4). No dependen de la bandera payroll.

// RequestParam es el id de la solicitud en la ruta.
type RequestParam struct {
	RequestID uuid.UUID `path:"request_id" format:"uuid"`
}

type (
	requestOutput     struct{ Body hrrequests.EmployeeRequest }
	requestListOutput struct {
		Body page[hrrequests.EmployeeRequest]
	}
	rosterOutput       struct{ Body hrrequests.Roster }
	shiftOutput        struct{ Body employees.ShiftTemplate }
	shiftListOutput    struct{ Body page[employees.ShiftTemplate] }
	coworkersOutput    struct{ Body page[hrrequests.Coworker] }
	leaveReasonsOutput struct{ Body page[hrrequests.LeaveReason] }
	balanceOutput      struct{ Body hrrequests.VacationBalance }
)

func registerHRRequests(v1 huma.API, svc *hrrequests.Service, team *employees.Service, guard *api.Guard) {
	grp := huma.NewGroup(v1)
	grp.UseSimpleModifier(func(op *huma.Operation) {
		op.Tags = []string{"solicitudes y turnos"}
		op.Security = api.Secured
	})
	anyRequests := guard.RequireAnyPermission(authz.HRRequestsOwn, authz.HRRequestsTeam, authz.HRRequestsManage)
	approvers := guard.RequireAnyPermission(authz.HRRequestsTeam, authz.HRRequestsManage)
	schedules := guard.RequirePermission(authz.HRSchedulesManage)
	planners := guard.RequireAnyPermission(authz.HRSchedulesManage, authz.HRSchedulesTeam)

	// --- Turnos ---
	huma.Register(grp, huma.Operation{
		OperationID: "list-shift-templates", Method: http.MethodGet, Path: "/shift-templates", Summary: "Turnos de la empresa",
		Description: "Activos primero, por hora de entrada.",
		Middlewares: guard.RequireAnyPermission(authz.HRSchedulesManage, authz.HRSchedulesTeam, authz.HRRequestsOwn, authz.HRRequestsTeam,
			authz.HRRequestsManage),
	}, authed(func(ctx context.Context, _ auth.Principal, _ *struct{}) (*shiftListOutput, error) {
		list, err := team.ShiftTemplates(ctx)
		return &shiftListOutput{Body: pageOf(list)}, err
	}))
	huma.Register(grp, huma.Operation{
		OperationID: "create-shift-template", Method: http.MethodPost, Path: "/shift-templates", Summary: "Nuevo turno",
		Description:   "Si la salida es menor o igual que la entrada, el turno cruza la medianoche (igual = 24 h). 422 body.code si la sigla ya existe.",
		DefaultStatus: http.StatusCreated, Middlewares: schedules, Errors: []int{http.StatusUnprocessableEntity},
	}, authed(func(ctx context.Context, p auth.Principal, in *struct {
		Body employees.ShiftTemplateInput
	},
	) (*shiftOutput, error) {
		out, err := team.CreateShiftTemplate(ctx, p.Actor(), in.Body)
		return &shiftOutput{Body: out}, err
	}))
	huma.Register(grp, huma.Operation{
		OperationID: "update-shift-template", Method: http.MethodPatch, Path: "/shift-templates/{shift_id}", Summary: "Editar turno",
		Description: "Desactivar no lo quita de las rotaciones que ya lo usan; solo deja de ofrecerse.",
		Middlewares: schedules, Errors: []int{http.StatusNotFound, http.StatusUnprocessableEntity},
	}, authed(func(ctx context.Context, p auth.Principal, in *struct {
		ShiftID uuid.UUID `path:"shift_id" format:"uuid"`
		Body    employees.ShiftTemplateInput
	},
	) (*shiftOutput, error) {
		out, err := team.UpdateShiftTemplate(ctx, p.Actor(), in.ShiftID, in.Body)
		return &shiftOutput{Body: out}, err
	}))

	// --- Cuadro de turnos ---
	huma.Register(grp, huma.Operation{
		OperationID: "roster", Method: http.MethodGet, Path: "/roster", Summary: "Cuadro de turnos",
		Description: "Hasta 62 dias. Todos con hr.schedules.manage o hr.requests.manage; con hr.requests.team o hr.schedules.team, su area " +
			"(administracion ve todas). Cada dia trae el turno (lo armado a mano, o su rotacion u horario semanal), los cambios aprobados " +
			"y las ausencias aprobadas. can_plan dice en que filas puede armar quien pide.",
		Middlewares: guard.RequireAnyPermission(authz.HRSchedulesManage, authz.HRSchedulesTeam, authz.HRRequestsTeam, authz.HRRequestsManage),
		Errors:      []int{http.StatusUnprocessableEntity},
	}, authed(func(ctx context.Context, p auth.Principal, in *struct {
		From string `query:"from" required:"true" format:"date"`
		To   string `query:"to" required:"true" format:"date"`
		Area string `query:"area" enum:"housekeeping,maintenance,front_desk,security,admin,other"`
	},
	) (*rosterOutput, error) {
		out, err := svc.Roster(ctx, p.Actor(), in.From, in.To, in.Area)
		return &rosterOutput{Body: out}, err
	}))
	huma.Register(grp, huma.Operation{
		OperationID: "plan-roster", Method: http.MethodPost, Path: "/roster/plan", Summary: "Armar dias del cuadro",
		Description: "Cada celda: un turno de la leyenda (con otro horario si ese dia cambia), solo un horario, descanso, permiso o asueto, " +
			"con una nota opcional; clear vuelve a su rotacion u horario semanal. Manda sobre la rotacion; los cambios de turno y las " +
			"ausencias aprobadas van encima. hr.schedules.manage arma todas las areas; hr.schedules.team, la suya (administracion, todas): " +
			"fuera de eso, 404. Devuelve el cuadro de las personas tocadas entre el primer y el ultimo dia. Publica roster.planned.",
		Middlewares: planners, Errors: []int{http.StatusNotFound, http.StatusUnprocessableEntity},
	}, authed(func(ctx context.Context, p auth.Principal, in *struct {
		Body hrrequests.PlanInput
	},
	) (*rosterOutput, error) {
		out, err := svc.Plan(ctx, p.Actor(), in.Body)
		return &rosterOutput{Body: out}, err
	}))
	huma.Register(grp, huma.Operation{
		OperationID: "copy-roster-week", Method: http.MethodPost, Path: "/roster/plan/copy", Summary: "Copiar una semana armada",
		Description: "Copia los turnos y descansos armados en los 7 dias desde from a los 7 dias desde to (reemplaza lo armado ahi). " +
			"Permisos, asuetos y notas no se copian. 422 body.from si esa semana no tiene nada armado. Publica roster.planned.",
		Middlewares: planners, Errors: []int{http.StatusUnprocessableEntity},
	}, authed(func(ctx context.Context, p auth.Principal, in *struct {
		Body hrrequests.CopyWeekInput
	},
	) (*rosterOutput, error) {
		out, err := svc.CopyWeek(ctx, p.Actor(), in.Body)
		return &rosterOutput{Body: out}, err
	}))
	huma.Register(grp, huma.Operation{
		OperationID: "my-roster", Method: http.MethodGet, Path: "/roster/me", Summary: "Mis turnos",
		Description: "Para la app. Sin fechas, cuatro semanas desde hoy. 404 si no tiene ficha laboral.",
		Middlewares: guard.RequirePermission(authz.HRRequestsOwn), Errors: []int{http.StatusNotFound, http.StatusUnprocessableEntity},
	}, authed(func(ctx context.Context, p auth.Principal, in *struct {
		From string `query:"from" format:"date"`
		To   string `query:"to" format:"date"`
	},
	) (*rosterOutput, error) {
		out, err := svc.RosterMe(ctx, p.Actor(), in.From, in.To)
		return &rosterOutput{Body: out}, err
	}))
	huma.Register(grp, huma.Operation{
		OperationID: "coworkers", Method: http.MethodGet, Path: "/hr/coworkers", Summary: "Compañeros de area con su turno",
		Description: "Para elegir con quien cambiar un turno: los de la misma area y su turno de ese dia (null = descansa o esta ausente).",
		Middlewares: guard.RequirePermission(authz.HRRequestsOwn), Errors: []int{http.StatusNotFound, http.StatusUnprocessableEntity},
	}, authed(func(ctx context.Context, p auth.Principal, in *struct {
		Date string `query:"date" required:"true" format:"date"`
	},
	) (*coworkersOutput, error) {
		list, err := svc.Coworkers(ctx, p.Actor(), in.Date)
		return &coworkersOutput{Body: pageOf(list)}, err
	}))

	// --- Solicitudes ---
	huma.Register(grp, huma.Operation{
		OperationID: "leave-reasons", Method: http.MethodGet, Path: "/hr/leave-reasons", Summary: "Motivos de permiso",
		Description: "Con el goce de salario y los dias que se sugieren al aprobar.", Middlewares: anyRequests,
	}, authed(func(context.Context, auth.Principal, *struct{}) (*leaveReasonsOutput, error) {
		return &leaveReasonsOutput{Body: pageOf(hrrequests.LeaveReasons)}, nil
	}))
	huma.Register(grp, huma.Operation{
		OperationID: "vacation-balance", Method: http.MethodGet, Path: "/hr/vacation-balance", Summary: "Saldo de vacaciones",
		Description: "15 dias habiles por año de servicio cumplido (se suman hasta 5 periodos). Por defecto, el propio; " +
			"de otro, solo quien aprueba sus solicitudes (404 si no).",
		Middlewares: anyRequests, Errors: []int{http.StatusNotFound},
	}, authed(func(ctx context.Context, p auth.Principal, in *struct {
		EmployeeID uuid.UUID `query:"employee_id" format:"uuid"`
	},
	) (*balanceOutput, error) {
		out, err := svc.VacationBalance(ctx, p.Actor(), optionalID(in.EmployeeID))
		return &balanceOutput{Body: out}, err
	}))
	huma.Register(grp, huma.Operation{
		OperationID: "list-hr-requests", Method: http.MethodGet, Path: "/hr/requests", Summary: "Solicitudes",
		Description: "Las mas recientes primero. Con hr.requests.own, las suyas y los cambios que debe aceptar; con .team, " +
			"ademas las de su area; con .manage, todas. mine=true deja solo las propias.",
		Middlewares: anyRequests, Errors: []int{http.StatusUnprocessableEntity},
	}, authed(func(ctx context.Context, p auth.Principal, in *struct {
		Status     string    `query:"status" enum:"awaiting_peer,pending,approved,rejected,cancelled"`
		Type       string    `query:"type" enum:"vacation,leave,shift_swap"`
		EmployeeID uuid.UUID `query:"employee_id" format:"uuid"`
		Mine       bool      `query:"mine"`
		Cursor     string    `query:"cursor" maxLength:"512"`
		Limit      int       `query:"limit" minimum:"0" maximum:"500"`
	},
	) (*requestListOutput, error) {
		items, next, err := svc.List(ctx, p.Actor(), hrrequests.Filter{
			Status: in.Status, Type: in.Type, EmployeeID: optionalID(in.EmployeeID), Mine: in.Mine, Cursor: in.Cursor, Limit: in.Limit,
		})
		return &requestListOutput{Body: page[hrrequests.EmployeeRequest]{Items: items, NextCursor: next}}, err
	}))
	huma.Register(grp, huma.Operation{
		OperationID: "create-hr-request", Method: http.MethodPost, Path: "/hr/requests", Summary: "Nueva solicitud",
		Description: "Vacaciones, permiso o cambio de turno. 422: body.ends_on (saldo), body.starts_on (pasada, se cruza o sin turno), " +
			"body.peer_date (el compañero no tiene turno). Publica hr_request.created o, en un cambio, hr_request.peer_needed.",
		DefaultStatus: http.StatusCreated, Middlewares: anyRequests,
		Errors: []int{http.StatusForbidden, http.StatusUnprocessableEntity},
	}, authed(func(ctx context.Context, p auth.Principal, in *struct {
		Body hrrequests.RequestCreate
	},
	) (*requestOutput, error) {
		out, err := svc.Create(ctx, p.Actor(), in.Body)
		return &requestOutput{Body: out}, err
	}))
	huma.Register(grp, huma.Operation{
		OperationID: "get-hr-request", Method: http.MethodGet, Path: "/hr/requests/{request_id}", Summary: "Solicitud",
		Middlewares: anyRequests, Errors: []int{http.StatusNotFound},
	}, authed(func(ctx context.Context, p auth.Principal, in *RequestParam) (*requestOutput, error) {
		out, err := svc.Get(ctx, p.Actor(), in.RequestID)
		return &requestOutput{Body: out}, err
	}))
	huma.Register(grp, huma.Operation{
		OperationID: "respond-hr-request", Method: http.MethodPost, Path: "/hr/requests/{request_id}/peer", Summary: "Responder un cambio de turno",
		Description: "Solo el compañero, mientras espera su respuesta (409 si ya no). Si acepta, pasa a quien aprueba.",
		Middlewares: guard.RequirePermission(authz.HRRequestsOwn), Errors: []int{http.StatusNotFound, http.StatusConflict},
	}, authed(func(ctx context.Context, p auth.Principal, in *struct {
		RequestParam
		Body hrrequests.PeerResponse
	},
	) (*requestOutput, error) {
		out, err := svc.Respond(ctx, p.Actor(), in.RequestID, in.Body)
		return &requestOutput{Body: out}, err
	}))
	huma.Register(grp, huma.Operation{
		OperationID: "approve-hr-request", Method: http.MethodPost, Path: "/hr/requests/{request_id}/approve", Summary: "Aprobar",
		Description: "Solo pendientes de su area (o todas con .manage); nunca la propia (403). Puede corregir los dias y el goce. " +
			"Publica hr_request.decided.",
		Middlewares: approvers, Errors: []int{http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity},
	}, authed(func(ctx context.Context, p auth.Principal, in *struct {
		RequestParam
		Body hrrequests.Approve
	},
	) (*requestOutput, error) {
		out, err := svc.Approve(ctx, p.Actor(), in.RequestID, in.Body)
		return &requestOutput{Body: out}, err
	}))
	huma.Register(grp, huma.Operation{
		OperationID: "reject-hr-request", Method: http.MethodPost, Path: "/hr/requests/{request_id}/reject", Summary: "Rechazar",
		Description: "Con motivo. Mismas reglas que aprobar. Publica hr_request.decided.",
		Middlewares: approvers, Errors: []int{http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity},
	}, authed(func(ctx context.Context, p auth.Principal, in *struct {
		RequestParam
		Body hrrequests.Reject
	},
	) (*requestOutput, error) {
		out, err := svc.Reject(ctx, p.Actor(), in.RequestID, in.Body)
		return &requestOutput{Body: out}, err
	}))
	huma.Register(grp, huma.Operation{
		OperationID: "cancel-hr-request", Method: http.MethodPost, Path: "/hr/requests/{request_id}/cancel", Summary: "Cancelar",
		Description: "Quien la pidio o .manage, mientras este pendiente o antes de que empiece (409 si ya no). Publica hr_request.cancelled.",
		Middlewares: anyRequests, Errors: []int{http.StatusForbidden, http.StatusNotFound, http.StatusConflict},
	}, authed(func(ctx context.Context, p auth.Principal, in *RequestParam) (*requestOutput, error) {
		out, err := svc.Cancel(ctx, p.Actor(), in.RequestID)
		return &requestOutput{Body: out}, err
	}))
}
