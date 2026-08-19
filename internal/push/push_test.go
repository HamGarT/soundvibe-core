package push

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestBuildNotificationArmaTituloYCuerpo(t *testing.T) {
	hostID := uuid.New()
	n := buildNotification(LiveInput{
		HostID:   hostID,
		Username: "hamer",
		Title:    "Blue in Green",
		Artist:   "Miles Davis",
	})

	if n.Title != "hamer is playing" {
		t.Errorf("titulo = %q", n.Title)
	}
	if n.Body != "Blue in Green — Miles Davis" {
		t.Errorf("cuerpo = %q", n.Body)
	}
	if n.Data["host_id"] != hostID.String() {
		t.Errorf("host_id = %q, la app lo necesita para saber a quien abrir", n.Data["host_id"])
	}
	if n.Data["type"] != "friend_live" {
		t.Errorf("type = %q, la app descarta lo que no reconoce", n.Data["type"])
	}
	if !strings.HasSuffix(n.CollapseKey, hostID.String()) {
		t.Errorf("collapse key = %q, tiene que ser por host para no apilar avisos", n.CollapseKey)
	}
}

func TestBuildNotificationToleraTagsIncompletos(t *testing.T) {
	// La biblioteca sale de tags de archivos locales, que vienen a medias mas
	// seguido de lo que uno querria. Un aviso sin cuerpo, o que dijera
	// " — ", seria peor que uno generico.
	cases := []struct {
		name     string
		in       LiveInput
		wantBody string
	}{
		{
			name:     "sin artista",
			in:       LiveInput{Username: "ana", Title: "Track 03"},
			wantBody: "Track 03",
		},
		{
			name:     "sin titulo",
			in:       LiveInput{Username: "ana", Artist: "Miles Davis"},
			wantBody: "Tap to tune in",
		},
		{
			name:     "sin nada",
			in:       LiveInput{Username: "ana"},
			wantBody: "Tap to tune in",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if body := buildNotification(tc.in).Body; body != tc.wantBody {
				t.Errorf("cuerpo = %q, se esperaba %q", body, tc.wantBody)
			}
		})
	}
}

func TestBuildNotificationSinUsername(t *testing.T) {
	// El username sale de la identidad que resolvio core, asi que vacio no
	// deberia pasar — pero un titulo que empiece con " is playing" es lo peor
	// que puede salir de aca, y no cuesta nada evitarlo.
	n := buildNotification(LiveInput{Title: "So What"})
	if n.Title != "A friend is playing" {
		t.Errorf("titulo = %q", n.Title)
	}
}

func TestClassifyTokenMuerto(t *testing.T) {
	fcm := &FCM{}
	resp := jsonResponse(http.StatusNotFound, `{"error":{"code":404,"status":"NOT_FOUND",
		"message":"Requested entity was not found.",
		"details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError",
		"errorCode":"UNREGISTERED"}]}}`)

	if err := fcm.classify(resp); !errors.Is(err, ErrTokenGone) {
		t.Errorf("err = %v, se esperaba ErrTokenGone para poder borrar la fila", err)
	}
}

func TestClassifyNoBorraPorInvalidArgument(t *testing.T) {
	// INVALID_ARGUMENT tambien lo devuelve un payload mal armado. Si se tratara
	// como token muerto, un bug de serializacion vaciaria device_tokens entera
	// en el primer aviso.
	fcm := &FCM{}
	resp := jsonResponse(http.StatusBadRequest, `{"error":{"code":400,"status":"INVALID_ARGUMENT",
		"message":"Invalid JSON payload",
		"details":[{"errorCode":"INVALID_ARGUMENT"}]}}`)

	err := fcm.classify(resp)
	if err == nil {
		t.Fatal("err = nil, un 400 tiene que reportarse")
	}
	if errors.Is(err, ErrTokenGone) {
		t.Error("un INVALID_ARGUMENT no puede terminar borrando el token")
	}
}

func TestClassifyInvalidaElTokenCacheadoConUn401(t *testing.T) {
	fcm := &FCM{accessToken: "viejo"}
	resp := jsonResponse(http.StatusUnauthorized, `{"error":{"code":401,"status":"UNAUTHENTICATED"}}`)

	if err := fcm.classify(resp); err == nil {
		t.Fatal("err = nil, un 401 tiene que reportarse")
	}
	if fcm.accessToken != "" {
		t.Error("el access token cacheado tiene que descartarse para que el proximo envio pida otro")
	}
}

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
	}
}
