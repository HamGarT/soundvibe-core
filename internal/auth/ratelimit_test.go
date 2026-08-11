package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRateLimiterBlocksAfterBurst(t *testing.T) {
	limiter := NewRateLimiter(60, 3)
	handler := limiter.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	call := func(remoteAddr string) int {
		req := httptest.NewRequest(http.MethodPost, "/auth/login", nil)
		req.RemoteAddr = remoteAddr
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}

	for i := range 3 {
		if code := call("203.0.113.5:1234"); code != http.StatusOK {
			t.Fatalf("request %d: status = %d, se esperaba 200 dentro del burst", i+1, code)
		}
	}

	if code := call("203.0.113.5:1234"); code != http.StatusTooManyRequests {
		t.Errorf("status = %d, se esperaba 429 al pasarse del burst", code)
	}

	// El limite es por IP: otra IP no queda afectada por la primera.
	if code := call("198.51.100.9:4321"); code != http.StatusOK {
		t.Errorf("status = %d, otra IP deberia poder pasar", code)
	}
}

func TestRateLimiterIgnoresPort(t *testing.T) {
	// Cada request TCP llega con un puerto de origen distinto; si el limitador
	// tomara el puerto como parte de la clave no limitaria nada.
	limiter := NewRateLimiter(60, 1)
	handler := limiter.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	statuses := make([]int, 0, 2)
	for _, port := range []string{"1111", "2222"} {
		req := httptest.NewRequest(http.MethodPost, "/auth/login", nil)
		req.RemoteAddr = "203.0.113.7:" + port
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		statuses = append(statuses, rec.Code)
	}

	if statuses[0] != http.StatusOK || statuses[1] != http.StatusTooManyRequests {
		t.Errorf("statuses = %v, se esperaba [200 429]", statuses)
	}
}

func TestRateLimitedResponseHasRetryAfter(t *testing.T) {
	limiter := NewRateLimiter(60, 1)
	handler := limiter.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	var rec *httptest.ResponseRecorder
	for range 2 {
		req := httptest.NewRequest(http.MethodPost, "/auth/login", nil)
		req.RemoteAddr = "203.0.113.8:1234"
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
	}

	if got := rec.Header().Get("Retry-After"); got == "" {
		t.Error("una respuesta 429 deberia traer el header Retry-After")
	}
}
