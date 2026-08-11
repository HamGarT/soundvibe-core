package auth

import (
	"context"
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/soundvibe/core/internal/httpx"
)

type contextKey struct{ name string }

var (
	userIDKey   = contextKey{"user_id"}
	usernameKey = contextKey{"username"}
)

// Middleware exige un access token valido en el header Authorization y deja el
// id del usuario en el contexto del request.
func (t *TokenManager) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, ok := bearerToken(r)
		if !ok {
			httpx.Fail(w, r, httpx.ErrUnauthorized)
			return
		}

		claims, err := t.ParseAccessToken(raw)
		if err != nil {
			httpx.Fail(w, r, httpx.ErrUnauthorized.Wrap(err))
			return
		}

		// ParseAccessToken ya valido que el subject sea un UUID.
		userID := uuid.MustParse(claims.Subject)
		ctx := context.WithValue(r.Context(), userIDKey, userID)
		ctx = context.WithValue(ctx, usernameKey, claims.Username)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// InternalAPIKeyMiddleware protege las rutas /internal/*, que son
// servicio-a-servicio (las consume soundvibe-media/signaling) y no llevan JWT
// de usuario final.
func InternalAPIKeyMiddleware(expected string) func(http.Handler) http.Handler {
	expectedBytes := []byte(expected)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			provided := []byte(r.Header.Get("X-Internal-Api-Key"))
			// Comparacion en tiempo constante: la longitud se chequea aparte
			// porque subtle.ConstantTimeCompare devuelve 0 si difieren.
			if len(provided) != len(expectedBytes) ||
				subtle.ConstantTimeCompare(provided, expectedBytes) != 1 {
				httpx.Fail(w, r, httpx.ErrUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func bearerToken(r *http.Request) (string, bool) {
	header := r.Header.Get("Authorization")
	if header == "" {
		return "", false
	}
	scheme, token, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(scheme, "bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	return token, token != ""
}

// UserID devuelve el id del usuario autenticado. Solo tiene sentido dentro de
// una ruta montada detras de Middleware.
func UserID(ctx context.Context) (uuid.UUID, bool) {
	id, ok := ctx.Value(userIDKey).(uuid.UUID)
	return id, ok
}

// MustUserID es para handlers que ya estan detras de Middleware: si no hay
// usuario en el contexto es un error de armado del router, no del cliente.
func MustUserID(ctx context.Context) (uuid.UUID, error) {
	id, ok := UserID(ctx)
	if !ok {
		return uuid.Nil, httpx.ErrInternal.Wrap(
			errRouteWithoutAuthMiddleware)
	}
	return id, nil
}

// Username devuelve el username que venia en el access token.
func Username(ctx context.Context) (string, bool) {
	name, ok := ctx.Value(usernameKey).(string)
	return name, ok
}
