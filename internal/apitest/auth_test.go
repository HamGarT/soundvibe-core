package apitest_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/soundvibe/core/internal/auth"
)

func TestRegisterCreatesUserAndTokens(t *testing.T) {
	h := newHarness(t)

	var body authBody
	h.do(http.MethodPost, "/auth/register", map[string]any{
		"username":     "Nuevo123",
		"email":        "Nuevo@Test.SoundVibe",
		"password":     testPassword,
		"display_name": "  Nuevo Usuario  ",
	}).expectStatus(http.StatusCreated).decode(&body)

	// username y email se normalizan a minusculas para que la unicidad no
	// dependa de como los escribio el cliente.
	if body.User.Username != "nuevo123" {
		t.Errorf("username = %q, se esperaba %q", body.User.Username, "nuevo123")
	}
	if body.User.Email != "nuevo@test.soundvibe" {
		t.Errorf("email = %q, se esperaba %q", body.User.Email, "nuevo@test.soundvibe")
	}
	if body.User.DisplayName == nil || *body.User.DisplayName != "Nuevo Usuario" {
		t.Errorf("display_name = %v, se esperaba \"Nuevo Usuario\" sin espacios", body.User.DisplayName)
	}
	if body.User.ShareDefault != "all_friends" {
		t.Errorf("share_default = %q, se esperaba all_friends por defecto", body.User.ShareDefault)
	}
	if body.Tokens.AccessToken == "" || body.Tokens.RefreshToken == "" {
		t.Error("se esperaban access token y refresh token")
	}
	if body.Tokens.TokenType != "Bearer" {
		t.Errorf("token_type = %q, se esperaba Bearer", body.Tokens.TokenType)
	}
	if body.Tokens.ExpiresIn != 900 {
		t.Errorf("expires_in = %d, se esperaban 900 segundos (15 min)", body.Tokens.ExpiresIn)
	}
}

func TestRegisterNeverReturnsPasswordHash(t *testing.T) {
	h := newHarness(t)

	resp := h.do(http.MethodPost, "/auth/register", map[string]any{
		"username": "sinhash01",
		"email":    "sinhash01@test.soundvibe",
		"password": testPassword,
	}).expectStatus(http.StatusCreated)

	for _, forbidden := range []string{"password", "$2a$", "$2b$"} {
		if strings.Contains(string(resp.body), forbidden) {
			t.Errorf("la respuesta de register contiene %q: %s", forbidden, resp.body)
		}
	}
}

func TestRegisterRejectsDuplicates(t *testing.T) {
	h := newHarness(t)
	existing := h.register("dup")

	t.Run("username duplicado", func(t *testing.T) {
		code := h.do(http.MethodPost, "/auth/register", map[string]any{
			"username": existing.Username,
			"email":    "otro-" + existing.Email,
			"password": testPassword,
		}).expectStatus(http.StatusConflict).errorCode()
		if code != "conflict" {
			t.Errorf("code = %q, se esperaba conflict", code)
		}
	})

	t.Run("email duplicado", func(t *testing.T) {
		h.do(http.MethodPost, "/auth/register", map[string]any{
			"username": "otro" + existing.Username,
			"email":    existing.Email,
			"password": testPassword,
		}).expectStatus(http.StatusConflict)
	})

	t.Run("username duplicado con otra capitalizacion", func(t *testing.T) {
		h.do(http.MethodPost, "/auth/register", map[string]any{
			"username": strings.ToUpper(existing.Username),
			"email":    "mayus-" + existing.Email,
			"password": testPassword,
		}).expectStatus(http.StatusConflict)
	})
}

func TestRegisterValidation(t *testing.T) {
	h := newHarness(t)

	cases := []struct {
		name string
		body map[string]any
		want int
	}{
		{"username muy corto", map[string]any{"username": "ab", "email": "a@b.co", "password": testPassword}, http.StatusUnprocessableEntity},
		{"username no alfanumerico", map[string]any{"username": "con-guion", "email": "a@b.co", "password": testPassword}, http.StatusUnprocessableEntity},
		{"email invalido", map[string]any{"username": "valido01", "email": "no-es-email", "password": testPassword}, http.StatusUnprocessableEntity},
		{"password muy corta", map[string]any{"username": "valido02", "email": "a@b.co", "password": "corta"}, http.StatusUnprocessableEntity},
		{"password mas larga que el limite de bcrypt", map[string]any{"username": "valido03", "email": "a@b.co", "password": strings.Repeat("x", 73)}, http.StatusUnprocessableEntity},
		{"falta la password", map[string]any{"username": "valido04", "email": "a@b.co"}, http.StatusUnprocessableEntity},
		{"campo desconocido", map[string]any{"username": "valido05", "email": "a@b.co", "password": testPassword, "is_admin": true}, http.StatusBadRequest},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h.do(http.MethodPost, "/auth/register", tc.body).expectStatus(tc.want)
		})
	}
}

func TestLogin(t *testing.T) {
	h := newHarness(t)
	user := h.register("login")

	t.Run("credenciales correctas", func(t *testing.T) {
		var body authBody
		h.do(http.MethodPost, "/auth/login", map[string]any{
			"email":    user.Email,
			"password": testPassword,
		}).expectStatus(http.StatusOK).decode(&body)

		if body.User.ID != user.ID {
			t.Errorf("id = %v, se esperaba %v", body.User.ID, user.ID)
		}
		if body.Tokens.AccessToken == "" {
			t.Error("se esperaba un access token")
		}
	})

	t.Run("email con otra capitalizacion", func(t *testing.T) {
		h.do(http.MethodPost, "/auth/login", map[string]any{
			"email":    strings.ToUpper(user.Email),
			"password": testPassword,
		}).expectStatus(http.StatusOK)
	})

	t.Run("password incorrecta", func(t *testing.T) {
		code := h.do(http.MethodPost, "/auth/login", map[string]any{
			"email":    user.Email,
			"password": "password-incorrecta-1",
		}).expectStatus(http.StatusUnauthorized).errorCode()
		if code != "invalid_credentials" {
			t.Errorf("code = %q, se esperaba invalid_credentials", code)
		}
	})

	t.Run("email inexistente devuelve el mismo error que password incorrecta", func(t *testing.T) {
		// Mismo codigo y mismo status: distinguirlos permitiria enumerar cuentas.
		code := h.do(http.MethodPost, "/auth/login", map[string]any{
			"email":    "nadie-aqui@test.soundvibe",
			"password": testPassword,
		}).expectStatus(http.StatusUnauthorized).errorCode()
		if code != "invalid_credentials" {
			t.Errorf("code = %q, se esperaba invalid_credentials", code)
		}
	})
}

func TestRefreshRotatesTokens(t *testing.T) {
	h := newHarness(t)
	user := h.register("refresh")

	var refreshed authBody
	h.do(http.MethodPost, "/auth/refresh", map[string]any{
		"refresh_token": user.RefreshToken,
	}).expectStatus(http.StatusOK).decode(&refreshed)

	if refreshed.Tokens.RefreshToken == user.RefreshToken {
		t.Error("el refresh token deberia rotar en cada uso")
	}
	if refreshed.Tokens.AccessToken == "" {
		t.Error("se esperaba un access token nuevo")
	}

	// El token viejo queda revocado: reusarlo no debe funcionar.
	h.do(http.MethodPost, "/auth/refresh", map[string]any{
		"refresh_token": user.RefreshToken,
	}).expectStatus(http.StatusUnauthorized)

	// El nuevo si funciona.
	h.do(http.MethodPost, "/auth/refresh", map[string]any{
		"refresh_token": refreshed.Tokens.RefreshToken,
	}).expectStatus(http.StatusOK)
}

func TestRefreshRejectsGarbage(t *testing.T) {
	h := newHarness(t)

	code := h.do(http.MethodPost, "/auth/refresh", map[string]any{
		"refresh_token": "esto-no-es-un-refresh-token",
	}).expectStatus(http.StatusUnauthorized).errorCode()
	if code != "invalid_refresh_token" {
		t.Errorf("code = %q, se esperaba invalid_refresh_token", code)
	}
}

func TestLogoutRevokesRefreshToken(t *testing.T) {
	h := newHarness(t)
	user := h.register("logout")

	h.do(http.MethodPost, "/auth/logout",
		map[string]any{"refresh_token": user.RefreshToken},
		withToken(user.AccessToken),
	).expectStatus(http.StatusNoContent)

	h.do(http.MethodPost, "/auth/refresh", map[string]any{
		"refresh_token": user.RefreshToken,
	}).expectStatus(http.StatusUnauthorized)
}

func TestLogoutWithoutBodyRevokesAllSessions(t *testing.T) {
	h := newHarness(t)
	user := h.register("logoutall")

	// Segunda sesion del mismo usuario, como si entrara desde otro dispositivo.
	var second authBody
	h.do(http.MethodPost, "/auth/login", map[string]any{
		"email":    user.Email,
		"password": testPassword,
	}).expectStatus(http.StatusOK).decode(&second)

	h.do(http.MethodPost, "/auth/logout", nil,
		withToken(user.AccessToken)).expectStatus(http.StatusNoContent)

	for name, token := range map[string]string{
		"sesion original": user.RefreshToken,
		"segunda sesion":  second.Tokens.RefreshToken,
	} {
		t.Run(name, func(t *testing.T) {
			h.do(http.MethodPost, "/auth/refresh",
				map[string]any{"refresh_token": token}).expectStatus(http.StatusUnauthorized)
		})
	}
}

func TestLogoutRequiresAuth(t *testing.T) {
	h := newHarness(t)
	h.do(http.MethodPost, "/auth/logout", nil).expectStatus(http.StatusUnauthorized)
}

func TestLogoutOfAnotherUsersTokenIsForbidden(t *testing.T) {
	h := newHarness(t)
	victim := h.register("victima")
	attacker := h.register("atacante")

	h.do(http.MethodPost, "/auth/logout",
		map[string]any{"refresh_token": victim.RefreshToken},
		withToken(attacker.AccessToken),
	).expectStatus(http.StatusForbidden)

	// El refresh token de la victima sigue siendo valido.
	h.do(http.MethodPost, "/auth/refresh",
		map[string]any{"refresh_token": victim.RefreshToken}).expectStatus(http.StatusOK)
}

func TestProtectedRouteRejectsBadTokens(t *testing.T) {
	h := newHarness(t)
	user := h.register("token")

	cases := []struct {
		name string
		opts []requestOption
	}{
		{"sin header Authorization", nil},
		{"token vacio", []requestOption{withToken("")}},
		{"token con basura", []requestOption{withToken("no.es.un.jwt")}},
		{"firmado con otro secreto", []requestOption{withToken(tokenSignedWithOtherSecret(t, user))}},
		{"esquema equivocado", []requestOption{func(r *http.Request) {
			r.Header.Set("Authorization", "Basic "+user.AccessToken)
		}}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h.do(http.MethodGet, "/users/me", nil, tc.opts...).expectStatus(http.StatusUnauthorized)
		})
	}
}

// tokenSignedWithOtherSecret emite un access token valido en forma pero firmado
// con un secreto distinto al del servidor.
func tokenSignedWithOtherSecret(t *testing.T, user testUser) string {
	t.Helper()

	manager := auth.NewTokenManager(configWithSecret("un-secreto-completamente-distinto-0001"))
	token, _, err := manager.NewAccessToken(user.ID, user.Username)
	if err != nil {
		t.Fatalf("no se pudo firmar el token de prueba: %v", err)
	}
	return token
}

func TestHealthNeedsNoAuth(t *testing.T) {
	h := newHarness(t)

	var body struct {
		Status   string `json:"status"`
		Database string `json:"database"`
	}
	h.do(http.MethodGet, "/health", nil).expectStatus(http.StatusOK).decode(&body)

	if body.Status != "ok" || body.Database != "ok" {
		t.Errorf("health = %+v, se esperaba todo ok", body)
	}
}
