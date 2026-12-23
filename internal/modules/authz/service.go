package authz

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/smorareqs/argos-service/internal/core/database"
)

// Service contiene los casos de uso de autorizacion.
type Service struct {
	db  *database.DB
	log *slog.Logger
	// onChange avisa a esas personas que su sesion cambio (permisos).
	onChange SessionNotifier
}

// SessionNotifier avisa a usuarios de una empresa, con la transaccion del
// cambio, que vuelvan a leer su sesion (GET /auth/me).
type SessionNotifier func(ctx context.Context, q database.Querier, tenantID uuid.UUID, users []uuid.UUID) error

// OnSessionChange engancha el aviso (lo implementa realtime; authz no lo
// importa para no crear un ciclo).
func (s *Service) OnSessionChange(n SessionNotifier) { s.onChange = n }

// NewService crea el servicio.
func NewService(db *database.DB, log *slog.Logger) *Service {
	return &Service{db: db, log: log}
}

// SeedSystemRoles deja los roles de sistema del tenant con los permisos
// de SystemRoles. Opera sobre la transaccion del llamador (el alta de tenant la
// incluye en su transaccion atomica) y es idempotente: solo reescribe, y sube
// la version de permisos, de los roles cuyos permisos cambiaron. En los roles
// que la empresa ajusto solo entra lo que cambio en la matriz desde entonces.
func SeedSystemRoles(ctx context.Context, q database.Querier, tenantID uuid.UUID) (changed int, err error) {
	repo := NewRepository(q)
	for _, def := range SystemRoles {
		role, err := repo.UpsertSystemRole(ctx, tenantID, def)
		if err != nil {
			return changed, err
		}
		current, err := repo.Permissions(ctx, role.ID)
		if err != nil {
			return changed, err
		}
		next := def.Permissions
		if role.BasePermissions != nil {
			next = mergePermissions(current, role.BasePermissions, def.Permissions)
			if err := repo.SetBasePermissions(ctx, role.ID, def.Permissions); err != nil {
				return changed, err
			}
		}
		if samePermissions(current, next) {
			continue
		}
		if err := repo.ReplacePermissions(ctx, role.ID, next); err != nil {
			return changed, err
		}
		changed++
	}
	return changed, nil
}

// SyncAllTenants aplica SeedSystemRoles a todos los tenants (cada uno en su
// transaccion). Lo ejecuta `argos migrate up` despues de las migraciones: asi
// un cambio en la matriz llega a todos los tenants existentes.
func (s *Service) SyncAllTenants(ctx context.Context) error {
	ids, err := database.InTxValue(ctx, s.db, func(q database.Querier) ([]uuid.UUID, error) {
		return NewRepository(q).TenantIDs(ctx)
	})
	if err != nil {
		return err
	}
	for _, id := range ids {
		changed, err := database.InTxValue(ctx, s.db, func(q database.Querier) (int, error) {
			return SeedSystemRoles(ctx, q, id)
		})
		if err != nil {
			return err
		}
		if changed > 0 {
			s.log.InfoContext(ctx, "Roles de sistema actualizados", "tenant_id", id, "roles", changed)
		}
	}
	return nil
}

// AddMember crea (o actualiza) la membresia activa del usuario en el tenant con
// el rol de esa clave.
func AddMember(ctx context.Context, q database.Querier, userID, tenantID uuid.UUID, key RoleKey) error {
	repo := NewRepository(q)
	role, err := repo.RoleByKey(ctx, tenantID, key)
	if err != nil {
		return err
	}
	if role == nil {
		return ErrRoleNotFound
	}
	now := time.Now()
	_, err = repo.UpsertMembership(ctx, Membership{
		UserID: userID, TenantID: tenantID, RoleID: role.ID, Status: MembershipActive, JoinedAt: &now,
	})
	return err
}

// mergePermissions aplica a un rol ajustado por la empresa lo que ARGOS agrego
// o quito de su matriz (de base a def), sin tocar lo que la empresa eligio.
func mergePermissions(current []Permission, base []string, def []Permission) []Permission {
	inBase := func(p Permission) bool { return slices.Contains(base, string(p)) }
	out := make([]Permission, 0, len(current))
	for _, p := range current {
		if p.Valid() && (!inBase(p) || slices.Contains(def, p)) {
			out = append(out, p)
		}
	}
	for _, p := range def {
		if !inBase(p) && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

func samePermissions(a, b []Permission) bool {
	if len(a) != len(b) {
		return false
	}
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}
