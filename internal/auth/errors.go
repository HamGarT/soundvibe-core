package auth

import (
	"errors"
	"net/http"

	"github.com/soundvibe/core/internal/httpx"
)

var errRouteWithoutAuthMiddleware = errors.New(
	"ruta autenticada montada sin el middleware de auth")

var (
	// errInvalidCredentials es deliberadamente el mismo mensaje para email
	// inexistente y password incorrecta: distinguirlos permitiria enumerar
	// cuentas registradas.
	errInvalidCredentials = httpx.NewError(http.StatusUnauthorized,
		"invalid_credentials", "email o password incorrectos")

	errInvalidRefreshToken = httpx.NewError(http.StatusUnauthorized,
		"invalid_refresh_token", "el refresh token es invalido, expiro o fue revocado")

	errInvalidAccessToken = httpx.NewError(http.StatusUnauthorized,
		"invalid_access_token", "el access token es invalido o expiro")
)
