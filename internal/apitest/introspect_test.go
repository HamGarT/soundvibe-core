package apitest_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
)

type identityBody struct {
	UserID       uuid.UUID `json:"user_id"`
	Username     string    `json:"username"`
	ShareDefault string    `json:"share_default"`
}

func TestIntrospectResolvesAccessToken(t *testing.T) {
	h := newHarness(t)
	user := h.register("introspect")

	var identity identityBody
	h.do(http.MethodPost, "/internal/introspect",
		map[string]any{"access_token": user.AccessToken},
		withInternalKey(testInternalAPIKey),
	).expectStatus(http.StatusOK).decode(&identity)

	if identity.UserID != user.ID {
		t.Errorf("user_id = %v, se esperaba %v", identity.UserID, user.ID)
	}
	if identity.Username != user.Username {
		t.Errorf("username = %q, se esperaba %q", identity.Username, user.Username)
	}
	if identity.ShareDefault != "all_friends" {
		t.Errorf("share_default = %q, se esperaba all_friends", identity.ShareDefault)
	}
}

func TestIntrospectNeverLeaksEmail(t *testing.T) {
	h := newHarness(t)
	// El prefijo no debe contener la palabra que se busca mas abajo.
	user := h.register("privado")

	// signaling no necesita el email; no hay razon para repartir datos
	// personales entre servicios que no los usan.
	resp := h.do(http.MethodPost, "/internal/introspect",
		map[string]any{"access_token": user.AccessToken},
		withInternalKey(testInternalAPIKey),
	).expectStatus(http.StatusOK)

	if strings.Contains(string(resp.body), user.Email) ||
		strings.Contains(string(resp.body), "email") {
		t.Errorf("la respuesta de introspect expone el email: %s", resp.body)
	}
}

func TestIntrospectRejectsBadTokens(t *testing.T) {
	h := newHarness(t)
	user := h.register("malostokens")

	cases := []struct {
		name  string
		token any
	}{
		{"token con basura", "no-es-un-jwt"},
		{"token vacio", ""},
		{"firmado con otro secreto", tokenSignedWithOtherSecret(t, user)},
		{"refresh token en vez de access token", user.RefreshToken},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{"access_token": tc.token}
			want := http.StatusUnauthorized
			if tc.token == "" {
				// Un token vacio no llega a validarse: falla en el validador.
				want = http.StatusUnprocessableEntity
			}
			h.do(http.MethodPost, "/internal/introspect", body,
				withInternalKey(testInternalAPIKey)).expectStatus(want)
		})
	}
}

func TestIntrospectRequiresInternalAPIKey(t *testing.T) {
	h := newHarness(t)
	user := h.register("conkey")

	body := map[string]any{"access_token": user.AccessToken}

	t.Run("sin API key", func(t *testing.T) {
		h.do(http.MethodPost, "/internal/introspect", body).
			expectStatus(http.StatusUnauthorized)
	})

	t.Run("con la API key equivocada", func(t *testing.T) {
		h.do(http.MethodPost, "/internal/introspect", body,
			withInternalKey("clave-equivocada-000000000000")).
			expectStatus(http.StatusUnauthorized)
	})

	t.Run("un JWT de usuario no sustituye la API key", func(t *testing.T) {
		h.do(http.MethodPost, "/internal/introspect", body,
			withToken(user.AccessToken)).expectStatus(http.StatusUnauthorized)
	})
}
