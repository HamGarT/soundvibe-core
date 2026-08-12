package apitest_test

import (
	"net/http"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Los avisos de revocacion salen en una goroutine para no demorar el request del
// usuario, asi que los tests esperan a que lleguen en vez de asumir que ya
// estan.
const revocationWait = 3 * time.Second

// waitForRevocations espera hasta `want` avisos y devuelve los host_id recibidos.
func waitForRevocations(t *testing.T, sig *fakeSignaling, want int) []string {
	t.Helper()

	deadline := time.Now().Add(revocationWait)
	for time.Now().Before(deadline) {
		if got := sig.received(); len(got) >= want {
			// Una pausa corta extra para detectar avisos de mas, que serian tan
			// problematicos como los que faltan.
			time.Sleep(150 * time.Millisecond)
			return sig.received()
		}
		time.Sleep(25 * time.Millisecond)
	}
	return sig.received()
}

func TestRevocationOnShareDefaultChange(t *testing.T) {
	h := newHarness(t)
	user := h.register("revoca")

	h.setShareDefault(user, "nobody")

	got := waitForRevocations(t, h.signaling, 1)
	if len(got) != 1 {
		t.Fatalf("avisos = %v, se esperaba 1 al restringir el compartir", got)
	}
	if got[0] != user.ID.String() {
		t.Errorf("aviso para %q, se esperaba %q", got[0], user.ID)
	}
}

func TestNoRevocationWhenShareDefaultUntouched(t *testing.T) {
	h := newHarness(t)
	user := h.register("sinrevoca")

	// Editar el nombre no cambia quien puede escuchar: no hay nada que revocar,
	// y avisar de todos modos seria trabajo inutil sobre el SFU.
	h.do(http.MethodPatch, "/users/me", map[string]any{"display_name": "Otro Nombre"},
		withToken(user.AccessToken)).expectStatus(http.StatusOK)

	time.Sleep(500 * time.Millisecond)
	if got := h.signaling.received(); len(got) != 0 {
		t.Errorf("avisos = %v, no deberia haber ninguno al editar solo el nombre", got)
	}
}

func TestRevocationOnExceptionChange(t *testing.T) {
	h := newHarness(t)
	ana := h.register("ana")
	beto := h.register("beto")
	h.befriend(ana, beto)

	t.Run("al crear la excepcion", func(t *testing.T) {
		h.signaling.reset()
		h.setException(ana, beto.ID, true)

		got := waitForRevocations(t, h.signaling, 1)
		if len(got) != 1 || got[0] != ana.ID.String() {
			t.Errorf("avisos = %v, se esperaba uno para %v", got, ana.ID)
		}
	})

	t.Run("al quitar la excepcion", func(t *testing.T) {
		// Quitar tambien puede quitar permiso: con selected_only, el amigo que
		// estaba incluido deja de estarlo.
		h.signaling.reset()
		h.do(http.MethodDelete, "/permissions/exceptions/"+beto.ID.String(), nil,
			withToken(ana.AccessToken)).expectStatus(http.StatusNoContent)

		got := waitForRevocations(t, h.signaling, 1)
		if len(got) != 1 || got[0] != ana.ID.String() {
			t.Errorf("avisos = %v, se esperaba uno para %v", got, ana.ID)
		}
	})
}

func TestRevocationOnUnfriendNotifiesBothRooms(t *testing.T) {
	h := newHarness(t)
	ana := h.register("ana")
	beto := h.register("beto")
	friendshipID := h.befriend(ana, beto)

	h.signaling.reset()
	h.do(http.MethodDelete, "/friendships/"+friendshipID.String(), nil,
		withToken(ana.AccessToken)).expectStatus(http.StatusNoContent)

	// Romper la amistad quita el permiso en las dos direcciones: cualquiera de
	// los dos podia estar escuchando al otro.
	got := waitForRevocations(t, h.signaling, 2)
	if len(got) != 2 {
		t.Fatalf("avisos = %v, se esperaban 2 (un room por cada lado)", got)
	}

	want := []string{ana.ID.String(), beto.ID.String()}
	sort.Strings(got)
	sort.Strings(want)
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("avisos = %v, se esperaba %v", got, want)
			break
		}
	}
}

func TestRevocationCarriesTheInternalAPIKey(t *testing.T) {
	h := newHarness(t)
	user := h.register("conclave")

	h.setShareDefault(user, "nobody")
	waitForRevocations(t, h.signaling, 1)

	// signaling rechaza el aviso sin la clave compartida.
	if key := h.signaling.lastAPIKey(); key != testInternalAPIKey {
		t.Errorf("API key enviada = %q, se esperaba la compartida", key)
	}
}

func TestPermissionChangeSucceedsWhenSignalingIsDown(t *testing.T) {
	// Lo mas importante de todo el diseño: la base de datos es la fuente de
	// verdad, y el cambio de permisos se guarda aunque signaling este caido. En
	// el peor caso se degrada a "se revalida en el proximo join".
	h := newHarnessWithSignalingURL(t, "http://127.0.0.1:1")
	user := h.register("caido")

	var profile profileBody
	h.do(http.MethodPatch, "/users/me", map[string]any{"share_default": "nobody"},
		withToken(user.AccessToken)).expectStatus(http.StatusOK).decode(&profile)

	if profile.ShareDefault != "nobody" {
		t.Errorf("share_default = %q, el cambio debe guardarse igual", profile.ShareDefault)
	}

	// Y sigue guardado al releer.
	h.do(http.MethodGet, "/users/me", nil, withToken(user.AccessToken)).
		expectStatus(http.StatusOK).decode(&profile)
	if profile.ShareDefault != "nobody" {
		t.Errorf("share_default releido = %q, se esperaba nobody", profile.ShareDefault)
	}
}

func TestPermissionChangeSucceedsWhenSignalingErrors(t *testing.T) {
	h := newHarness(t)
	// signaling responde 500 a todo: tampoco puede afectar al usuario.
	h.signaling.status = http.StatusInternalServerError
	user := h.register("error500")

	h.do(http.MethodPatch, "/users/me", map[string]any{"share_default": "selected_only"},
		withToken(user.AccessToken)).expectStatus(http.StatusOK)

	h.do(http.MethodDelete, "/friendships/"+uuid.NewString(), nil,
		withToken(user.AccessToken)).expectStatus(http.StatusNotFound)
}

func TestNoRevocationWhenNothingWasDeleted(t *testing.T) {
	h := newHarness(t)
	user := h.register("nada")

	// Borrar una amistad inexistente no cambia ningun permiso: no hay que
	// molestar al SFU.
	h.do(http.MethodDelete, "/friendships/"+uuid.NewString(), nil,
		withToken(user.AccessToken)).expectStatus(http.StatusNotFound)

	time.Sleep(500 * time.Millisecond)
	if got := h.signaling.received(); len(got) != 0 {
		t.Errorf("avisos = %v, no deberia haber ninguno", got)
	}
}
