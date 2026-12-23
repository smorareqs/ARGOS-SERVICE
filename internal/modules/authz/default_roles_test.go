package authz

import (
	"slices"
	"testing"
)

func TestCatalogHasNoDuplicates(t *testing.T) {
	seen := map[Permission]bool{}
	for _, p := range All {
		if seen[p] {
			t.Errorf("permiso duplicado: %s", p)
		}
		seen[p] = true
	}
}

func TestSystemRolesUseCatalogPermissions(t *testing.T) {
	if len(SystemRoles) != 9 {
		t.Fatalf("se esperaban 9 roles de sistema, hay %d", len(SystemRoles))
	}
	for _, r := range SystemRoles {
		if len(r.Permissions) == 0 {
			t.Errorf("%s no tiene permisos", r.Key)
		}
		for _, p := range r.Permissions {
			if !p.Valid() {
				t.Errorf("%s usa un permiso fuera del catalogo: %s", r.Key, p)
			}
		}
	}
}

// Casos puntuales de la matriz del PRD 3.4.
func TestMatrixSpotChecks(t *testing.T) {
	has := func(key RoleKey, p Permission) bool {
		r, ok := SystemRoleByKey(key)
		if !ok {
			t.Fatalf("no existe el rol %s", key)
		}
		return slices.Contains(r.Permissions, p)
	}
	cases := []struct {
		role RoleKey
		perm Permission
		want bool
	}{
		{RoleAdmin, TenantBilling, true},
		{RoleAdmin, HRDisciplinaryOwn, false},
		{RoleSupervisor, UsersRead, true},
		{RoleSupervisor, UsersManage, false},
		{RoleSupervisor, MetricsAll, false},
		{RoleSupervisor, HRDisciplinaryOwn, true},
		{RoleCleaner, TasksExecute, true},
		{RoleCleaner, TasksValidate, false},
		{RoleMaintenance, MaintenanceExecute, true},
		{RoleSecurity, SecurityDashboard, true},
		{RoleOwner, MetricsAll, true},
		{RoleOwner, HRAttendanceOwn, false},
		{RoleGuest, ChatGuest, true},
		// Fase 7: cada jefe de area solo dirige lo suyo.
		{RoleHousekeeper, TasksHousekeeping, true},
		{RoleHousekeeper, TasksMaintenance, false},
		{RoleHousekeeper, TasksAssign, true},
		{RoleHousekeeper, MaintenanceManage, false},
		{RoleHousekeeper, MaintenanceReport, true},
		{RoleHousekeeper, ReservationsDeparture, true},
		{RoleHousekeeper, HRRequestsTeam, true},
		{RoleHousekeeper, HRRequestsManage, false},
		{RoleMaintenanceLead, TasksMaintenance, true},
		{RoleMaintenanceLead, TasksHousekeeping, false},
		{RoleMaintenanceLead, MaintenanceAssign, true},
		{RoleMaintenanceLead, InventoryManage, false},
		{RoleCleaner, TasksHousekeeping, true},
		{RoleCleaner, TasksMaintenance, false},
		{RoleMaintenance, TasksMaintenance, true},
		{RoleCleaner, HRRequestsOwn, true},
		{RoleSupervisor, HRRequestsTeam, true},
		{RoleSupervisor, HRSchedulesManage, false},
		{RoleAdmin, HRRequestsManage, true},
		{RoleSecurity, ReservationsDeparture, true},
		{RoleHousekeeper, HREvaluationsTeam, true},
		{RoleHousekeeper, HREvaluationsManage, false},
		{RoleMaintenanceLead, HREvaluationsTeam, true},
		{RoleSupervisor, HREvaluationsTeam, true},
		{RoleSupervisor, HREvaluationsManage, false},
		{RoleAdmin, HREvaluationsManage, true},
		{RoleCleaner, HREvaluationsOwn, true},
		{RoleCleaner, HREvaluationsTeam, false},
		{RoleSecurity, HREvaluationsOwn, true},
		{RoleOwner, HREvaluationsOwn, false},
		{RoleGuest, HRRequestsOwn, false},
		{RoleGuest, ChatInternal, false},
	}
	for _, c := range cases {
		if got := has(c.role, c.perm); got != c.want {
			t.Errorf("%s/%s = %v, se esperaba %v", c.role, c.perm, got, c.want)
		}
	}
}

func TestSamePermissionsIgnoresOrder(t *testing.T) {
	if !samePermissions([]Permission{UsersRead, TasksRead}, []Permission{TasksRead, UsersRead}) {
		t.Error("el orden no deberia importar")
	}
	if samePermissions([]Permission{UsersRead}, []Permission{UsersRead, TasksRead}) {
		t.Error("listas distintas no deberian ser iguales")
	}
}
