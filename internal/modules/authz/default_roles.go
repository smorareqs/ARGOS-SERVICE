package authz

import "slices"

// RoleKey identifica un rol dentro de un tenant. Los de sistema tienen clave
// fija; los personalizados usan la que defina el tenant.
type RoleKey string

// Roles de sistema (PRD seccion 3.2).
const (
	RoleAdmin      RoleKey = "admin"
	RoleSupervisor RoleKey = "supervisor"
	// Ama de llaves y Jefe de mantenimiento (fase07.md §4.1): cada uno dirige
	// su area por separado.
	RoleHousekeeper     RoleKey = "housekeeper"
	RoleMaintenanceLead RoleKey = "maintenance_lead"
	RoleCleaner         RoleKey = "cleaner"
	RoleMaintenance     RoleKey = "maintenance"
	RoleSecurity        RoleKey = "security"
	RoleOwner           RoleKey = "owner"
	RoleGuest           RoleKey = "guest"
)

// SystemRole es un rol sembrado en cada tenant.
type SystemRole struct {
	Key         RoleKey
	Name        string
	Permissions []Permission
	// Scoped: solo ve sus propiedades asignadas o propias (ScopeResolver).
	Scoped bool
}

// SystemRoles es la matriz de roles por defecto del PRD seccion 3.4, unica
// fuente de verdad: la migracion 0002 solo inserta clave y nombre, y
// SyncSystemRoles escribe estos permisos.
//
// Los alcances ("asignadas", "propias", "hoy"...) no son permisos distintos:
// los roles con Scoped solo ven sus propiedades (PropertyScope, scope.go).
var SystemRoles = []SystemRole{
	{Key: RoleAdmin, Name: "Administrador", Permissions: without(All, HRDisciplinaryOwn)},
	{Key: RoleSupervisor, Name: "Supervisor", Permissions: without(All,
		TenantSettings, TenantBilling,
		UsersManage, RolesManage,
		PropertiesManage,
		GuestsManage, GuestsDocuments,
		DepositsManage,
		SharedAreasManage,
		HRAttendanceManage, HRPayrollManage, HRPayrollExport, HRDisciplinaryManage,
		HRSchedulesManage, HRRequestsManage, HREvaluationsManage,
		MetricsAll,
	)},
	{Key: RoleHousekeeper, Name: "Ama de llaves", Permissions: []Permission{
		PropertiesRead, PropertiesAccessInfo,
		UsersRead,
		TasksRead, TasksManage, TasksAssign, TasksExecute, TasksValidate, TasksHousekeeping,
		InventoryRead, InventoryManage, InventoryCheckout, InventoryReconcile,
		MaintenanceRead, MaintenanceReport,
		ReservationsRead, ReservationsDeparture,
		HRAttendanceOwn, HRDisciplinaryOwn, HRRequestsOwn, HRRequestsTeam, HRSchedulesTeam,
		HREvaluationsOwn, HREvaluationsTeam,
		MetricsOwn, MetricsTeam,
		AlertsRead,
		ChatInternal,
	}},
	{Key: RoleMaintenanceLead, Name: "Jefe de mantenimiento", Permissions: []Permission{
		PropertiesRead, PropertiesAccessInfo,
		UsersRead,
		TasksRead, TasksManage, TasksAssign, TasksExecute, TasksValidate, TasksMaintenance,
		InventoryRead, InventoryCheckout,
		MaintenanceRead, MaintenanceReport, MaintenanceManage, MaintenanceAssign, MaintenanceExecute,
		ReservationsRead,
		HRAttendanceOwn, HRDisciplinaryOwn, HRRequestsOwn, HRRequestsTeam, HRSchedulesTeam,
		HREvaluationsOwn, HREvaluationsTeam,
		MetricsOwn, MetricsTeam,
		AlertsRead, AlertsManage,
		ChatInternal,
	}},
	{Key: RoleCleaner, Name: "Colaborador de limpieza", Scoped: true, Permissions: []Permission{
		PropertiesRead, PropertiesAccessInfo,
		TasksRead, TasksExecute, TasksHousekeeping,
		InventoryRead, InventoryCheckout,
		MaintenanceRead, MaintenanceReport,
		HRAttendanceOwn, HRDisciplinaryOwn, HRRequestsOwn, HREvaluationsOwn,
		MetricsOwn,
		ChatInternal,
	}},
	{Key: RoleMaintenance, Name: "Mantenimiento", Scoped: true, Permissions: []Permission{
		PropertiesRead, PropertiesAccessInfo,
		TasksRead, TasksExecute, TasksMaintenance,
		InventoryRead, InventoryCheckout,
		MaintenanceRead, MaintenanceReport, MaintenanceExecute,
		HRAttendanceOwn, HRDisciplinaryOwn, HRRequestsOwn, HREvaluationsOwn,
		MetricsOwn,
		AlertsRead,
		ChatInternal,
	}},
	{Key: RoleSecurity, Name: "Seguridad", Permissions: []Permission{
		PropertiesRead, PropertiesAccessInfo,
		MaintenanceReport,
		ReservationsRead, ReservationsDeparture,
		GuestsRead,
		ParkingRead,
		SharedAreasRead,
		SecurityDashboard,
		HRAttendanceOwn, HRDisciplinaryOwn, HRRequestsOwn, HREvaluationsOwn,
		MetricsOwn,
		AlertsRead,
		ChatInternal,
	}},
	{Key: RoleOwner, Name: "Propietario", Scoped: true, Permissions: []Permission{
		PropertiesRead,
		TasksRead, TasksHousekeeping, TasksMaintenance,
		MaintenanceRead, MaintenanceReport,
		ReservationsRead,
		DepositsRead,
		MetricsAll,
		ReportsExport,
	}},
	{Key: RoleGuest, Name: "Huésped", Scoped: true, Permissions: []Permission{
		PropertiesRead,
		MaintenanceReport,
		ReservationsRead,
		ParkingRead,
		SharedAreasRead, SharedAreasBook,
		ChatGuest,
	}},
}

// matches indica si el rol guardado esta igual a como lo trae ARGOS.
func (d SystemRole) matches(r RoleSummary) bool {
	return r.Name == d.Name && r.Description == nil && r.Scoped == d.Scoped && samePermissions(r.Permissions, d.Permissions)
}

// SystemRoleByKey devuelve el rol de sistema con esa clave.
func SystemRoleByKey(key RoleKey) (SystemRole, bool) {
	i := slices.IndexFunc(SystemRoles, func(r SystemRole) bool { return r.Key == key })
	if i < 0 {
		return SystemRole{}, false
	}
	return SystemRoles[i], true
}

func without(all []Permission, excluded ...Permission) []Permission {
	out := make([]Permission, 0, len(all))
	for _, p := range all {
		if !slices.Contains(excluded, p) {
			out = append(out, p)
		}
	}
	return out
}
