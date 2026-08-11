package apitest_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
)

type exceptionsListBody struct {
	Exceptions []struct {
		FriendID uuid.UUID `json:"friend_id"`
		Username string    `json:"username"`
		Excluded bool      `json:"excluded"`
	} `json:"exceptions"`
}

func TestSetAndListExceptions(t *testing.T) {
	h := newHarness(t)
	ana := h.register("ana")
	beto := h.register("beto")
	h.befriend(ana, beto)

	t.Run("crear excepcion", func(t *testing.T) {
		var created struct {
			FriendID uuid.UUID `json:"friend_id"`
			Username string    `json:"username"`
			Excluded bool      `json:"excluded"`
		}
		h.do(http.MethodPut, "/permissions/exceptions/"+beto.ID.String(),
			map[string]any{"excluded": true}, withToken(ana.AccessToken)).
			expectStatus(http.StatusOK).decode(&created)

		if created.FriendID != beto.ID {
			t.Errorf("friend_id = %v, se esperaba %v", created.FriendID, beto.ID)
		}
		if !created.Excluded {
			t.Error("excluded = false, se esperaba true")
		}
		if created.Username != beto.Username {
			t.Errorf("username = %q, se esperaba %q", created.Username, beto.Username)
		}
	})

	t.Run("aparece en el listado", func(t *testing.T) {
		var list exceptionsListBody
		h.do(http.MethodGet, "/permissions/exceptions", nil, withToken(ana.AccessToken)).
			expectStatus(http.StatusOK).decode(&list)

		if len(list.Exceptions) != 1 {
			t.Fatalf("excepciones = %d, se esperaba 1", len(list.Exceptions))
		}
		if !list.Exceptions[0].Excluded {
			t.Error("la excepcion listada deberia tener excluded=true")
		}
	})

	t.Run("un segundo PUT actualiza en vez de duplicar", func(t *testing.T) {
		h.do(http.MethodPut, "/permissions/exceptions/"+beto.ID.String(),
			map[string]any{"excluded": false}, withToken(ana.AccessToken)).
			expectStatus(http.StatusOK)

		var list exceptionsListBody
		h.do(http.MethodGet, "/permissions/exceptions", nil, withToken(ana.AccessToken)).
			expectStatus(http.StatusOK).decode(&list)

		if len(list.Exceptions) != 1 {
			t.Fatalf("excepciones = %d, el PUT deberia ser un upsert", len(list.Exceptions))
		}
		if list.Exceptions[0].Excluded {
			t.Error("excluded deberia haber pasado a false")
		}
	})

	t.Run("las excepciones son privadas de cada usuario", func(t *testing.T) {
		var list exceptionsListBody
		h.do(http.MethodGet, "/permissions/exceptions", nil, withToken(beto.AccessToken)).
			expectStatus(http.StatusOK).decode(&list)
		if len(list.Exceptions) != 0 {
			t.Errorf("beto ve %d excepciones ajenas, se esperaba 0", len(list.Exceptions))
		}
	})
}

func TestSetExceptionRejections(t *testing.T) {
	h := newHarness(t)
	ana := h.register("ana")
	extrano := h.register("extrano")

	t.Run("sobre alguien que no es amigo", func(t *testing.T) {
		// Sin amistad la excepcion no tendria efecto, asi que se rechaza en vez
		// de dejar configuracion muerta en la tabla.
		h.do(http.MethodPut, "/permissions/exceptions/"+extrano.ID.String(),
			map[string]any{"excluded": true}, withToken(ana.AccessToken)).
			expectStatus(http.StatusBadRequest)
	})

	t.Run("sobre uno mismo", func(t *testing.T) {
		h.do(http.MethodPut, "/permissions/exceptions/"+ana.ID.String(),
			map[string]any{"excluded": true}, withToken(ana.AccessToken)).
			expectStatus(http.StatusBadRequest)
	})

	t.Run("sobre una solicitud solo pendiente", func(t *testing.T) {
		pendiente := h.register("pendiente")
		h.sendRequest(ana, pendiente.ID).expectStatus(http.StatusCreated)
		h.do(http.MethodPut, "/permissions/exceptions/"+pendiente.ID.String(),
			map[string]any{"excluded": true}, withToken(ana.AccessToken)).
			expectStatus(http.StatusBadRequest)
	})

	t.Run("sin el campo excluded", func(t *testing.T) {
		amigo := h.register("amigo")
		h.befriend(ana, amigo)
		h.do(http.MethodPut, "/permissions/exceptions/"+amigo.ID.String(),
			map[string]any{}, withToken(ana.AccessToken)).
			expectStatus(http.StatusUnprocessableEntity)
	})

	t.Run("friend_id que no es UUID", func(t *testing.T) {
		h.do(http.MethodPut, "/permissions/exceptions/no-es-uuid",
			map[string]any{"excluded": true}, withToken(ana.AccessToken)).
			expectStatus(http.StatusBadRequest)
	})

	t.Run("sin auth", func(t *testing.T) {
		h.do(http.MethodPut, "/permissions/exceptions/"+extrano.ID.String(),
			map[string]any{"excluded": true}).expectStatus(http.StatusUnauthorized)
	})
}

func TestDeleteException(t *testing.T) {
	h := newHarness(t)
	ana := h.register("ana")
	beto := h.register("beto")
	h.befriend(ana, beto)
	h.setException(ana, beto.ID, true)

	t.Run("borra la excepcion", func(t *testing.T) {
		h.do(http.MethodDelete, "/permissions/exceptions/"+beto.ID.String(), nil,
			withToken(ana.AccessToken)).expectStatus(http.StatusNoContent)

		var list exceptionsListBody
		h.do(http.MethodGet, "/permissions/exceptions", nil, withToken(ana.AccessToken)).
			expectStatus(http.StatusOK).decode(&list)
		if len(list.Exceptions) != 0 {
			t.Errorf("excepciones = %d, se esperaba 0", len(list.Exceptions))
		}
	})

	t.Run("borrar una que no existe es 404", func(t *testing.T) {
		h.do(http.MethodDelete, "/permissions/exceptions/"+beto.ID.String(), nil,
			withToken(ana.AccessToken)).expectStatus(http.StatusNotFound)
	})

	t.Run("sin auth", func(t *testing.T) {
		h.do(http.MethodDelete, "/permissions/exceptions/"+beto.ID.String(),
			nil).expectStatus(http.StatusUnauthorized)
	})
}

func TestExceptionDisappearsWhenFriendshipEnds(t *testing.T) {
	h := newHarness(t)
	ana := h.register("ana")
	beto := h.register("beto")
	friendshipID := h.befriend(ana, beto)
	h.setException(ana, beto.ID, true)

	// La excepcion sobrevive a la ruptura de la amistad (no hay cascada entre
	// friendships y listening_share_exceptions), pero ya no tiene efecto porque
	// CanListen exige amistad aceptada. Se documenta con este test para que el
	// comportamiento sea explicito y no una sorpresa.
	h.do(http.MethodDelete, "/friendships/"+friendshipID.String(), nil,
		withToken(ana.AccessToken)).expectStatus(http.StatusNoContent)

	var decision decisionBody
	h.do(http.MethodGet,
		"/internal/listening-permission?host="+ana.ID.String()+"&listener="+beto.ID.String(),
		nil, withInternalKey(testInternalAPIKey)).
		expectStatus(http.StatusForbidden).decode(&decision)

	if decision.Reason != "not_friends" {
		t.Errorf("reason = %q, se esperaba not_friends", decision.Reason)
	}
}
