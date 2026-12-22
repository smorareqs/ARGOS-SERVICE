package hrrequests

import (
	"context"
	"math"
	"slices"

	"github.com/google/uuid"

	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/core/events"
	"github.com/smorareqs/argos-service/internal/modules/audit"
	"github.com/smorareqs/argos-service/internal/modules/authz"
)

// PeerResponse es el cuerpo de POST /hr/requests/{id}/peer.
type PeerResponse struct {
	_      struct{} `additionalProperties:"true"`
	Accept bool     `json:"accept"`
	Note   *string  `json:"note,omitempty" maxLength:"1000"`
}

// Approve es el cuerpo de POST /hr/requests/{id}/approve.
type Approve struct {
	_       struct{} `additionalProperties:"true"`
	Note    *string  `json:"note,omitempty" maxLength:"1000"`
	Days    *float64 `json:"days,omitempty" minimum:"0" maximum:"90" doc:"Corrige los dias contados (en medios dias)."`
	WithPay *bool    `json:"with_pay,omitempty" doc:"Vacaciones y permisos: con goce de salario."`
}

// Reject es el cuerpo de POST /hr/requests/{id}/reject.
type Reject struct {
	_    struct{} `additionalProperties:"true"`
	Note string   `json:"note" minLength:"3" maxLength:"1000" doc:"Motivo; lo ve el colaborador."`
}

// Respond es la respuesta del compañero a un cambio de turno: si acepta, pasa a
// quien aprueba; si no, queda rechazada.
func (s *Service) Respond(ctx context.Context, actor authz.Actor, id uuid.UUID, in PeerResponse) (EmployeeRequest, error) {
	return database.InTxValue(ctx, s.db, func(q database.Querier) (EmployeeRequest, error) {
		sc, r, err := s.locked(ctx, q, actor, id)
		if err != nil {
			return EmployeeRequest{}, err
		}
		if r.Peer == nil || r.Peer.UserID != actor.UserID {
			return EmployeeRequest{}, ErrNotFound
		}
		if r.Status != "awaiting_peer" {
			return EmployeeRequest{}, ErrNotAwaiting
		}
		note := clean(in.Note)
		if in.Accept {
			_, err = q.Exec(ctx, `UPDATE employee_requests SET status = 'pending', peer_responded_at = now(), updated_at = now()
				WHERE id = $1`, id)
		} else {
			_, err = q.Exec(ctx, `UPDATE employee_requests SET status = 'rejected', peer_responded_at = now(), decided_by = $2,
				decided_at = now(), decision_note = coalesce($3, 'Tu compañero no aceptó el cambio.'), updated_at = now()
				WHERE id = $1`, id, actor.UserID, note)
		}
		if err != nil {
			return EmployeeRequest{}, err
		}
		if r, err = s.visible(ctx, q, sc, id); err != nil {
			return EmployeeRequest{}, err
		}
		action := map[bool]string{true: "hr_request.peer_accepted", false: "hr_request.peer_rejected"}[in.Accept]
		if err := audit.Record(ctx, q, audit.Entry{
			Actor: &actor.UserID, Action: action, Entity: "employee_request", EntityID: &id,
			After: map[string]any{"number": r.Number, "note": note},
		}); err != nil {
			return EmployeeRequest{}, err
		}
		if !in.Accept {
			return r, s.publish(ctx, q, actor, EventDecided, r, []uuid.UUID{r.Employee.UserID})
		}
		to, err := approvers(ctx, q, actor.TenantID, r)
		if err != nil {
			return EmployeeRequest{}, err
		}
		return r, s.publish(ctx, q, actor, EventCreated, r, to)
	})
}

// Approve aprueba una solicitud pendiente de su area (o de todas con
// hr.requests.manage). En vacaciones vuelve a revisar el saldo.
func (s *Service) Approve(ctx context.Context, actor authz.Actor, id uuid.UUID, in Approve) (EmployeeRequest, error) {
	if in.Days != nil && (*in.Days < 0 || *in.Days > MaxRequestDays || math.Mod(*in.Days*2, 1) != 0) {
		return EmployeeRequest{}, ErrDaysEdit.WithField("body.days")
	}
	return database.InTxValue(ctx, s.db, func(q database.Querier) (EmployeeRequest, error) {
		sc, r, err := s.deciding(ctx, q, actor, id)
		if err != nil {
			return EmployeeRequest{}, err
		}
		n := r.Days
		if in.Days != nil {
			n = *in.Days
		}
		if r.Type == "vacation" {
			who, err := loadSubject(ctx, q, r.Employee.ID)
			if err != nil {
				return EmployeeRequest{}, err
			}
			if err := s.checkBalance(ctx, q, who, n, &r.ID, sc.today, false); err != nil {
				return EmployeeRequest{}, err
			}
		}
		withPay := r.WithPay
		if in.WithPay != nil && r.Type != "shift_swap" {
			withPay = in.WithPay
		}
		if _, err := q.Exec(ctx, `UPDATE employee_requests SET status = 'approved', days = $2, with_pay = $3, decided_by = $4,
			decided_at = now(), decision_note = $5, updated_at = now() WHERE id = $1`,
			id, n, withPay, actor.UserID, clean(in.Note)); err != nil {
			return EmployeeRequest{}, err
		}
		return s.decided(ctx, q, sc, r, "hr_request.approved")
	})
}

// Reject rechaza una solicitud pendiente con su motivo.
func (s *Service) Reject(ctx context.Context, actor authz.Actor, id uuid.UUID, in Reject) (EmployeeRequest, error) {
	note := clean(&in.Note)
	if note == nil {
		return EmployeeRequest{}, ErrRejectNote.WithField("body.note")
	}
	return database.InTxValue(ctx, s.db, func(q database.Querier) (EmployeeRequest, error) {
		sc, r, err := s.deciding(ctx, q, actor, id)
		if err != nil {
			return EmployeeRequest{}, err
		}
		if _, err := q.Exec(ctx, `UPDATE employee_requests SET status = 'rejected', decided_by = $2, decided_at = now(),
			decision_note = $3, updated_at = now() WHERE id = $1`, id, actor.UserID, *note); err != nil {
			return EmployeeRequest{}, err
		}
		return s.decided(ctx, q, sc, r, "hr_request.rejected")
	})
}

// Cancel cancela una solicitud: quien la pidio o hr.requests.manage, mientras
// este pendiente o antes de que empiece.
func (s *Service) Cancel(ctx context.Context, actor authz.Actor, id uuid.UUID) (EmployeeRequest, error) {
	return database.InTxValue(ctx, s.db, func(q database.Querier) (EmployeeRequest, error) {
		sc, r, err := s.locked(ctx, q, actor, id)
		if err != nil {
			return EmployeeRequest{}, err
		}
		if !sc.all && r.Employee.UserID != actor.UserID {
			return EmployeeRequest{}, ErrCancelOwner
		}
		if !r.Can.Cancel {
			return EmployeeRequest{}, ErrCannotCancel
		}
		if _, err := q.Exec(ctx, `UPDATE employee_requests SET status = 'cancelled', updated_at = now() WHERE id = $1`, id); err != nil {
			return EmployeeRequest{}, err
		}
		before := r.Status
		if r, err = s.visible(ctx, q, sc, id); err != nil {
			return EmployeeRequest{}, err
		}
		if err := audit.Record(ctx, q, audit.Entry{
			Actor: &actor.UserID, Action: "hr_request.cancelled", Entity: "employee_request", EntityID: &id,
			Before: map[string]any{"status": before}, After: map[string]any{"number": r.Number, "status": r.Status},
		}); err != nil {
			return EmployeeRequest{}, err
		}
		to := []uuid.UUID{r.Employee.UserID}
		if r.Peer != nil {
			to = append(to, r.Peer.UserID)
		}
		if r.decidedBy != nil {
			to = append(to, *r.decidedBy)
		}
		return r, s.publish(ctx, q, actor, EventCancelled, r, to)
	})
}

// locked bloquea la solicitud y la devuelve si el actor la ve.
func (s *Service) locked(ctx context.Context, q database.Querier, actor authz.Actor, id uuid.UUID) (scope, EmployeeRequest, error) {
	if err := lock(ctx, q, id); err != nil {
		return scope{}, EmployeeRequest{}, err
	}
	sc, err := s.scopeOf(ctx, q, actor)
	if err != nil {
		return scope{}, EmployeeRequest{}, err
	}
	r, err := s.visible(ctx, q, sc, id)
	return sc, r, err
}

// deciding comprueba que el actor puede aprobar o rechazar la solicitud.
func (s *Service) deciding(ctx context.Context, q database.Querier, actor authz.Actor, id uuid.UUID) (scope, EmployeeRequest, error) {
	sc, r, err := s.locked(ctx, q, actor, id)
	switch {
	case err != nil:
		return sc, r, err
	case r.Employee.UserID == actor.UserID:
		return sc, r, ErrOwnApproval
	case !sc.approves(r):
		return sc, r, ErrNotApprover
	case r.Status != "pending":
		return sc, r, ErrNotPending
	}
	return sc, r, nil
}

func (s *Service) decided(ctx context.Context, q database.Querier, sc scope, before EmployeeRequest, action string) (EmployeeRequest, error) {
	r, err := s.visible(ctx, q, sc, before.ID)
	if err != nil {
		return EmployeeRequest{}, err
	}
	if err := audit.Record(ctx, q, audit.Entry{
		Actor: &sc.actor.UserID, Action: action, Entity: "employee_request", EntityID: &r.ID,
		Before: map[string]any{"status": before.Status, "days": before.Days, "with_pay": before.WithPay},
		After: map[string]any{"number": r.Number, "employee": r.Employee.FullName, "status": r.Status, "days": r.Days,
			"with_pay": r.WithPay, "note": r.DecisionNote},
	}); err != nil {
		return EmployeeRequest{}, err
	}
	to := []uuid.UUID{r.Employee.UserID}
	if r.Peer != nil {
		to = append(to, r.Peer.UserID)
	}
	return r, s.publish(ctx, q, sc.actor, EventDecided, r, to)
}

// publish manda el evento a los destinatarios, sin repetir y sin quien actua.
// Request.Can se calculo para quien actua: los suscriptores lo ignoran.
func (s *Service) publish(ctx context.Context, q database.Querier, actor authz.Actor, typ string, r EmployeeRequest, to []uuid.UUID) error {
	out := make([]uuid.UUID, 0, len(to))
	for _, u := range to {
		if u != actor.UserID && !slices.Contains(out, u) {
			out = append(out, u)
		}
	}
	return s.bus.Publish(ctx, q, events.Event{
		Type: typ, TenantID: actor.TenantID, ActorID: &actor.UserID, Data: EmployeeRequestEvent{Request: r, RecipientUserIDs: out},
	})
}

// approvers son quienes pueden decidir: hr.requests.manage, y
// hr.requests.team de la misma area (o de administracion), menos el propio
// colaborador.
func approvers(ctx context.Context, q database.Querier, tenantID uuid.UUID, r EmployeeRequest) ([]uuid.UUID, error) {
	rows, err := q.Query(ctx, `
		SELECT DISTINCT m.user_id
		FROM shared.memberships m
		JOIN shared.users u ON u.id = m.user_id AND u.is_active
		WHERE m.tenant_id = $1 AND m.status = 'active' AND m.user_id <> $2
		  AND (EXISTS (SELECT 1 FROM shared.role_permissions rp WHERE rp.role_id = m.role_id AND rp.permission = $3)
		       OR (EXISTS (SELECT 1 FROM shared.role_permissions rp WHERE rp.role_id = m.role_id AND rp.permission = $4)
		           AND EXISTS (SELECT 1 FROM employees e WHERE e.user_id = m.user_id AND e.area IN ($5, 'admin'))))
		ORDER BY m.user_id`,
		tenantID, r.Employee.UserID, string(authz.HRRequestsManage), string(authz.HRRequestsTeam), r.Employee.Area)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []uuid.UUID{}
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
