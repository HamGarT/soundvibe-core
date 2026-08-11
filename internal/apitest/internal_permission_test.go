package apitest_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
)

type decisionBody struct {
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason"`
}

// checkPermission consulta el endpoint interno tal como lo haria
// soundvibe-media/signaling.
func (h *harness) checkPermission(hostID, listenerID uuid.UUID) *response {
	h.t.Helper()
	return h.do(http.MethodGet,
		"/internal/listening-permission?host="+hostID.String()+"&listener="+listenerID.String(),
		nil, withInternalKey(testInternalAPIKey))
}

// TestListeningPermissionMatrix cubre las combinaciones de share_default y
// excepcion definidas en el plan. Es el test mas importante del servicio: es la
// unica pregunta que le hace soundvibe-media antes de dejar entrar a un room.
func TestListeningPermissionMatrix(t *testing.T) {
	type exceptionSetting int
	const (
		noException exceptionSetting = iota
		exceptionExcluded
		exceptionIncluded
	)

	cases := []struct {
		name         string
		areFriends   bool
		shareDefault string
		exception    exceptionSetting
		wantAllowed  bool
		wantReason   string
		wantStatus   int
	}{
		{
			name:         "sin amistad se deniega aunque el default sea abierto",
			areFriends:   false,
			shareDefault: "all_friends",
			exception:    noException,
			wantAllowed:  false,
			wantReason:   "not_friends",
			wantStatus:   http.StatusForbidden,
		},
		{
			name:         "all_friends sin excepcion permite",
			areFriends:   true,
			shareDefault: "all_friends",
			exception:    noException,
			wantAllowed:  true,
			wantReason:   "default_all_friends",
			wantStatus:   http.StatusOK,
		},
		{
			name:         "all_friends con excepcion excluded=true deniega",
			areFriends:   true,
			shareDefault: "all_friends",
			exception:    exceptionExcluded,
			wantAllowed:  false,
			wantReason:   "explicitly_excluded",
			wantStatus:   http.StatusForbidden,
		},
		{
			name:         "all_friends con excepcion excluded=false permite igual",
			areFriends:   true,
			shareDefault: "all_friends",
			exception:    exceptionIncluded,
			wantAllowed:  true,
			wantReason:   "default_all_friends",
			wantStatus:   http.StatusOK,
		},
		{
			name:         "nobody deniega siempre",
			areFriends:   true,
			shareDefault: "nobody",
			exception:    noException,
			wantAllowed:  false,
			wantReason:   "sharing_disabled",
			wantStatus:   http.StatusForbidden,
		},
		{
			name:         "nobody deniega incluso con una excepcion que incluye",
			areFriends:   true,
			shareDefault: "nobody",
			exception:    exceptionIncluded,
			wantAllowed:  false,
			wantReason:   "sharing_disabled",
			wantStatus:   http.StatusForbidden,
		},
		{
			name:         "selected_only sin excepcion deniega",
			areFriends:   true,
			shareDefault: "selected_only",
			exception:    noException,
			wantAllowed:  false,
			wantReason:   "not_selected",
			wantStatus:   http.StatusForbidden,
		},
		{
			name:         "selected_only con excepcion excluded=false permite",
			areFriends:   true,
			shareDefault: "selected_only",
			exception:    exceptionIncluded,
			wantAllowed:  true,
			wantReason:   "explicitly_included",
			wantStatus:   http.StatusOK,
		},
		{
			name:         "selected_only con excepcion excluded=true deniega",
			areFriends:   true,
			shareDefault: "selected_only",
			exception:    exceptionExcluded,
			wantAllowed:  false,
			wantReason:   "not_selected",
			wantStatus:   http.StatusForbidden,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			host := h.register("host")
			listener := h.register("oyente")

			if tc.areFriends {
				h.befriend(host, listener)
			}
			// La excepcion se configura antes de cambiar el default, porque con
			// share_default = nobody sigue siendo valido tener excepciones
			// guardadas y hay que probar que se ignoran.
			if tc.exception != noException && tc.areFriends {
				h.setException(host, listener.ID, tc.exception == exceptionExcluded)
			}
			if tc.shareDefault != "all_friends" {
				h.setShareDefault(host, tc.shareDefault)
			}

			var decision decisionBody
			h.checkPermission(host.ID, listener.ID).
				expectStatus(tc.wantStatus).decode(&decision)

			if decision.Allowed != tc.wantAllowed {
				t.Errorf("allowed = %v, se esperaba %v", decision.Allowed, tc.wantAllowed)
			}
			if decision.Reason != tc.wantReason {
				t.Errorf("reason = %q, se esperaba %q", decision.Reason, tc.wantReason)
			}
		})
	}
}

func TestListeningPermissionIsDirectional(t *testing.T) {
	h := newHarness(t)
	host := h.register("host")
	listener := h.register("oyente")
	h.befriend(host, listener)

	// host excluye al oyente, pero eso no dice nada sobre lo que el oyente
	// comparte: en el sentido inverso el permiso sigue abierto.
	h.setException(host, listener.ID, true)

	h.checkPermission(host.ID, listener.ID).expectStatus(http.StatusForbidden)
	h.checkPermission(listener.ID, host.ID).expectStatus(http.StatusOK)
}

func TestListeningPermissionAllowsSelf(t *testing.T) {
	h := newHarness(t)
	host := h.register("host")
	// Incluso con el compartir apagado: es su propia actividad, por ejemplo al
	// reconectar desde otro dispositivo.
	h.setShareDefault(host, "nobody")

	var decision decisionBody
	h.checkPermission(host.ID, host.ID).expectStatus(http.StatusOK).decode(&decision)
	if decision.Reason != "self" {
		t.Errorf("reason = %q, se esperaba self", decision.Reason)
	}
}

func TestListeningPermissionRequiresInternalAPIKey(t *testing.T) {
	h := newHarness(t)
	host := h.register("host")
	listener := h.register("oyente")
	h.befriend(host, listener)

	path := "/internal/listening-permission?host=" + host.ID.String() +
		"&listener=" + listener.ID.String()

	cases := []struct {
		name string
		opts []requestOption
	}{
		{"sin ninguna credencial", nil},
		{"con la API key equivocada", []requestOption{withInternalKey("clave-equivocada-000000000000")}},
		{"con una API key vacia", []requestOption{withInternalKey("")}},
		// Un JWT de usuario no sirve: este endpoint es servicio-a-servicio.
		{"con un JWT de usuario valido", []requestOption{withToken(host.AccessToken)}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h.do(http.MethodGet, path, nil, tc.opts...).expectStatus(http.StatusUnauthorized)
		})
	}
}

func TestListeningPermissionParamValidation(t *testing.T) {
	h := newHarness(t)
	host := h.register("host")

	cases := []struct {
		name  string
		query string
		want  int
	}{
		{"sin parametros", "", http.StatusBadRequest},
		{"falta listener", "?host=" + host.ID.String(), http.StatusBadRequest},
		{"falta host", "?listener=" + host.ID.String(), http.StatusBadRequest},
		{"host no es UUID", "?host=abc&listener=" + host.ID.String(), http.StatusBadRequest},
		{"listener no es UUID", "?host=" + host.ID.String() + "&listener=abc", http.StatusBadRequest},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h.do(http.MethodGet, "/internal/listening-permission"+tc.query, nil,
				withInternalKey(testInternalAPIKey)).expectStatus(tc.want)
		})
	}
}

func TestListeningPermissionWithUnknownUsers(t *testing.T) {
	h := newHarness(t)
	host := h.register("host")

	// Usuarios que no existen no son amigos de nadie: se deniega, sin filtrar
	// si la cuenta existe o no.
	var decision decisionBody
	h.checkPermission(uuid.New(), host.ID).expectStatus(http.StatusForbidden).decode(&decision)
	if decision.Reason != "not_friends" {
		t.Errorf("reason = %q, se esperaba not_friends", decision.Reason)
	}

	h.checkPermission(host.ID, uuid.New()).expectStatus(http.StatusForbidden)
}
