package apitest_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
)

type profileBody struct {
	ID           uuid.UUID `json:"id"`
	Username     string    `json:"username"`
	Email        string    `json:"email"`
	DisplayName  *string   `json:"display_name"`
	AvatarURL    *string   `json:"avatar_url"`
	ShareDefault string    `json:"share_default"`
}

func TestGetMe(t *testing.T) {
	h := newHarness(t)
	user := h.register("perfil")

	var profile profileBody
	h.do(http.MethodGet, "/users/me", nil, withToken(user.AccessToken)).
		expectStatus(http.StatusOK).decode(&profile)

	if profile.ID != user.ID {
		t.Errorf("id = %v, se esperaba %v", profile.ID, user.ID)
	}
	if profile.Email != user.Email {
		t.Errorf("email = %q, se esperaba %q", profile.Email, user.Email)
	}
}

func TestPatchMe(t *testing.T) {
	h := newHarness(t)
	user := h.register("editar")

	t.Run("actualiza los tres campos editables", func(t *testing.T) {
		var profile profileBody
		h.do(http.MethodPatch, "/users/me", map[string]any{
			"display_name":  "Nombre Nuevo",
			"avatar_url":    "https://cdn.soundvibe.test/avatar.png",
			"share_default": "selected_only",
		}, withToken(user.AccessToken)).expectStatus(http.StatusOK).decode(&profile)

		if profile.DisplayName == nil || *profile.DisplayName != "Nombre Nuevo" {
			t.Errorf("display_name = %v", profile.DisplayName)
		}
		if profile.AvatarURL == nil || *profile.AvatarURL != "https://cdn.soundvibe.test/avatar.png" {
			t.Errorf("avatar_url = %v", profile.AvatarURL)
		}
		if profile.ShareDefault != "selected_only" {
			t.Errorf("share_default = %q", profile.ShareDefault)
		}
	})

	t.Run("un campo ausente no se toca", func(t *testing.T) {
		var profile profileBody
		h.do(http.MethodPatch, "/users/me", map[string]any{
			"display_name": "Solo El Nombre",
		}, withToken(user.AccessToken)).expectStatus(http.StatusOK).decode(&profile)

		if profile.AvatarURL == nil {
			t.Error("el avatar_url no deberia haberse borrado al no mandarlo")
		}
		if profile.ShareDefault != "selected_only" {
			t.Errorf("share_default = %q, deberia seguir en selected_only", profile.ShareDefault)
		}
	})

	t.Run("un string vacio borra el campo", func(t *testing.T) {
		var profile profileBody
		h.do(http.MethodPatch, "/users/me", map[string]any{
			"avatar_url": "",
		}, withToken(user.AccessToken)).expectStatus(http.StatusOK).decode(&profile)

		if profile.AvatarURL != nil {
			t.Errorf("avatar_url = %v, se esperaba null", *profile.AvatarURL)
		}
	})

	t.Run("body vacio es 400", func(t *testing.T) {
		h.do(http.MethodPatch, "/users/me", map[string]any{},
			withToken(user.AccessToken)).expectStatus(http.StatusBadRequest)
	})

	t.Run("share_default invalido es 422", func(t *testing.T) {
		h.do(http.MethodPatch, "/users/me", map[string]any{"share_default": "todos"},
			withToken(user.AccessToken)).expectStatus(http.StatusUnprocessableEntity)
	})

	t.Run("avatar_url que no es URL es 422", func(t *testing.T) {
		h.do(http.MethodPatch, "/users/me", map[string]any{"avatar_url": "no-es-una-url"},
			withToken(user.AccessToken)).expectStatus(http.StatusUnprocessableEntity)
	})

	t.Run("no se puede editar el username por esta via", func(t *testing.T) {
		h.do(http.MethodPatch, "/users/me", map[string]any{"username": "otro"},
			withToken(user.AccessToken)).expectStatus(http.StatusBadRequest)
	})

	t.Run("requiere auth", func(t *testing.T) {
		h.do(http.MethodPatch, "/users/me",
			map[string]any{"display_name": "x"}).expectStatus(http.StatusUnauthorized)
	})
}

func TestGetUserByUsername(t *testing.T) {
	h := newHarness(t)
	viewer := h.register("mirando")
	target := h.register("buscado")

	t.Run("perfil publico sin datos privados", func(t *testing.T) {
		resp := h.do(http.MethodGet, "/users/"+target.Username, nil,
			withToken(viewer.AccessToken)).expectStatus(http.StatusOK)

		var public profileBody
		resp.decode(&public)
		if public.ID != target.ID {
			t.Errorf("id = %v, se esperaba %v", public.ID, target.ID)
		}
		// El email y el share_default son privados: no deben aparecer en el
		// perfil que ve un tercero.
		for _, forbidden := range []string{"email", "share_default"} {
			if strings.Contains(string(resp.body), forbidden) {
				t.Errorf("el perfil publico expone %q: %s", forbidden, resp.body)
			}
		}
	})

	t.Run("busqueda insensible a mayusculas", func(t *testing.T) {
		h.do(http.MethodGet, "/users/"+strings.ToUpper(target.Username), nil,
			withToken(viewer.AccessToken)).expectStatus(http.StatusOK)
	})

	t.Run("usuario inexistente es 404", func(t *testing.T) {
		h.do(http.MethodGet, "/users/nadieconestenombre", nil,
			withToken(viewer.AccessToken)).expectStatus(http.StatusNotFound)
	})

	t.Run("requiere auth", func(t *testing.T) {
		h.do(http.MethodGet, "/users/"+target.Username, nil).expectStatus(http.StatusUnauthorized)
	})
}
