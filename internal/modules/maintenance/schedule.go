package maintenance

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/smorareqs/argos-service/internal/core/apperr"
	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/core/events"
	"github.com/smorareqs/argos-service/internal/modules/authz"
)

// Cronograma del jefe de mantenimiento (fase07.md §4.2): los preventivos
// proyectados con su frecuencia y las ordenes programadas para un dia, mas la
// bandeja de incidencias abiertas que aun no tienen dia.

// ScheduleRef es una persona o un proveedor del cronograma.
type ScheduleRef struct {
	ID   uuid.UUID `json:"id" format:"uuid"`
	Name string    `json:"name"`
}

// ScheduleAsset es el activo de un elemento del cronograma.
type ScheduleAsset struct {
	ID       uuid.UUID `json:"id" format:"uuid"`
	Name     string    `json:"name"`
	Category string    `json:"category"`
}

// ScheduleItem es un preventivo o una orden en un dia.
type ScheduleItem struct {
	Kind         string         `json:"kind" enum:"plan,ticket"`
	ID           uuid.UUID      `json:"id" format:"uuid" doc:"Id del plan o del ticket."`
	Date         string         `json:"date" format:"date"`
	Title        string         `json:"title" i18n:"auto"`
	Status       string         `json:"status" doc:"Plan: ok, upcoming, overdue. Ticket: su estado."`
	Overdue      bool           `json:"overdue" doc:"La fecha ya paso y sigue pendiente."`
	Urgency      *string        `json:"urgency" nullable:"true" enum:"low,medium,high,critical"`
	Asset        *ScheduleAsset `json:"asset" doc:"null si no es de un activo."`
	PropertyCode *string        `json:"property_code" nullable:"true"`
	BuildingName *string        `json:"building_name" nullable:"true"`
	Assignee     *ScheduleRef   `json:"assignee" doc:"null = sin asignar."`
	Vendor       *ScheduleRef   `json:"vendor" doc:"null = sin proveedor."`
	PlanID       *uuid.UUID     `json:"plan_id" format:"uuid" nullable:"true"`
	TicketNumber *int           `json:"ticket_number" nullable:"true"`
	FrequencyDay *int           `json:"frequency_days" nullable:"true" doc:"Solo en planes."`
}

// Schedule es la respuesta de GET /maintenance/schedule.
type Schedule struct {
	From        string         `json:"from" format:"date"`
	To          string         `json:"to" format:"date"`
	Today       string         `json:"today" format:"date"`
	Items       []ScheduleItem `json:"items" doc:"Por fecha; en el mismo dia, primero lo vencido y las ordenes."`
	Unscheduled []TicketRead   `json:"unscheduled" doc:"Incidencias abiertas o asignadas sin dia (las 100 mas urgentes)."`
}

// TicketSchedule es el cuerpo de POST /maintenance/tickets/{id}/schedule.
type TicketSchedule struct {
	_          struct{}   `additionalProperties:"true"`
	Date       *string    `json:"date" format:"date" nullable:"true" doc:"null lo saca del cronograma."`
	AssigneeID *uuid.UUID `json:"assignee_id,omitempty" format:"uuid" doc:"Si viene (o vendor_id), tambien asigna."`
	VendorID   *uuid.UUID `json:"vendor_id,omitempty" format:"uuid"`
	Note       string     `json:"note,omitempty" maxLength:"500"`
}

// Errores del cronograma.
var (
	ErrScheduleRange = apperr.New(apperr.KindValidation, "Elige un rango de hasta 62 días.")
	ErrScheduleDate  = apperr.New(apperr.KindValidation, "La fecha no es válida.")
)

const maxScheduleDays = 62

// Schedule arma el cronograma entre dos dias (inclusive) dentro del alcance.
func (s *Service) Schedule(ctx context.Context, actor authz.Actor, from, to string) (Schedule, error) {
	start, err1 := time.Parse(time.DateOnly, from)
	end, err2 := time.Parse(time.DateOnly, to)
	if err1 != nil || err2 != nil || end.Before(start) || end.Sub(start) > maxScheduleDays*24*time.Hour {
		return Schedule{}, ErrScheduleRange.WithField("query.to")
	}
	return database.InTxValue(ctx, s.db, func(q database.Querier) (Schedule, error) {
		scope, err := scopeOf(ctx, q, actor)
		if err != nil {
			return Schedule{}, err
		}
		today, err := s.today(ctx, q)
		if err != nil {
			return Schedule{}, err
		}
		all, ids := scope.SQLArgs()
		plans, err := listPlans(ctx, q, today, `mp.is_active AND a.is_active
			AND ($2::bool OR a.property_id = ANY($3::uuid[])
			  OR a.building_id IN (SELECT building_id FROM properties WHERE id = ANY($3::uuid[]) AND building_id IS NOT NULL))
			AND mp.next_due_at <= $4::date`, all, ids, to)
		if err != nil {
			return Schedule{}, err
		}
		out := Schedule{From: from, To: to, Today: today, Items: []ScheduleItem{}}
		for _, p := range plans {
			out.Items = append(out.Items, projectPlan(p, start, end, today)...)
		}

		rows, err := q.Query(ctx, selectTicket+`
			WHERE `+ticketScope+` AND t.scheduled_for BETWEEN $4::date AND $5::date AND t.status <> 'rejected'
			ORDER BY t.scheduled_for, t.created_at`, all, ids, actor.UserID, from, to)
		if err != nil {
			return Schedule{}, err
		}
		tickets, err := pgx.CollectRows(rows, pgx.RowToStructByName[TicketRead])
		if err != nil {
			return Schedule{}, err
		}
		for _, t := range tickets {
			out.Items = append(out.Items, ticketItem(t, today))
		}
		slices.SortStableFunc(out.Items, func(a, b ScheduleItem) int {
			if a.Date != b.Date {
				return compare(a.Date, b.Date)
			}
			return rank(a) - rank(b)
		})

		rows, err = q.Query(ctx, selectTicket+`
			WHERE `+ticketScope+` AND t.scheduled_for IS NULL AND t.status = ANY($4::text[])
			ORDER BY CASE t.urgency WHEN 'critical' THEN 0 WHEN 'high' THEN 1 WHEN 'medium' THEN 2 ELSE 3 END, t.created_at
			LIMIT 100`, all, ids, actor.UserID, activeStatuses)
		if err != nil {
			return Schedule{}, err
		}
		if out.Unscheduled, err = pgx.CollectRows(rows, pgx.RowToStructByName[TicketRead]); err != nil {
			return Schedule{}, err
		}
		return out, nil
	})
}

// projectPlan repite el plan cada frequency_days desde next_due_at dentro del
// rango. Si el plan ya genero su ticket, la fecha que cubre ese ticket no se
// repite (el ticket aparece por su cuenta si tiene dia).
func projectPlan(p PlanRead, start, end time.Time, today string) []ScheduleItem {
	due, err := time.Parse(time.DateOnly, p.NextDueAt)
	if err != nil || p.FrequencyDays <= 0 {
		return nil
	}
	var out []ScheduleItem
	for k := 0; !due.After(end); k++ {
		if !due.Before(start) && (k > 0 || p.OpenTicketID == nil) {
			date := due.Format(time.DateOnly)
			status := "ok"
			if k == 0 {
				status = p.DueState
			}
			freq := p.FrequencyDays
			item := ScheduleItem{
				Kind: "plan", ID: p.ID, Date: date, Title: p.Name, Status: status, Overdue: k == 0 && date < today,
				Asset: &ScheduleAsset{ID: p.AssetID, Name: p.AssetName, Category: p.AssetCategory}, PropertyCode: p.PropertyCode,
				BuildingName: p.BuildingName, PlanID: &p.ID, FrequencyDay: &freq,
			}
			if p.ResponsibleID != nil && p.ResponsibleName != nil {
				item.Assignee = &ScheduleRef{ID: *p.ResponsibleID, Name: *p.ResponsibleName}
			}
			if p.VendorID != nil && p.VendorName != nil {
				item.Vendor = &ScheduleRef{ID: *p.VendorID, Name: *p.VendorName}
			}
			out = append(out, item)
		}
		due = due.AddDate(0, 0, p.FrequencyDays)
	}
	return out
}

func ticketItem(t TicketRead, today string) ScheduleItem {
	urgency := t.Urgency
	number := t.Number
	item := ScheduleItem{
		Kind: "ticket", ID: t.ID, Date: *t.ScheduledFor, Title: t.Title, Status: t.Status,
		Overdue: *t.ScheduledFor < today && slices.Contains(activeStatuses, t.Status), Urgency: &urgency,
		PropertyCode: t.PropertyCode, BuildingName: t.BuildingName, PlanID: t.PlanID, TicketNumber: &number,
	}
	if t.AssetID != nil && t.AssetName != nil {
		item.Asset = &ScheduleAsset{ID: *t.AssetID, Name: *t.AssetName, Category: deref(t.AssetCategory)}
	}
	if t.AssigneeID != nil && t.AssigneeName != nil {
		item.Assignee = &ScheduleRef{ID: *t.AssigneeID, Name: *t.AssigneeName}
	}
	if t.VendorID != nil && t.VendorName != nil {
		item.Vendor = &ScheduleRef{ID: *t.VendorID, Name: *t.VendorName}
	}
	return item
}

// rank ordena un mismo dia: lo vencido, luego ordenes, luego preventivos.
func rank(i ScheduleItem) int {
	r := 2
	if i.Kind == "ticket" {
		r = 1
	}
	if i.Overdue {
		r = 0
	}
	return r
}

func compare(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// ScheduleTicket pone (o quita) el dia de una incidencia abierta y, si vienen,
// tambien asigna colaborador o proveedor.
func (s *Service) ScheduleTicket(ctx context.Context, actor authz.Actor, id uuid.UUID, in TicketSchedule) (TicketDetail, error) {
	if in.Date != nil {
		if _, err := time.Parse(time.DateOnly, *in.Date); err != nil {
			return TicketDetail{}, ErrScheduleDate.WithField("body.date")
		}
	}
	return database.InTxValue(ctx, s.db, func(q database.Querier) (TicketDetail, error) {
		cur, err := s.visibleTicket(ctx, q, actor, id)
		if err != nil {
			return TicketDetail{}, err
		}
		if !slices.Contains(activeStatuses, cur.Status) {
			return TicketDetail{}, ErrTicketTransition
		}
		t := cur
		if in.AssigneeID != nil || in.VendorID != nil {
			assign := TicketAssign{AssigneeID: in.AssigneeID, VendorID: in.VendorID, Note: in.Note}
			if err := checkAssignment(ctx, q, actor, cur, assign); err != nil {
				return TicketDetail{}, err
			}
			if !sameID(cur.AssigneeID, in.AssigneeID) || !sameID(cur.VendorID, in.VendorID) {
				if t, err = s.applyAssignment(ctx, q, actor, cur, assign); err != nil {
					return TicketDetail{}, err
				}
				data := map[string]any{"assignee_name": t.AssigneeName, "vendor_name": t.VendorName}
				if err := s.step(ctx, q, actor, t, "assigned", "ticket.assigned", data); err != nil {
					return TicketDetail{}, err
				}
				if err := s.bus.Publish(ctx, q, events.Event{
					Type: EventTicketAssigned, TenantID: actor.TenantID, ActorID: &actor.UserID,
					Data: TicketEvent{Ticket: t, PreviousAssignee: cur.AssigneeID},
				}); err != nil {
					return TicketDetail{}, err
				}
			}
		}
		if _, err := q.Exec(ctx, `UPDATE maintenance_tickets SET scheduled_for = $2::date, updated_at = now() WHERE id = $1`,
			id, in.Date); err != nil {
			return TicketDetail{}, err
		}
		if t, err = ticketByID(ctx, q, id); err != nil {
			return TicketDetail{}, err
		}
		data := map[string]any{"scheduled_for": in.Date}
		if n := trim(in.Note); n != "" {
			data["note"] = n
		}
		if err := s.step(ctx, q, actor, t, "scheduled", "ticket.scheduled", data); err != nil {
			return TicketDetail{}, err
		}
		if err := s.bus.Publish(ctx, q, events.Event{
			Type: EventTicketScheduled, TenantID: actor.TenantID, ActorID: &actor.UserID, Data: TicketEvent{Ticket: t},
		}); err != nil {
			return TicketDetail{}, err
		}
		return s.detail(ctx, q, actor.TenantID, t)
	})
}
