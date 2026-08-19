package apitest_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
)

type friendshipBody struct {
	ID          uuid.UUID `json:"id"`
	RequesterID uuid.UUID `json:"requester_id"`
	AddresseeID uuid.UUID `json:"addressee_id"`
	Status      string    `json:"status"`
	RespondedAt *string   `json:"responded_at"`
}

type friendsListBody struct {
	Friends []struct {
		FriendshipID uuid.UUID `json:"friendship_id"`
		UserID       uuid.UUID `json:"user_id"`
		Username     string    `json:"username"`
	} `json:"friends"`
}

type pendingListBody struct {
	Requests []struct {
		FriendshipID uuid.UUID `json:"friendship_id"`
		UserID       uuid.UUID `json:"user_id"`
		Username     string    `json:"username"`
	} `json:"requests"`
}

func (h *harness) sendRequest(from testUser, toID uuid.UUID) *response {
	h.t.Helper()
	return h.do(http.MethodPost, "/friendships/requests",
		map[string]any{"addressee_id": toID}, withToken(from.AccessToken))
}

func TestSendFriendRequest(t *testing.T) {
	h := newHarness(t)
	ana := h.register("ana")
	beto := h.register("beto")

	var created friendshipBody
	h.sendRequest(ana, beto.ID).expectStatus(http.StatusCreated).decode(&created)

	if created.Status != "pending" {
		t.Errorf("status = %q, se esperaba pending", created.Status)
	}
	if created.RequesterID != ana.ID || created.AddresseeID != beto.ID {
		t.Errorf("la solicitud quedo entre %v y %v", created.RequesterID, created.AddresseeID)
	}
	if created.RespondedAt != nil {
		t.Errorf("responded_at = %v, se esperaba null en una solicitud pendiente", *created.RespondedAt)
	}
}

func TestSendFriendRequestRejections(t *testing.T) {
	h := newHarness(t)
	ana := h.register("ana")
	beto := h.register("beto")

	t.Run("a uno mismo", func(t *testing.T) {
		h.sendRequest(ana, ana.ID).expectStatus(http.StatusBadRequest)
	})

	t.Run("a un usuario inexistente", func(t *testing.T) {
		h.sendRequest(ana, uuid.New()).expectStatus(http.StatusNotFound)
	})

	t.Run("addressee_id que no es UUID", func(t *testing.T) {
		h.do(http.MethodPost, "/friendships/requests",
			map[string]any{"addressee_id": "no-es-uuid"},
			withToken(ana.AccessToken)).expectStatus(http.StatusBadRequest)
	})

	t.Run("sin auth", func(t *testing.T) {
		h.do(http.MethodPost, "/friendships/requests",
			map[string]any{"addressee_id": beto.ID}).expectStatus(http.StatusUnauthorized)
	})

	t.Run("duplicada", func(t *testing.T) {
		h.sendRequest(ana, beto.ID).expectStatus(http.StatusCreated)
		h.sendRequest(ana, beto.ID).expectStatus(http.StatusConflict)
	})

	t.Run("en sentido inverso cuando ya hay una pendiente", func(t *testing.T) {
		// beto no puede abrir una segunda fila para el mismo par: tiene que
		// aceptar la que ya recibio.
		h.sendRequest(beto, ana.ID).expectStatus(http.StatusConflict)
	})
}

func TestAcceptFriendRequest(t *testing.T) {
	h := newHarness(t)
	ana := h.register("ana")
	beto := h.register("beto")

	var created friendshipBody
	h.sendRequest(ana, beto.ID).expectStatus(http.StatusCreated).decode(&created)
	path := "/friendships/" + created.ID.String() + "/accept"

	t.Run("el emisor no puede aceptar su propia solicitud", func(t *testing.T) {
		h.do(http.MethodPost, path, nil, withToken(ana.AccessToken)).
			expectStatus(http.StatusForbidden)
	})

	t.Run("un tercero no puede aceptarla ni saber que existe", func(t *testing.T) {
		carla := h.register("carla")
		h.do(http.MethodPost, path, nil, withToken(carla.AccessToken)).
			expectStatus(http.StatusNotFound)
	})

	t.Run("el destinatario la acepta", func(t *testing.T) {
		var accepted friendshipBody
		h.do(http.MethodPost, path, nil, withToken(beto.AccessToken)).
			expectStatus(http.StatusOK).decode(&accepted)

		if accepted.Status != "accepted" {
			t.Errorf("status = %q, se esperaba accepted", accepted.Status)
		}
		if accepted.RespondedAt == nil {
			t.Error("responded_at deberia quedar seteado al aceptar")
		}
	})

	t.Run("aceptar dos veces es 409", func(t *testing.T) {
		h.do(http.MethodPost, path, nil, withToken(beto.AccessToken)).
			expectStatus(http.StatusConflict)
	})

	t.Run("una amistad inexistente es 404", func(t *testing.T) {
		h.do(http.MethodPost, "/friendships/"+uuid.NewString()+"/accept", nil,
			withToken(beto.AccessToken)).expectStatus(http.StatusNotFound)
	})
}

func TestRejectFriendRequest(t *testing.T) {
	h := newHarness(t)
	ana := h.register("ana")
	beto := h.register("beto")

	t.Run("el destinatario rechaza", func(t *testing.T) {
		var created friendshipBody
		h.sendRequest(ana, beto.ID).expectStatus(http.StatusCreated).decode(&created)

		h.do(http.MethodPost, "/friendships/"+created.ID.String()+"/reject", nil,
			withToken(beto.AccessToken)).expectStatus(http.StatusNoContent)

		// Tras el rechazo la fila desaparece, asi que el par puede reintentar.
		h.sendRequest(ana, beto.ID).expectStatus(http.StatusCreated)
	})

	t.Run("el emisor cancela su solicitud", func(t *testing.T) {
		var pending pendingListBody
		h.do(http.MethodGet, "/friendships/requests/pending", nil,
			withToken(beto.AccessToken)).expectStatus(http.StatusOK).decode(&pending)
		if len(pending.Requests) != 1 {
			t.Fatalf("solicitudes pendientes = %d, se esperaba 1", len(pending.Requests))
		}

		h.do(http.MethodPost, "/friendships/"+pending.Requests[0].FriendshipID.String()+"/reject",
			nil, withToken(ana.AccessToken)).expectStatus(http.StatusNoContent)
	})

	t.Run("no se puede rechazar una amistad ya aceptada", func(t *testing.T) {
		friendshipID := h.befriend(ana, beto)
		h.do(http.MethodPost, "/friendships/"+friendshipID.String()+"/reject", nil,
			withToken(beto.AccessToken)).expectStatus(http.StatusConflict)
	})

	t.Run("un tercero no puede rechazar", func(t *testing.T) {
		carla := h.register("carla")
		dario := h.register("dario")
		var created friendshipBody
		h.sendRequest(carla, dario.ID).expectStatus(http.StatusCreated).decode(&created)

		intruso := h.register("intruso")
		h.do(http.MethodPost, "/friendships/"+created.ID.String()+"/reject", nil,
			withToken(intruso.AccessToken)).expectStatus(http.StatusNotFound)
	})
}

func TestDeleteFriendship(t *testing.T) {
	h := newHarness(t)
	ana := h.register("ana")
	beto := h.register("beto")
	friendshipID := h.befriend(ana, beto)

	t.Run("un tercero no puede borrarla", func(t *testing.T) {
		carla := h.register("carla")
		h.do(http.MethodDelete, "/friendships/"+friendshipID.String(), nil,
			withToken(carla.AccessToken)).expectStatus(http.StatusNotFound)
	})

	t.Run("cualquiera de los dos puede borrarla", func(t *testing.T) {
		h.do(http.MethodDelete, "/friendships/"+friendshipID.String(), nil,
			withToken(beto.AccessToken)).expectStatus(http.StatusNoContent)

		var friends friendsListBody
		h.do(http.MethodGet, "/friendships", nil, withToken(ana.AccessToken)).
			expectStatus(http.StatusOK).decode(&friends)
		if len(friends.Friends) != 0 {
			t.Errorf("amigos = %d, se esperaba 0 tras eliminar la amistad", len(friends.Friends))
		}
	})

	t.Run("borrar dos veces es 404", func(t *testing.T) {
		h.do(http.MethodDelete, "/friendships/"+friendshipID.String(), nil,
			withToken(ana.AccessToken)).expectStatus(http.StatusNotFound)
	})
}

func TestListFriendsIsSymmetric(t *testing.T) {
	h := newHarness(t)
	ana := h.register("ana")
	beto := h.register("beto")
	h.befriend(ana, beto)

	// La amistad se guarda en una sola fila, asi que la lista tiene que salir
	// igual mirando desde cualquiera de los dos lados.
	for _, tc := range []struct {
		viewer testUser
		friend testUser
	}{
		{ana, beto},
		{beto, ana},
	} {
		var friends friendsListBody
		h.do(http.MethodGet, "/friendships", nil, withToken(tc.viewer.AccessToken)).
			expectStatus(http.StatusOK).decode(&friends)

		if len(friends.Friends) != 1 {
			t.Fatalf("%s ve %d amigos, se esperaba 1", tc.viewer.Username, len(friends.Friends))
		}
		if friends.Friends[0].UserID != tc.friend.ID {
			t.Errorf("%s ve como amigo a %v, se esperaba %v",
				tc.viewer.Username, friends.Friends[0].UserID, tc.friend.ID)
		}
	}
}

func TestListFriendsExcludesPending(t *testing.T) {
	h := newHarness(t)
	ana := h.register("ana")
	beto := h.register("beto")
	h.sendRequest(ana, beto.ID).expectStatus(http.StatusCreated)

	for _, viewer := range []testUser{ana, beto} {
		var friends friendsListBody
		h.do(http.MethodGet, "/friendships", nil, withToken(viewer.AccessToken)).
			expectStatus(http.StatusOK).decode(&friends)
		if len(friends.Friends) != 0 {
			t.Errorf("%s ve %d amigos, una solicitud pendiente no cuenta como amistad",
				viewer.Username, len(friends.Friends))
		}
	}
}

func TestListPendingRequestsOnlyShowsReceived(t *testing.T) {
	h := newHarness(t)
	ana := h.register("ana")
	beto := h.register("beto")
	h.sendRequest(ana, beto.ID).expectStatus(http.StatusCreated)

	t.Run("el destinatario la ve", func(t *testing.T) {
		var pending pendingListBody
		h.do(http.MethodGet, "/friendships/requests/pending", nil,
			withToken(beto.AccessToken)).expectStatus(http.StatusOK).decode(&pending)

		if len(pending.Requests) != 1 {
			t.Fatalf("solicitudes = %d, se esperaba 1", len(pending.Requests))
		}
		if pending.Requests[0].UserID != ana.ID {
			t.Errorf("la solicitud viene de %v, se esperaba %v", pending.Requests[0].UserID, ana.ID)
		}
	})

	t.Run("el emisor no la ve en su lista de recibidas", func(t *testing.T) {
		var pending pendingListBody
		h.do(http.MethodGet, "/friendships/requests/pending", nil,
			withToken(ana.AccessToken)).expectStatus(http.StatusOK).decode(&pending)
		if len(pending.Requests) != 0 {
			t.Errorf("solicitudes = %d, las enviadas no van en esta lista", len(pending.Requests))
		}
	})
}

func TestFriendshipRoutesRequireAuth(t *testing.T) {
	h := newHarness(t)
	id := uuid.NewString()

	cases := []struct{ method, path string }{
		{http.MethodGet, "/friendships"},
		{http.MethodGet, "/friendships/requests/pending"},
		{http.MethodPost, "/friendships/" + id + "/accept"},
		{http.MethodPost, "/friendships/" + id + "/reject"},
		{http.MethodDelete, "/friendships/" + id},
	}

	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			h.do(tc.method, tc.path, nil).expectStatus(http.StatusUnauthorized)
		})
	}
}

// TestSolicitudesEnviadasSeListanYSeCancelan cubre el caso que motivo la
// pantalla: una solicitud mandada al handle equivocado. Sin poder verla ni
// cancelarla el par queda trabado, porque una segunda solicitud choca con el
// indice unico sobre el par.
func TestSolicitudesEnviadasSeListanYSeCancelan(t *testing.T) {
	h := newHarness(t)

	quienEnvia := h.register("emisor")
	quienRecibe := h.register("receptor")

	var created struct {
		ID uuid.UUID `json:"id"`
	}
	h.do(http.MethodPost, "/friendships/requests",
		map[string]any{"addressee_id": quienRecibe.ID},
		withToken(quienEnvia.AccessToken),
	).expectStatus(http.StatusCreated).decode(&created)

	// Para quien la envio aparece en enviadas, con el perfil del destinatario.
	var sent struct {
		Requests []struct {
			FriendshipID uuid.UUID `json:"friendship_id"`
			UserID       uuid.UUID `json:"user_id"`
			Username     string    `json:"username"`
		} `json:"requests"`
	}
	h.do(http.MethodGet, "/friendships/requests/sent", nil, withToken(quienEnvia.AccessToken)).
		expectStatus(http.StatusOK).decode(&sent)

	if len(sent.Requests) != 1 || sent.Requests[0].UserID != quienRecibe.ID {
		t.Fatalf("enviadas = %+v, se esperaba una hacia el receptor", sent.Requests)
	}
	if sent.Requests[0].Username != quienRecibe.Username {
		t.Errorf("username = %q, tiene que ser el del destinatario", sent.Requests[0].Username)
	}

	// Y no aparece en las enviadas del otro: el destinatario la ve como
	// recibida, no como propia.
	var sentDelOtro struct {
		Requests []map[string]any `json:"requests"`
	}
	h.do(http.MethodGet, "/friendships/requests/sent", nil, withToken(quienRecibe.AccessToken)).
		expectStatus(http.StatusOK).decode(&sentDelOtro)
	if len(sentDelOtro.Requests) != 0 {
		t.Errorf("enviadas del receptor = %+v, se esperaba ninguna", sentDelOtro.Requests)
	}

	// Cancelar es la misma ruta que rechazar, desde el lado de quien la envio.
	h.do(http.MethodPost, "/friendships/"+created.ID.String()+"/reject", nil,
		withToken(quienEnvia.AccessToken)).expectStatus(http.StatusNoContent)

	h.do(http.MethodGet, "/friendships/requests/sent", nil, withToken(quienEnvia.AccessToken)).
		expectStatus(http.StatusOK).decode(&sent)
	if len(sent.Requests) != 0 {
		t.Errorf("enviadas despues de cancelar = %+v", sent.Requests)
	}

	// Y la fila se borro, no quedo en otro estado: el par tiene que poder
	// volver a intentarlo.
	h.do(http.MethodPost, "/friendships/requests",
		map[string]any{"addressee_id": quienRecibe.ID},
		withToken(quienEnvia.AccessToken),
	).expectStatus(http.StatusCreated)
}

func TestSolicitudesEnviadasNoIncluyenLasAceptadas(t *testing.T) {
	h := newHarness(t)

	quienEnvia := h.register("emisor")
	quienRecibe := h.register("receptor")
	h.befriend(quienEnvia, quienRecibe)

	// Ya son amigos: la fila sigue existiendo pero en 'accepted', y una
	// pantalla de pendientes que la mostrara ofreceria cancelar una amistad
	// creyendo que cancela una solicitud.
	var sent struct {
		Requests []map[string]any `json:"requests"`
	}
	h.do(http.MethodGet, "/friendships/requests/sent", nil, withToken(quienEnvia.AccessToken)).
		expectStatus(http.StatusOK).decode(&sent)

	if len(sent.Requests) != 0 {
		t.Errorf("enviadas = %+v, una amistad aceptada ya no es una solicitud", sent.Requests)
	}
}
