package hrrequests

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/modules/authz"
)

// Vacaciones (fase07.md §2): 15 dias habiles por cada año de servicio
// continuo (Codigo de Trabajo de Guatemala, art. 130), contados sobre los dias
// con turno. Se suman a lo sumo los ultimos 5 periodos, lo que la ley obliga a
// compensar si no se gozaron (art. 136).
const (
	VacationDaysPerYear = 15.0
	MaxVacationPeriods  = 5
)

// VacationBalance es el saldo de vacaciones de un colaborador.
type VacationBalance struct {
	EmployeeID uuid.UUID `json:"employee_id" format:"uuid"`
	HireDate   string    `json:"hire_date" format:"date"`
	Years      int       `json:"years" doc:"Años de servicio cumplidos."`
	PerYear    float64   `json:"per_year"`
	Earned     float64   `json:"earned" doc:"Dias ganados en los periodos que cuentan (hasta 5)."`
	Taken      float64   `json:"taken" doc:"Aprobados (ya gozados o por gozar)."`
	Pending    float64   `json:"pending" doc:"En solicitudes que esperan aprobacion."`
	Available  float64   `json:"available"`
	NextOn     string    `json:"next_on" format:"date" doc:"Cuando suma el siguiente periodo."`
}

// balance calcula el saldo; skip deja fuera una solicitud (la que se aprueba).
func balance(ctx context.Context, q database.Querier, who subject, today string, skip *uuid.UUID) (VacationBalance, error) {
	now, err := time.Parse(time.DateOnly, today)
	if err != nil {
		return VacationBalance{}, err
	}
	years := 0
	for !who.hireDate.AddDate(years+1, 0, 0).After(now) {
		years++
	}
	counted := min(years, MaxVacationPeriods)
	// Los dias gozados desde que se gano el primer periodo que cuenta.
	since := who.hireDate.AddDate(years-counted+1, 0, 0)
	b := VacationBalance{
		EmployeeID: who.id, HireDate: who.hireDate.Format(time.DateOnly), Years: years, PerYear: VacationDaysPerYear,
		Earned: float64(counted) * VacationDaysPerYear, NextOn: who.hireDate.AddDate(years+1, 0, 0).Format(time.DateOnly),
	}
	err = q.QueryRow(ctx, `
		SELECT coalesce(sum(days) FILTER (WHERE status = 'approved' AND starts_on >= $2), 0)::float8,
		       coalesce(sum(days) FILTER (WHERE status = 'pending'), 0)::float8
		FROM employee_requests WHERE employee_id = $1 AND type = 'vacation' AND ($3::uuid IS NULL OR id <> $3)`,
		who.id, since, skip).Scan(&b.Taken, &b.Pending)
	b.Available = b.Earned - b.Taken - b.Pending
	return b, err
}

// checkBalance: no se piden (ni aprueban) mas dias de los disponibles.
func (s *Service) checkBalance(ctx context.Context, q database.Querier, who subject, n float64, skip *uuid.UUID, today string, own bool) error {
	b, err := balance(ctx, q, who, today, skip)
	if err != nil {
		return err
	}
	if n > b.Available {
		return balanceError(b.Available, own)
	}
	return nil
}

// VacationBalance devuelve el saldo del colaborador (por defecto, el propio).
// Lo ven el colaborador y quien aprueba sus solicitudes; a los demas, 404.
func (s *Service) VacationBalance(ctx context.Context, actor authz.Actor, employeeID *uuid.UUID) (VacationBalance, error) {
	return database.InTxValue(ctx, s.db, func(q database.Querier) (VacationBalance, error) {
		sc, err := s.scopeOf(ctx, q, actor)
		if err != nil {
			return VacationBalance{}, err
		}
		id := sc.employee
		if employeeID != nil {
			id = employeeID
		}
		if id == nil {
			return VacationBalance{}, ErrNotEmployee
		}
		who, err := loadSubject(ctx, q, *id)
		if errors.Is(err, ErrEmployee) {
			return VacationBalance{}, ErrPersonNotFound
		}
		if err != nil {
			return VacationBalance{}, err
		}
		if who.userID != actor.UserID && !sc.all && !slices.Contains(sc.areas, who.area) {
			return VacationBalance{}, ErrPersonNotFound
		}
		return balance(ctx, q, who, sc.today, nil)
	})
}
