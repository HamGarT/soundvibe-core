package apitest_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
)

// recordLastPlayed simula lo que hace signaling cuando un host cambia de tema.
func (h *harness) recordLastPlayed(u testUser, title, artist string) {
	h.t.Helper()
	h.do(http.MethodPost, "/internal/last-played",
		map[string]any{"user_id": u.ID, "title": title, "artist": artist},
		withInternalKey(testInternalAPIKey),
	).expectStatus(http.StatusNoContent)
}

type friendWithLastPlayed struct {
	UserID     uuid.UUID `json:"user_id"`
	LastPlayed *struct {
		Title    string `json:"title"`
		Artist   string `json:"artist"`
		PlayedAt string `json:"played_at"`
	} `json:"last_played"`
}

func (h *harness) friendsOf(u testUser) []friendWithLastPlayed {
	h.t.Helper()
	var body struct {
		Friends []friendWithLastPlayed `json:"friends"`
	}
	h.do(http.MethodGet, "/friendships", nil, withToken(u.AccessToken)).
		expectStatus(http.StatusOK).decode(&body)
	return body.Friends
}

func TestUltimaCancionSeVeEnLaListaDeAmigos(t *testing.T) {
	h := newHarness(t)

	quienEscucha := h.register("host")
	amigo := h.register("amigo")
	h.befriend(quienEscucha, amigo)

	h.recordLastPlayed(quienEscucha, "Benz Truck", "Lil Peep")

	friends := h.friendsOf(amigo)
	if len(friends) != 1 {
		t.Fatalf("amigos = %d", len(friends))
	}
	if friends[0].LastPlayed == nil {
		t.Fatal("last_played = nil, el amigo tendria que verlo")
	}
	if friends[0].LastPlayed.Title != "Benz Truck" {
		t.Errorf("titulo = %q", friends[0].LastPlayed.Title)
	}
	if friends[0].LastPlayed.PlayedAt == "" {
		t.Error("played_at vacio: la fila lo muestra como tiempo relativo")
	}

	// Se pisa, no se acumula: interesa la ultima, no el historial.
	h.recordLastPlayed(quienEscucha, "Star Shopping", "Lil Peep")
	if got := h.friendsOf(amigo)[0].LastPlayed.Title; got != "Star Shopping" {
		t.Errorf("titulo despues del segundo tema = %q", got)
	}
}

// TestUltimaCancionRespetaElPermiso es el que importa: lo que alguien escucho
// hace una hora no es menos privado que lo que suena ahora, y quien se saco de
// la lista de otro espera dejar de ver las dos cosas a la vez.
func TestUltimaCancionRespetaElPermiso(t *testing.T) {
	h := newHarness(t)

	quienEscucha := h.register("host")
	permitido := h.register("permitido")
	excluido := h.register("excluido")
	h.befriend(quienEscucha, permitido)
	h.befriend(quienEscucha, excluido)
	h.setException(quienEscucha, excluido.ID, true)

	h.recordLastPlayed(quienEscucha, "Benz Truck", "Lil Peep")

	if h.friendsOf(permitido)[0].LastPlayed == nil {
		t.Error("el amigo permitido tendria que verlo")
	}
	if lp := h.friendsOf(excluido)[0].LastPlayed; lp != nil {
		t.Errorf("el excluido ve %q, no tendria que ver nada", lp.Title)
	}

	// Y apagar el compartir lo esconde de todos, sin borrar nada: volver a
	// encenderlo tiene que devolverlo tal cual estaba.
	h.setShareDefault(quienEscucha, "nobody")
	if lp := h.friendsOf(permitido)[0].LastPlayed; lp != nil {
		t.Errorf("con share_default=nobody se ve %q", lp.Title)
	}

	h.setShareDefault(quienEscucha, "all_friends")
	if h.friendsOf(permitido)[0].LastPlayed == nil {
		t.Error("al volver a compartir tendria que verse otra vez")
	}
}

func TestUltimaCancionSinNadaQueContar(t *testing.T) {
	h := newHarness(t)

	callado := h.register("callado")
	amigo := h.register("amigo")
	h.befriend(callado, amigo)

	// Nunca compartio nada: el campo se omite entero, igual que cuando no hay
	// permiso. El cliente no puede distinguir los dos casos, que es a proposito.
	if lp := h.friendsOf(amigo)[0].LastPlayed; lp != nil {
		t.Errorf("last_played = %+v, se esperaba nada", lp)
	}
}

func TestGuardarUltimaCancionNecesitaLaApiKey(t *testing.T) {
	h := newHarness(t)
	u := h.register("host")

	// Sin la clave, cualquiera podria escribir en el perfil de otro lo que
	// supuestamente escucho.
	h.do(http.MethodPost, "/internal/last-played",
		map[string]any{"user_id": u.ID, "title": "Benz Truck"},
	).expectStatus(http.StatusUnauthorized)

	// Un titulo vacio se rechaza en vez de pisar lo anterior con nada.
	h.do(http.MethodPost, "/internal/last-played",
		map[string]any{"user_id": u.ID, "title": ""},
		withInternalKey(testInternalAPIKey),
	).expectStatus(http.StatusUnprocessableEntity)
}
