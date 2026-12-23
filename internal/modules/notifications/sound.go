package notifications

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/smorareqs/argos-service/internal/core/apperr"
	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/core/sound"
	"github.com/smorareqs/argos-service/internal/modules/authz"
)

// ErrPersonalSoundOff: la empresa no deja que cada quien elija su sonido.
var ErrPersonalSoundOff = apperr.New(apperr.KindPermissionDenied, "En tu empresa el sonido lo elige el administrador.")

// SoundRead es el sonido de los avisos de la persona (fase08.md §3).
type SoundRead struct {
	Sound           string  `json:"sound" doc:"El que suena: el propio si se permite; si no, el de la empresa."`
	CompanySound    string  `json:"company_sound"`
	PersonalSound   *string `json:"personal_sound" nullable:"true" doc:"El que eligio la persona; null = el de la empresa."`
	PersonalAllowed bool    `json:"personal_allowed"`
}

// SoundUpdate es el cuerpo de PUT /notifications/sound.
type SoundUpdate struct {
	Sound *string `json:"sound" maxLength:"32" nullable:"true" doc:"null = volver al de la empresa."`
}

func readSound(ctx context.Context, q database.Querier, tenantID, userID uuid.UUID) (SoundRead, error) {
	var out SoundRead
	err := q.QueryRow(ctx, `
		SELECT coalesce(t.settings->>'notification_sound', $3),
		       coalesce(t.settings->>'notification_sound_personal', '') = 'true', m.notification_sound
		FROM shared.tenants t
		LEFT JOIN shared.memberships m ON m.tenant_id = t.id AND m.user_id = $2
		WHERE t.id = $1`, tenantID, userID, sound.Default).
		Scan(&out.CompanySound, &out.PersonalAllowed, &out.PersonalSound)
	if err != nil {
		return SoundRead{}, err
	}
	out.Sound = out.CompanySound
	if out.PersonalAllowed && out.PersonalSound != nil {
		out.Sound = *out.PersonalSound
	}
	return out, nil
}

// soundFor es el sonido del push de una persona; uuid.Nil (huesped) usa el de
// la empresa.
func soundFor(ctx context.Context, q database.Querier, tenantID *uuid.UUID, userID uuid.UUID) (string, error) {
	if tenantID == nil {
		return sound.Default, nil
	}
	s, err := readSound(ctx, q, *tenantID, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return sound.Default, nil
	}
	return s.Sound, err
}

// Sound devuelve el sonido de los avisos del usuario.
func (s *Service) Sound(ctx context.Context, actor authz.Actor) (SoundRead, error) {
	return database.InTxValue(ctx, s.db, func(q database.Querier) (SoundRead, error) {
		return readSound(ctx, q, actor.TenantID, actor.UserID)
	})
}

// SetSound guarda el sonido propio, si la empresa lo permite.
func (s *Service) SetSound(ctx context.Context, actor authz.Actor, in SoundUpdate) (SoundRead, error) {
	if in.Sound != nil && !sound.Valid(*in.Sound) {
		return SoundRead{}, sound.ErrInvalid.WithField("body.sound")
	}
	return database.InTxValue(ctx, s.db, func(q database.Querier) (SoundRead, error) {
		current, err := readSound(ctx, q, actor.TenantID, actor.UserID)
		if err != nil {
			return SoundRead{}, err
		}
		if !current.PersonalAllowed {
			return SoundRead{}, ErrPersonalSoundOff
		}
		if _, err := q.Exec(ctx, `
			UPDATE shared.memberships SET notification_sound = $3, updated_at = now()
			WHERE tenant_id = $1 AND user_id = $2`, actor.TenantID, actor.UserID, in.Sound); err != nil {
			return SoundRead{}, err
		}
		return readSound(ctx, q, actor.TenantID, actor.UserID)
	})
}
