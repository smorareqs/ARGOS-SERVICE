// Package tenants gestiona los clientes (tenants) y el aprovisionamiento de
// su schema dedicado (schema-per-tenant), su configuracion (W-O1) y la
// administracion de la plataforma (W-P1).
package tenants

import (
	"time"

	"github.com/google/uuid"

	"github.com/smorareqs/argos-service/internal/core/branding"
)

// Tenant es un cliente u organizacion (tabla shared.tenants). Cada tenant
// posee un schema dedicado donde residen sus datos.
//
// Vive siempre en el schema compartido: es el catalogo que permite resolver
// el schema de cada cliente.
type Tenant struct {
	ID         uuid.UUID `db:"id"`
	Slug       string    `db:"slug"` // unico; construye el nombre del schema
	Name       string    `db:"name"`
	SchemaName string    `db:"schema_name"` // schema real en PostgreSQL
	IsActive   bool      `db:"is_active"`
	Timezone   string    `db:"timezone"`
	Currency   string    `db:"currency"`
	LogoKey    *string   `db:"logo_key"` // clave S3 del logo
	// Features son las banderas de funcionalidad (authz.Features).
	Features map[string]bool `db:"features"`
	// Settings son el resto de ajustes (datos fiscales, horarios...).
	Settings  map[string]any `db:"settings"`
	CreatedAt time.Time      `db:"created_at"`
	UpdatedAt time.Time      `db:"updated_at"`
}

// Claves de Settings con la marca de la empresa. Tambien las lee
// authz.selectMembershipView para /auth/me.
const (
	settingBrand    = "brand"
	settingWordmark = "wordmark_key"
	// Sonido de los avisos: tambien lo lee notifications al mandar el push.
	settingSound         = "notification_sound"
	settingPersonalSound = "notification_sound_personal"
)

// wordmarkKey es la clave S3 del logo horizontal, o nil.
func (t Tenant) wordmarkKey() *string {
	if key, ok := t.Settings[settingWordmark].(string); ok && key != "" {
		return &key
	}
	return nil
}

// brand son los colores de la empresa, o nil si usa los de ARGOS.
func (t Tenant) brand() *branding.Palette {
	m, ok := t.Settings[settingBrand].(map[string]any)
	if !ok {
		return nil
	}
	color := func(name string) string { v, _ := m[name].(string); return v }
	return &branding.Palette{
		Primary: color("primary"), Accent: color("accent"), Action: color("action"), Background: color("background"),
	}
}

// TenantStats son los numeros de una empresa para la lista de plataforma.
type TenantStats struct {
	Tenant
	Members       int        `db:"members"`
	ActiveMembers int        `db:"active_members"`
	LastActivity  *time.Time `db:"last_activity"`
}
