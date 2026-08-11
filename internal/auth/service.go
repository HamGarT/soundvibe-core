package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/soundvibe/core/internal/db/sqlc"
	"github.com/soundvibe/core/internal/httpx"
)

// Service implementa registro, login, refresh y logout.
type Service struct {
	q      *sqlc.Queries
	tokens *TokenManager
}

func NewService(q *sqlc.Queries, tokens *TokenManager) *Service {
	return &Service{q: q, tokens: tokens}
}

// UserSummary es la vista minima del usuario que acompana a las respuestas de
// auth. El perfil completo lo sirve el paquete users; esta duplicacion chica
// evita un ciclo de imports entre auth y users.
type UserSummary struct {
	ID           uuid.UUID `json:"id"`
	Username     string    `json:"username"`
	Email        string    `json:"email"`
	DisplayName  *string   `json:"display_name"`
	ShareDefault string    `json:"share_default"`
}

func summarize(u sqlc.User) UserSummary {
	return UserSummary{
		ID:           u.ID,
		Username:     u.Username,
		Email:        u.Email,
		DisplayName:  u.DisplayName,
		ShareDefault: u.ShareDefault,
	}
}

// TokenPair es lo que se devuelve al autenticarse correctamente.
type TokenPair struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	TokenType    string    `json:"token_type"`
	ExpiresIn    int       `json:"expires_in"`
	ExpiresAt    time.Time `json:"expires_at"`
}

// Register crea el usuario y ya lo deja autenticado.
func (s *Service) Register(ctx context.Context, in RegisterInput) (UserSummary, TokenPair, error) {
	username := strings.ToLower(strings.TrimSpace(in.Username))
	email := strings.ToLower(strings.TrimSpace(in.Email))

	hash, err := HashPassword(in.Password)
	if err != nil {
		return UserSummary{}, TokenPair{}, httpx.ErrInternal.Wrap(err)
	}

	var displayName *string
	if in.DisplayName != nil {
		if trimmed := strings.TrimSpace(*in.DisplayName); trimmed != "" {
			displayName = &trimmed
		}
	}

	user, err := s.q.CreateUser(ctx, sqlc.CreateUserParams{
		Username:     username,
		Email:        email,
		PasswordHash: hash,
		DisplayName:  displayName,
	})
	if err != nil {
		switch {
		case isUniqueViolation(err, "users_username_key"):
			return UserSummary{}, TokenPair{}, httpx.Conflict("ese username ya esta tomado")
		case isUniqueViolation(err, "users_email_key"):
			return UserSummary{}, TokenPair{}, httpx.Conflict("ese email ya esta registrado")
		default:
			return UserSummary{}, TokenPair{}, httpx.ErrInternal.Wrap(err)
		}
	}

	pair, err := s.issueTokens(ctx, user)
	if err != nil {
		return UserSummary{}, TokenPair{}, err
	}
	return summarize(user), pair, nil
}

// Login valida credenciales y emite un par de tokens.
func (s *Service) Login(ctx context.Context, in LoginInput) (UserSummary, TokenPair, error) {
	user, err := s.q.GetUserByEmail(ctx, strings.ToLower(strings.TrimSpace(in.Email)))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// Se corre bcrypt igual sobre un hash señuelo para que el tiempo de
			// respuesta no delate si el email existe.
			decoyPasswordCheck(in.Password)
			return UserSummary{}, TokenPair{}, errInvalidCredentials
		}
		return UserSummary{}, TokenPair{}, httpx.ErrInternal.Wrap(err)
	}

	if !CheckPassword(user.PasswordHash, in.Password) {
		return UserSummary{}, TokenPair{}, errInvalidCredentials
	}

	pair, err := s.issueTokens(ctx, user)
	if err != nil {
		return UserSummary{}, TokenPair{}, err
	}
	return summarize(user), pair, nil
}

// Refresh rota el refresh token: revoca el presentado y emite uno nuevo junto
// con un access token fresco. Rotar en cada uso limita la ventana util de un
// refresh token filtrado.
func (s *Service) Refresh(ctx context.Context, in RefreshInput) (UserSummary, TokenPair, error) {
	stored, err := s.q.GetRefreshTokenByHash(ctx, s.tokens.HashRefreshToken(in.RefreshToken))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return UserSummary{}, TokenPair{}, errInvalidRefreshToken
		}
		return UserSummary{}, TokenPair{}, httpx.ErrInternal.Wrap(err)
	}

	if stored.Revoked || !stored.ExpiresAt.After(time.Now()) {
		return UserSummary{}, TokenPair{}, errInvalidRefreshToken
	}

	user, err := s.q.GetUserByID(ctx, stored.UserID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return UserSummary{}, TokenPair{}, errInvalidRefreshToken
		}
		return UserSummary{}, TokenPair{}, httpx.ErrInternal.Wrap(err)
	}

	if _, err := s.q.RevokeRefreshToken(ctx, stored.TokenHash); err != nil {
		return UserSummary{}, TokenPair{}, httpx.ErrInternal.Wrap(err)
	}

	pair, err := s.issueTokens(ctx, user)
	if err != nil {
		return UserSummary{}, TokenPair{}, err
	}
	return summarize(user), pair, nil
}

// Logout revoca el refresh token indicado. Si no se manda ninguno, revoca
// todas las sesiones del usuario (cerrar sesion en todos los dispositivos).
func (s *Service) Logout(ctx context.Context, userID uuid.UUID, in LogoutInput) error {
	if in.RefreshToken == "" {
		if _, err := s.q.RevokeAllUserRefreshTokens(ctx, userID); err != nil {
			return httpx.ErrInternal.Wrap(err)
		}
		return nil
	}

	stored, err := s.q.GetRefreshTokenByHash(ctx, s.tokens.HashRefreshToken(in.RefreshToken))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// Idempotente: un token que no existe ya cumple el objetivo del
			// logout, y responder distinto permitiria sondear tokens ajenos.
			return nil
		}
		return httpx.ErrInternal.Wrap(err)
	}
	if stored.UserID != userID {
		return httpx.ErrForbidden
	}
	if _, err := s.q.RevokeRefreshToken(ctx, stored.TokenHash); err != nil {
		return httpx.ErrInternal.Wrap(err)
	}
	return nil
}

// Identity es lo que ve otro servicio al introspeccionar un access token.
//
// Deliberadamente NO lleva email: el servicio de signaling solo necesita saber
// quien es el usuario para armar el token de LiveKit, y no hay razon para
// repartir datos personales entre servicios que no los usan.
type Identity struct {
	UserID       uuid.UUID `json:"user_id"`
	Username     string    `json:"username"`
	ShareDefault string    `json:"share_default"`
}

// Introspect valida un access token y devuelve de quien es.
//
// Existe para que soundvibe-media/signaling pueda autenticar usuarios sin tener
// JWT_ACCESS_SECRET: al ser HS256 (simetrico), compartir ese secreto le daria a
// signaling la capacidad de emitir tokens en nombre de cualquier usuario. Con
// este endpoint el secreto de firma vive en un solo servicio, a costa de un
// request HTTP por join.
func (s *Service) Introspect(ctx context.Context, in IntrospectInput) (Identity, error) {
	claims, err := s.tokens.ParseAccessToken(in.AccessToken)
	if err != nil {
		return Identity{}, errInvalidAccessToken.Wrap(err)
	}

	// ParseAccessToken ya valido que el subject sea un UUID.
	userID := uuid.MustParse(claims.Subject)

	// Se relee el usuario en vez de confiar solo en los claims: un token puede
	// seguir siendo criptograficamente valido despues de que la cuenta se borro,
	// o con un username que ya cambio.
	user, err := s.q.GetUserByID(ctx, userID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Identity{}, errInvalidAccessToken
		}
		return Identity{}, httpx.ErrInternal.Wrap(err)
	}

	return Identity{
		UserID:       user.ID,
		Username:     user.Username,
		ShareDefault: user.ShareDefault,
	}, nil
}

func (s *Service) issueTokens(ctx context.Context, user sqlc.User) (TokenPair, error) {
	access, accessExpires, err := s.tokens.NewAccessToken(user.ID, user.Username)
	if err != nil {
		return TokenPair{}, httpx.ErrInternal.Wrap(err)
	}

	refreshPlain, refreshHash, refreshExpires, err := s.tokens.NewRefreshToken()
	if err != nil {
		return TokenPair{}, httpx.ErrInternal.Wrap(err)
	}

	if _, err := s.q.CreateRefreshToken(ctx, sqlc.CreateRefreshTokenParams{
		UserID:    user.ID,
		TokenHash: refreshHash,
		ExpiresAt: refreshExpires,
	}); err != nil {
		return TokenPair{}, httpx.ErrInternal.Wrap(
			fmt.Errorf("no se pudo persistir el refresh token: %w", err))
	}

	return TokenPair{
		AccessToken:  access,
		RefreshToken: refreshPlain,
		TokenType:    "Bearer",
		ExpiresIn:    int(s.tokens.AccessTTL().Seconds()),
		ExpiresAt:    accessExpires,
	}, nil
}
