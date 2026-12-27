package auth

import (
	"context"

	"github.com/google/uuid"

	"github.com/smorareqs/argos-service/internal/core/database"
	"github.com/smorareqs/argos-service/internal/core/security"
)

// NewAccount son los datos de quien se registra por su cuenta (package
// signups). Su correo ya se comprobo con un codigo.
type NewAccount struct {
	Email        string
	FullName     string
	PasswordHash string
	Language     string
}

// HashNewPassword valida y cifra una contrasena nueva.
func HashNewPassword(password string) (string, error) {
	if err := validatePassword(password); err != nil {
		return "", ErrInvalidPassword.WithField("body.password")
	}
	return security.HashPassword(password)
}

// RegisterTx crea la cuenta dentro de la transaccion q. Un usuario sin
// contrasena (invitado que nunca entro) queda con la que acaba de elegir.
func (s *Service) RegisterTx(ctx context.Context, q database.Querier, in NewAccount) (User, error) {
	repo := NewRepository(q)
	user, err := repo.GetByEmail(ctx, in.Email)
	if err != nil {
		return User{}, err
	}
	switch {
	case user == nil:
		created, err := repo.Add(ctx, User{
			Email: in.Email, HashedPassword: &in.PasswordHash, FullName: in.FullName, IsActive: true,
		})
		if err != nil {
			return User{}, err
		}
		user = &created
	case user.HashedPassword != nil || !user.IsActive:
		return User{}, ErrEmailAlreadyExists
	default:
		if err := repo.SetPassword(ctx, user.ID, in.PasswordHash); err != nil {
			return User{}, err
		}
	}
	if err := repo.UpdateProfile(ctx, user.ID, in.FullName, user.Phone, &in.Language); err != nil {
		return User{}, err
	}
	user.FullName, user.HashedPassword, user.Language = in.FullName, &in.PasswordHash, &in.Language
	return *user, nil
}

// EnterTx abre la sesion de user en la empresa dentro de la transaccion q.
func (s *Service) EnterTx(ctx context.Context, q database.Querier, user User, tenantID uuid.UUID, device Device, ip string) (SessionResponse, error) {
	device, err := device.normalized()
	if err != nil {
		return SessionResponse{}, err
	}
	if err := NewRepository(q).TouchLogin(ctx, user.ID); err != nil {
		return SessionResponse{}, err
	}
	usable, err := usableMemberships(ctx, q, user.ID)
	if err != nil {
		return SessionResponse{}, err
	}
	chosen := findMembership(usable, tenantID)
	if chosen == nil {
		return SessionResponse{}, ErrNoMembership
	}
	return s.openSession(ctx, q, user, chosen, device, ip, usable)
}
