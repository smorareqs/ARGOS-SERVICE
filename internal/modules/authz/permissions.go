// Package authz gestiona la autorizacion: el catalogo fijo de permisos, los
// roles por tenant (con los de sistema sembrados desde la matriz del
// PRD) y las membresias usuario-tenant.
package authz

import "slices"

// Permission es un permiso del catalogo fijo (PRD seccion 3.3). Debe coincidir
// con WEB/src/app/core/auth/permissions.ts.
type Permission string

// Catalogo de permisos.
const (
	TenantSettings Permission = "tenant.settings"
	TenantBilling  Permission = "tenant.billing"
	// Configuracion de la app (fase08.md): por defecto solo Administrador, que
	// puede dar cada una a otros roles.
	SettingsAppearance    Permission = "settings.appearance"
	SettingsNotifications Permission = "settings.notifications"

	UsersRead   Permission = "users.read"
	UsersManage Permission = "users.manage"
	RolesManage Permission = "roles.manage"

	PropertiesRead       Permission = "properties.read"
	PropertiesManage     Permission = "properties.manage"
	PropertiesAccessInfo Permission = "properties.access_info"

	TasksRead     Permission = "tasks.read"
	TasksManage   Permission = "tasks.manage"
	TasksAssign   Permission = "tasks.assign"
	TasksExecute  Permission = "tasks.execute"
	TasksValidate Permission = "tasks.validate"
	// Areas de tarea (fase07.md §4.1): una tarea solo se ve o se gestiona con
	// el permiso de su area ademas del de la accion.
	TasksHousekeeping Permission = "tasks.housekeeping"
	TasksMaintenance  Permission = "tasks.maintenance"
	// Tipos de tarea, foto de antes y despues, y plantillas (fase08.md).
	TasksTemplates Permission = "tasks.templates"

	InventoryRead      Permission = "inventory.read"
	InventoryManage    Permission = "inventory.manage"
	InventoryCheckout  Permission = "inventory.checkout"
	InventoryReconcile Permission = "inventory.reconcile"
	// Precio, factura, fecha y lugar de compra (fase08.md).
	InventoryCosts Permission = "inventory.costs"

	MaintenanceRead    Permission = "maintenance.read"
	MaintenanceReport  Permission = "maintenance.report"
	MaintenanceManage  Permission = "maintenance.manage"
	MaintenanceAssign  Permission = "maintenance.assign"
	MaintenanceExecute Permission = "maintenance.execute"

	ReservationsRead    Permission = "reservations.read"
	ReservationsManage  Permission = "reservations.manage"
	ReservationsCheckin Permission = "reservations.checkin"
	// Marcar que el huesped ya salio (ama de llaves, seguridad; fase07.md §4.5).
	ReservationsDeparture Permission = "reservations.departure"

	GuestsRead      Permission = "guests.read"
	GuestsManage    Permission = "guests.manage"
	GuestsDocuments Permission = "guests.documents"

	DepositsRead   Permission = "deposits.read"
	DepositsManage Permission = "deposits.manage"

	ParkingRead   Permission = "parking.read"
	ParkingManage Permission = "parking.manage"

	SharedAreasManage Permission = "shared_areas.manage"
	SharedAreasBook   Permission = "shared_areas.book"
	SharedAreasRead   Permission = "shared_areas.read"

	SecurityDashboard Permission = "security.dashboard"

	HRAttendanceOwn    Permission = "hr.attendance.own"
	HRAttendanceManage Permission = "hr.attendance.manage"
	// Decidir si la justificacion de un marcaje tarde es valida (fase08.md).
	HRAttendanceReview   Permission = "hr.attendance.review"
	HRPayrollManage      Permission = "hr.payroll.manage"
	HRPayrollExport      Permission = "hr.payroll.export"
	HRDisciplinaryManage Permission = "hr.disciplinary.manage"
	HRDisciplinaryOwn    Permission = "hr.disciplinary.own"
	// Turnos, rotaciones y solicitudes (fase07.md §4.3 y §4.4).
	HRSchedulesManage Permission = "hr.schedules.manage"
	// HRSchedulesTeam arma el cuadro de turnos dia por dia de su area (la ama
	// de llaves y el jefe de mantenimiento; administracion, de todas).
	HRSchedulesTeam  Permission = "hr.schedules.team"
	HRRequestsOwn    Permission = "hr.requests.own"
	HRRequestsTeam   Permission = "hr.requests.team"
	HRRequestsManage Permission = "hr.requests.manage"
	// Evaluaciones del personal (fase07.md §4.8): ver y dar acuse de las
	// propias, evaluar a su area, o a todos y editar los formatos.
	HREvaluationsOwn    Permission = "hr.evaluations.own"
	HREvaluationsTeam   Permission = "hr.evaluations.team"
	HREvaluationsManage Permission = "hr.evaluations.manage"

	MetricsOwn    Permission = "metrics.own"
	MetricsTeam   Permission = "metrics.team"
	MetricsAll    Permission = "metrics.all"
	AlertsRead    Permission = "alerts.read"
	AlertsManage  Permission = "alerts.manage"
	ChatInternal  Permission = "chat.internal"
	ChatGuest     Permission = "chat.guest"
	AuditRead     Permission = "audit.read"
	ReportsExport Permission = "reports.export"
)

// All es el catalogo completo, en el orden del PRD.
var All = []Permission{
	TenantSettings, TenantBilling, SettingsAppearance, SettingsNotifications,
	UsersRead, UsersManage, RolesManage,
	PropertiesRead, PropertiesManage, PropertiesAccessInfo,
	TasksRead, TasksManage, TasksAssign, TasksExecute, TasksValidate,
	TasksHousekeeping, TasksMaintenance, TasksTemplates,
	InventoryRead, InventoryManage, InventoryCheckout, InventoryReconcile, InventoryCosts,
	MaintenanceRead, MaintenanceReport, MaintenanceManage, MaintenanceAssign, MaintenanceExecute,
	ReservationsRead, ReservationsManage, ReservationsCheckin, ReservationsDeparture,
	GuestsRead, GuestsManage, GuestsDocuments,
	DepositsRead, DepositsManage,
	ParkingRead, ParkingManage,
	SharedAreasManage, SharedAreasBook, SharedAreasRead,
	SecurityDashboard,
	HRAttendanceOwn, HRAttendanceManage, HRAttendanceReview, HRPayrollManage, HRPayrollExport,
	HRDisciplinaryManage, HRDisciplinaryOwn,
	HRSchedulesManage, HRSchedulesTeam, HRRequestsOwn, HRRequestsTeam, HRRequestsManage,
	HREvaluationsOwn, HREvaluationsTeam, HREvaluationsManage,
	MetricsOwn, MetricsTeam, MetricsAll,
	AlertsRead, AlertsManage,
	ChatInternal, ChatGuest,
	AuditRead, ReportsExport,
}

// Valid indica si p pertenece al catalogo.
func (p Permission) Valid() bool {
	return slices.Contains(All, p)
}

// Feature es una bandera de funcionalidad por tenant (PRD seccion 5.1).
type Feature string

// Banderas de funcionalidad.
const (
	FeatureReservations Feature = "reservations"
	FeatureParking      Feature = "parking"
	FeatureSharedAreas  Feature = "shared_areas"
	FeatureGuestChat    Feature = "guest_chat"
	FeaturePayroll      Feature = "payroll"
	FeatureSmartLocks   Feature = "smart_locks"
)

// Features es el catalogo de banderas, en el orden en que se publican.
var Features = []Feature{
	FeatureReservations, FeatureParking, FeatureSharedAreas,
	FeatureGuestChat, FeaturePayroll, FeatureSmartLocks,
}
