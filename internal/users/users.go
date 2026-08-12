// Package users sirve el perfil del usuario autenticado y el perfil publico de
// otros usuarios.
package users

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/soundvibe/core/internal/db/sqlc"
	"github.com/soundvibe/core/internal/httpx"
	"github.com/soundvibe/core/internal/revocation"
)

// Valores admitidos por la columna users.share_default.
const (
	ShareAllFriends   = "all_friends"
	ShareNobody       = "nobody"
	ShareSelectedOnly = "selected_only"
)

type Service struct {
	q       *sqlc.Queries
	revoker revocation.Notifier
}

func NewService(q *sqlc.Queries, revoker revocation.Notifier) *Service {
	return &Service{q: q, revoker: revoker}
}

// Profile es el perfil completo, solo para el propio usuario: incluye email y
// share_default, que son datos privados.
type Profile struct {
	ID           uuid.UUID `json:"id"`
	Username     string    `json:"username"`
	Email        string    `json:"email"`
	DisplayName  *string   `json:"display_name"`
	AvatarURL    *string   `json:"avatar_url"`
	ShareDefault string    `json:"share_default"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// PublicProfile es lo que ve un tercero: nada de email ni de configuracion de
// privacidad.
type PublicProfile struct {
	ID          uuid.UUID `json:"id"`
	Username    string    `json:"username"`
	DisplayName *string   `json:"display_name"`
	AvatarURL   *string   `json:"avatar_url"`
	CreatedAt   time.Time `json:"created_at"`
}

func toProfile(u sqlc.User) Profile {
	return Profile{
		ID:           u.ID,
		Username:     u.Username,
		Email:        u.Email,
		DisplayName:  u.DisplayName,
		AvatarURL:    u.AvatarUrl,
		ShareDefault: u.ShareDefault,
		CreatedAt:    u.CreatedAt,
		UpdatedAt:    u.UpdatedAt,
	}
}

func toPublicProfile(u sqlc.User) PublicProfile {
	return PublicProfile{
		ID:          u.ID,
		Username:    u.Username,
		DisplayName: u.DisplayName,
		AvatarURL:   u.AvatarUrl,
		CreatedAt:   u.CreatedAt,
	}
}

// Me devuelve el perfil del usuario autenticado.
func (s *Service) Me(ctx context.Context, userID uuid.UUID) (Profile, error) {
	user, err := s.q.GetUserByID(ctx, userID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// El token es valido pero la cuenta ya no existe.
			return Profile{}, httpx.ErrUnauthorized
		}
		return Profile{}, httpx.ErrInternal.Wrap(err)
	}
	return toProfile(user), nil
}

// UpdateInput son los campos editables del perfil.
//
// Puntero nil = campo ausente = no tocar. Puntero a string vacio = borrar el
// campo. Por eso avatar_url no lleva la tag `url`: con un puntero no nil,
// omitempty no salta el string vacio y validaria "" como URL. La forma de la
// URL se comprueba en Update, solo cuando viene con contenido.
type UpdateInput struct {
	DisplayName  *string `json:"display_name" validate:"omitempty,max=100"`
	AvatarURL    *string `json:"avatar_url" validate:"omitempty,max=2048"`
	ShareDefault *string `json:"share_default" validate:"omitempty,oneof=all_friends nobody selected_only"`
}

// Update aplica un PATCH parcial sobre el perfil propio.
func (s *Service) Update(ctx context.Context, userID uuid.UUID, in UpdateInput) (Profile, error) {
	if in.DisplayName == nil && in.AvatarURL == nil && in.ShareDefault == nil {
		return Profile{}, httpx.BadRequest("no hay nada que actualizar")
	}

	// Campo ausente = no se toca. Campo presente con string vacio = se borra
	// (pasa a NULL). Los flags clear_* de la query existen justamente porque a
	// nivel SQL NULL ya esta ocupado por "no tocar".
	params := sqlc.UpdateUserParams{ID: userID}
	if in.DisplayName != nil {
		if trimmed := strings.TrimSpace(*in.DisplayName); trimmed != "" {
			params.DisplayName = &trimmed
		} else {
			params.ClearDisplayName = true
		}
	}
	if in.AvatarURL != nil {
		if trimmed := strings.TrimSpace(*in.AvatarURL); trimmed != "" {
			if err := validateAvatarURL(trimmed); err != nil {
				return Profile{}, err
			}
			params.AvatarUrl = &trimmed
		} else {
			params.ClearAvatarUrl = true
		}
	}
	params.ShareDefault = in.ShareDefault

	user, err := s.q.UpdateUser(ctx, params)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Profile{}, httpx.ErrUnauthorized
		}
		return Profile{}, httpx.ErrInternal.Wrap(err)
	}

	// Si el usuario restringio con quien comparte, hay que echar del room a los
	// oyentes que acaban de perder el permiso: entrar al room lo autoriza una
	// sola vez, al entrar.
	if in.ShareDefault != nil {
		s.revoker.HostPermissionsChanged(userID)
	}

	return toProfile(user), nil
}

// validateAvatarURL exige una URL absoluta http/https. Se rechaza cualquier
// otro esquema para que el avatar no pueda ser un javascript: o un file: que el
// cliente termine cargando.
func validateAvatarURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		return fieldError("avatar_url", "debe ser una URL valida").Wrap(err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fieldError("avatar_url", "debe ser una URL http o https")
	}
	if parsed.Host == "" {
		return fieldError("avatar_url", "debe ser una URL absoluta con host")
	}
	return nil
}

func fieldError(field, message string) *httpx.Error {
	err := httpx.NewError(http.StatusUnprocessableEntity, "validation_failed",
		"uno o mas campos son invalidos")
	err.Fields = map[string]string{field: message}
	return err
}

// ByUsername busca el perfil publico de un usuario por username.
func (s *Service) ByUsername(ctx context.Context, username string) (PublicProfile, error) {
	user, err := s.q.GetUserByUsername(ctx, strings.ToLower(strings.TrimSpace(username)))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return PublicProfile{}, httpx.ErrNotFound
		}
		return PublicProfile{}, httpx.ErrInternal.Wrap(err)
	}
	return toPublicProfile(user), nil
}
