// Package apitest_test contiene los tests de integracion del servicio, que
// entran por HTTP igual que lo haria la app movil o el servicio de signaling.
//
// Estan en un paquete propio y no dentro de cada paquete de dominio para evitar
// un ciclo de imports: el harness necesita httpserver, y httpserver importa
// todos los paquetes de dominio.
package apitest_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/soundvibe/core/internal/config"
	"github.com/soundvibe/core/internal/httpserver"
	"github.com/soundvibe/core/internal/testutil"
)

const (
	testInternalAPIKey = "clave-interna-de-test-0123456789"
	testAccessSecret   = "secreto-de-access-para-tests-0123456789"
	testRefreshSecret  = "secreto-de-refresh-para-tests-9876543210"
	testPassword       = "password-de-test-1234"
)

// fakeSignaling imita el /internal/revoke de soundvibe-media/signaling, para
// poder verificar que core avisa cuando cambian los permisos sin necesitar el
// otro servicio ni un SFU.
type fakeSignaling struct {
	server *httptest.Server

	mu      sync.Mutex
	hostIDs []string
	apiKey  string
	// status permite simular que signaling responde con error.
	status int
}

func newFakeSignaling(t *testing.T) *fakeSignaling {
	t.Helper()

	f := &fakeSignaling{status: http.StatusOK}

	mux := http.NewServeMux()
	mux.HandleFunc("/internal/revoke", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			HostID string `json:"host_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)

		f.mu.Lock()
		f.hostIDs = append(f.hostIDs, in.HostID)
		f.apiKey = r.Header.Get("X-Internal-Api-Key")
		status := f.status
		f.mu.Unlock()

		w.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = w.Write([]byte(`{"room":"listen:x","checked":0,"evicted":0}`))
		}
	})

	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeSignaling) received() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.hostIDs))
	copy(out, f.hostIDs)
	return out
}

func (f *fakeSignaling) lastAPIKey() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.apiKey
}

func (f *fakeSignaling) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hostIDs = nil
}

type harness struct {
	t         *testing.T
	server    *httptest.Server
	signaling *fakeSignaling
	// sender es el enviador de avisos push del servidor, falso, para poder ver
	// a quien se le habria mandado.
	sender *fakeSender
	// pool es la misma BD contra la que corre el servidor. Se guarda —en vez de
	// que cada test la pida por su cuenta— porque testutil.Pool trunca las
	// tablas al devolverla, y pedirla dos veces borraria lo que el harness ya
	// habia creado.
	pool *pgxpool.Pool
}

func newHarness(t *testing.T) *harness {
	t.Helper()

	fake := newFakeSignaling(t)
	h := newHarnessWithSignalingURL(t, fake.server.URL)
	h.signaling = fake
	return h
}

// newHarnessWithSignalingURL permite apuntar a una URL que no responde, para
// probar que un cambio de permisos se guarda igual con signaling caido.
func newHarnessWithSignalingURL(t *testing.T, signalingURL string) *harness {
	t.Helper()

	pool := testutil.Pool(t)

	cfg := config.Config{
		SignalingInternalURL: signalingURL,
		Env:                  "test",
		Port:                 "0",
		JWT: config.JWTConfig{
			AccessSecret:  []byte(testAccessSecret),
			RefreshSecret: []byte(testRefreshSecret),
			AccessTTL:     15 * time.Minute,
			RefreshTTL:    30 * 24 * time.Hour,
		},
		InternalAPIKey: testInternalAPIKey,
		// Limite alto: todos los requests de la suite salen de 127.0.0.1 y con
		// el limite de produccion se frenarian entre si.
		AuthRateLimitPerMinute: 100000,
		AuthRateLimitBurst:     100000,
	}

	sender := newFakeSender()
	server := httptest.NewServer(httpserver.NewWithPushSender(cfg, pool, sender))
	t.Cleanup(server.Close)

	return &harness{t: t, server: server, pool: pool, sender: sender}
}

// configWithSecret arma una config de JWT con otro secreto de firma, para
// probar que el servidor rechaza tokens que no firmo el.
func configWithSecret(secret string) config.JWTConfig {
	return config.JWTConfig{
		AccessSecret:  []byte(secret),
		RefreshSecret: []byte(secret),
		AccessTTL:     15 * time.Minute,
		RefreshTTL:    30 * 24 * time.Hour,
	}
}

// response es la respuesta cruda mas helpers de assert, para que los tests
// queden legibles sin una libreria de assertions.
type response struct {
	t      *testing.T
	status int
	body   []byte
}

func (r *response) expectStatus(want int) *response {
	r.t.Helper()
	if r.status != want {
		r.t.Fatalf("status = %d, se esperaba %d; body: %s", r.status, want, r.body)
	}
	return r
}

func (r *response) decode(dst any) *response {
	r.t.Helper()
	if err := json.Unmarshal(r.body, dst); err != nil {
		r.t.Fatalf("no se pudo decodificar la respuesta (%s): %v", r.body, err)
	}
	return r
}

// errorCode extrae el codigo de error estable del body.
func (r *response) errorCode() string {
	r.t.Helper()
	var body struct {
		Error struct {
			Code   string            `json:"code"`
			Fields map[string]string `json:"fields"`
		} `json:"error"`
	}
	r.decode(&body)
	return body.Error.Code
}

type requestOption func(*http.Request)

func withToken(token string) requestOption {
	return func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+token)
	}
}

func withInternalKey(key string) requestOption {
	return func(r *http.Request) {
		r.Header.Set("X-Internal-Api-Key", key)
	}
}

func (h *harness) do(method, path string, body any, opts ...requestOption) *response {
	h.t.Helper()

	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			h.t.Fatalf("no se pudo serializar el body del request: %v", err)
		}
		reader = bytes.NewReader(encoded)
	}

	req, err := http.NewRequest(method, h.server.URL+path, reader)
	if err != nil {
		h.t.Fatalf("no se pudo armar el request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, opt := range opts {
		opt(req)
	}

	resp, err := h.server.Client().Do(req)
	if err != nil {
		h.t.Fatalf("el request fallo: %v", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		h.t.Fatalf("no se pudo leer la respuesta: %v", err)
	}

	return &response{t: h.t, status: resp.StatusCode, body: raw}
}

// testUser es un usuario ya registrado y autenticado, listo para usar.
type testUser struct {
	ID           uuid.UUID
	Username     string
	Email        string
	AccessToken  string
	RefreshToken string
}

type authBody struct {
	User struct {
		ID           uuid.UUID `json:"id"`
		Username     string    `json:"username"`
		Email        string    `json:"email"`
		DisplayName  *string   `json:"display_name"`
		ShareDefault string    `json:"share_default"`
	} `json:"user"`
	Tokens struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
		ExpiresIn    int    `json:"expires_in"`
	} `json:"tokens"`
}

// register crea un usuario nuevo. El username lleva un sufijo aleatorio para
// que los tests no colisionen entre si.
func (h *harness) register(prefix string) testUser {
	h.t.Helper()

	username := fmt.Sprintf("%s%s", prefix, uuid.NewString()[:8])
	email := username + "@test.soundvibe"

	var body authBody
	h.do(http.MethodPost, "/auth/register", map[string]any{
		"username": username,
		"email":    email,
		"password": testPassword,
	}).expectStatus(http.StatusCreated).decode(&body)

	return testUser{
		ID:           body.User.ID,
		Username:     username,
		Email:        email,
		AccessToken:  body.Tokens.AccessToken,
		RefreshToken: body.Tokens.RefreshToken,
	}
}

// befriend deja a dos usuarios como amigos aceptados y devuelve el id de la
// amistad.
func (h *harness) befriend(a, b testUser) uuid.UUID {
	h.t.Helper()

	var created struct {
		ID     uuid.UUID `json:"id"`
		Status string    `json:"status"`
	}
	h.do(http.MethodPost, "/friendships/requests",
		map[string]any{"addressee_id": b.ID},
		withToken(a.AccessToken),
	).expectStatus(http.StatusCreated).decode(&created)

	h.do(http.MethodPost, "/friendships/"+created.ID.String()+"/accept", nil,
		withToken(b.AccessToken),
	).expectStatus(http.StatusOK)

	return created.ID
}

// setShareDefault cambia el share_default del usuario via PATCH /users/me.
func (h *harness) setShareDefault(u testUser, value string) {
	h.t.Helper()
	h.do(http.MethodPatch, "/users/me",
		map[string]any{"share_default": value},
		withToken(u.AccessToken),
	).expectStatus(http.StatusOK)
}

// setException configura una excepcion de compartir para un amigo.
func (h *harness) setException(owner testUser, friendID uuid.UUID, excluded bool) {
	h.t.Helper()
	h.do(http.MethodPut, "/permissions/exceptions/"+friendID.String(),
		map[string]any{"excluded": excluded},
		withToken(owner.AccessToken),
	).expectStatus(http.StatusOK)
}
