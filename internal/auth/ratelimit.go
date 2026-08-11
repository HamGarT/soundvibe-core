package auth

import (
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/soundvibe/core/internal/httpx"
)

// RateLimiter limita requests por IP con un token bucket en memoria.
//
// En memoria es suficiente para el volumen actual del proyecto y para un solo
// contenedor de API; si algun dia se corren varias replicas detras de un LB
// habra que mover esto a Redis, porque cada replica cuenta por separado.
type RateLimiter struct {
	limit rate.Limit
	burst int
	ttl   time.Duration

	mu      sync.Mutex
	buckets map[string]*bucket
}

type bucket struct {
	limiter  *rate.Limiter
	lastSeen time.Time
}

// NewRateLimiter permite `perMinute` requests por minuto por IP, con `burst`
// requests consecutivas antes de empezar a frenar.
func NewRateLimiter(perMinute, burst int) *RateLimiter {
	return &RateLimiter{
		limit:   rate.Every(time.Minute / time.Duration(perMinute)),
		burst:   burst,
		ttl:     15 * time.Minute,
		buckets: make(map[string]*bucket),
	}
}

// Middleware rechaza con 429 cuando la IP se pasa del limite.
func (rl *RateLimiter) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !rl.allow(clientIP(r)) {
			retryAfter := int(time.Minute.Seconds())
			w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
			httpx.Fail(w, r, httpx.NewError(http.StatusTooManyRequests, "rate_limited",
				"demasiados intentos, intenta de nuevo en un momento"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (rl *RateLimiter) allow(key string) bool {
	now := time.Now()

	rl.mu.Lock()
	defer rl.mu.Unlock()

	b, ok := rl.buckets[key]
	if !ok {
		b = &bucket{limiter: rate.NewLimiter(rl.limit, rl.burst)}
		rl.buckets[key] = b
	}
	b.lastSeen = now

	// Barrido perezoso: sin esto el mapa crece sin techo con cada IP nueva,
	// que es un vector de memoria facil de abusar.
	if len(rl.buckets) > 1 {
		for k, entry := range rl.buckets {
			if now.Sub(entry.lastSeen) > rl.ttl {
				delete(rl.buckets, k)
			}
		}
	}

	return b.limiter.AllowN(now, 1)
}

// clientIP toma la IP del socket. No se confia en X-Forwarded-For salvo que un
// proxy de confianza la haya seteado; en este despliegue el contenedor recibe
// trafico directo o via un reverse proxy propio, asi que RealIP se configura en
// el router (chi middleware.RealIP) cuando corresponde.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
