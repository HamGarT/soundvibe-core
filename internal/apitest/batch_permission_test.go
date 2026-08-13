package apitest_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
)

type batchResult struct {
	HostID  uuid.UUID `json:"host_id"`
	Allowed bool      `json:"allowed"`
	Reason  string    `json:"reason"`
}

type batchBody struct {
	Listener uuid.UUID     `json:"listener"`
	Results  []batchResult `json:"results"`
}

// checkPermissions consulta el endpoint en lote tal como lo haria la pantalla
// de amigos via soundvibe-media/signaling.
func (h *harness) checkPermissions(listenerID uuid.UUID, hostIDs ...uuid.UUID) *response {
	h.t.Helper()
	// El slice se manda siempre, aunque este vacio: nil serializa como null y
	// eso no es lo que mandaria el cliente real.
	hosts := make([]uuid.UUID, 0, len(hostIDs))
	hosts = append(hosts, hostIDs...)

	return h.do(http.MethodPost, "/internal/listening-permissions",
		map[string]any{"listener": listenerID, "hosts": hosts},
		withInternalKey(testInternalAPIKey))
}

// TestBatchPermissionsMatchSingleEndpoint es el test que importa: arma hosts con
// cada combinacion de share_default y excepcion, y verifica que una sola llamada
// en lote responde exactamente lo mismo que preguntar host por host. Si algun
// dia las dos rutas divergen, esto lo caza.
func TestBatchPermissionsMatchSingleEndpoint(t *testing.T) {
	h := newHarness(t)
	listener := h.register("oyente")

	// Cada host se configura distinto; el oyente es el mismo para todos.
	type setup struct {
		name         string
		areFriends   bool
		shareDefault string
		exception    *bool
	}
	excluded, included := true, false

	setups := []setup{
		{name: "sin amistad", areFriends: false, shareDefault: "all_friends"},
		{name: "all_friends sin excepcion", areFriends: true, shareDefault: "all_friends"},
		{name: "all_friends excluido", areFriends: true, shareDefault: "all_friends", exception: &excluded},
		{name: "all_friends incluido", areFriends: true, shareDefault: "all_friends", exception: &included},
		{name: "nobody", areFriends: true, shareDefault: "nobody"},
		{name: "nobody con excepcion que incluye", areFriends: true, shareDefault: "nobody", exception: &included},
		{name: "selected_only sin excepcion", areFriends: true, shareDefault: "selected_only"},
		{name: "selected_only incluido", areFriends: true, shareDefault: "selected_only", exception: &included},
		{name: "selected_only excluido", areFriends: true, shareDefault: "selected_only", exception: &excluded},
	}

	hostIDs := make([]uuid.UUID, 0, len(setups))
	for _, s := range setups {
		host := h.register("host")
		if s.areFriends {
			h.befriend(host, listener)
			if s.exception != nil {
				h.setException(host, listener.ID, *s.exception)
			}
		}
		if s.shareDefault != "all_friends" {
			h.setShareDefault(host, s.shareDefault)
		}
		hostIDs = append(hostIDs, host.ID)
	}

	var batch batchBody
	h.checkPermissions(listener.ID, hostIDs...).expectStatus(http.StatusOK).decode(&batch)

	if len(batch.Results) != len(setups) {
		t.Fatalf("results = %d, se esperaba %d", len(batch.Results), len(setups))
	}
	if batch.Listener != listener.ID {
		t.Errorf("listener = %s, se esperaba %s", batch.Listener, listener.ID)
	}

	for i, s := range setups {
		got := batch.Results[i]

		// El orden de llegada se conserva: el resultado i corresponde al host i.
		if got.HostID != hostIDs[i] {
			t.Errorf("%s: host_id = %s, se esperaba %s", s.name, got.HostID, hostIDs[i])
			continue
		}

		var single decisionBody
		h.checkPermission(hostIDs[i], listener.ID).decode(&single)

		if got.Allowed != single.Allowed || got.Reason != single.Reason {
			t.Errorf("%s: el lote dijo (%v, %q) y el endpoint individual (%v, %q)",
				s.name, got.Allowed, got.Reason, single.Allowed, single.Reason)
		}
	}
}

func TestBatchPermissionsDeduplicatesHosts(t *testing.T) {
	h := newHarness(t)
	listener := h.register("oyente")
	first := h.register("host")
	second := h.register("host")
	h.befriend(first, listener)

	var batch batchBody
	h.checkPermissions(listener.ID, first.ID, second.ID, first.ID, second.ID, first.ID).
		expectStatus(http.StatusOK).decode(&batch)

	if len(batch.Results) != 2 {
		t.Fatalf("results = %d, se esperaba 2 (uno por host unico)", len(batch.Results))
	}
	if batch.Results[0].HostID != first.ID || batch.Results[1].HostID != second.ID {
		t.Errorf("se esperaba el orden de primera aparicion [%s %s], llego [%s %s]",
			first.ID, second.ID, batch.Results[0].HostID, batch.Results[1].HostID)
	}
	if !batch.Results[0].Allowed {
		t.Errorf("el amigo con default all_friends deberia estar permitido")
	}
	if batch.Results[1].Allowed {
		t.Errorf("el desconocido no deberia estar permitido")
	}
}

func TestBatchPermissionsEdgeCases(t *testing.T) {
	h := newHarness(t)
	listener := h.register("oyente")

	t.Run("lista vacia devuelve resultados vacios", func(t *testing.T) {
		var batch batchBody
		h.checkPermissions(listener.ID).expectStatus(http.StatusOK).decode(&batch)
		if len(batch.Results) != 0 {
			t.Fatalf("results = %d, se esperaba 0", len(batch.Results))
		}
	})

	t.Run("host inexistente se responde not_friends", func(t *testing.T) {
		unknown := uuid.New()
		var batch batchBody
		h.checkPermissions(listener.ID, unknown).expectStatus(http.StatusOK).decode(&batch)

		if len(batch.Results) != 1 {
			t.Fatalf("results = %d, se esperaba 1", len(batch.Results))
		}
		if batch.Results[0].Allowed || batch.Results[0].Reason != "not_friends" {
			t.Errorf("llego (%v, %q), se esperaba (false, not_friends)",
				batch.Results[0].Allowed, batch.Results[0].Reason)
		}
	})

	t.Run("escucharse a si mismo se permite", func(t *testing.T) {
		solo := h.register("solo")
		h.setShareDefault(solo, "nobody")

		var batch batchBody
		h.checkPermissions(solo.ID, solo.ID).expectStatus(http.StatusOK).decode(&batch)
		if !batch.Results[0].Allowed || batch.Results[0].Reason != "self" {
			t.Errorf("llego (%v, %q), se esperaba (true, self)",
				batch.Results[0].Allowed, batch.Results[0].Reason)
		}
	})

	t.Run("mas hosts que el limite se rechaza", func(t *testing.T) {
		hosts := make([]uuid.UUID, 201)
		for i := range hosts {
			hosts[i] = uuid.New()
		}
		h.checkPermissions(listener.ID, hosts...).expectStatus(http.StatusBadRequest)
	})

	t.Run("justo en el limite se acepta", func(t *testing.T) {
		hosts := make([]uuid.UUID, 200)
		for i := range hosts {
			hosts[i] = uuid.New()
		}
		var batch batchBody
		h.checkPermissions(listener.ID, hosts...).expectStatus(http.StatusOK).decode(&batch)
		if len(batch.Results) != 200 {
			t.Fatalf("results = %d, se esperaba 200", len(batch.Results))
		}
	})
}

func TestBatchPermissionsBodyValidation(t *testing.T) {
	h := newHarness(t)
	host := h.register("host")

	cases := []struct {
		name string
		body any
		want int
	}{
		{"sin listener", map[string]any{"hosts": []uuid.UUID{host.ID}}, http.StatusUnprocessableEntity},
		{"listener nulo", map[string]any{"listener": uuid.Nil, "hosts": []uuid.UUID{}}, http.StatusUnprocessableEntity},
		{"listener no es UUID", map[string]any{"listener": "abc", "hosts": []uuid.UUID{}}, http.StatusBadRequest},
		{"host no es UUID", map[string]any{"listener": host.ID, "hosts": []string{"abc"}}, http.StatusBadRequest},
		{"campo desconocido", map[string]any{"listener": host.ID, "hosts": []uuid.UUID{}, "extra": 1}, http.StatusBadRequest},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h.do(http.MethodPost, "/internal/listening-permissions", tc.body,
				withInternalKey(testInternalAPIKey)).expectStatus(tc.want)
		})
	}
}

func TestBatchPermissionsRequiresInternalAPIKey(t *testing.T) {
	h := newHarness(t)
	host := h.register("host")
	body := map[string]any{"listener": host.ID, "hosts": []uuid.UUID{host.ID}}

	cases := []struct {
		name string
		opts []requestOption
	}{
		{"sin ninguna credencial", nil},
		{"con la API key equivocada", []requestOption{withInternalKey("clave-equivocada-000000000000")}},
		// Un JWT de usuario no sirve: este endpoint es servicio-a-servicio, y
		// ademas el listener va en el body, no se deduce del token.
		{"con un JWT de usuario valido", []requestOption{withToken(host.AccessToken)}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h.do(http.MethodPost, "/internal/listening-permissions", body, tc.opts...).
				expectStatus(http.StatusUnauthorized)
		})
	}
}
