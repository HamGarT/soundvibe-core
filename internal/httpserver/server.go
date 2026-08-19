// Package httpserver arma el router, los middlewares comunes y el health check.
package httpserver

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/soundvibe/core/internal/auth"
	"github.com/soundvibe/core/internal/config"
	"github.com/soundvibe/core/internal/db/sqlc"
	"github.com/soundvibe/core/internal/friendships"
	"github.com/soundvibe/core/internal/httpx"
	"github.com/soundvibe/core/internal/permissions"
	"github.com/soundvibe/core/internal/push"
	"github.com/soundvibe/core/internal/revocation"
	"github.com/soundvibe/core/internal/users"
)

// New arma el handler HTTP completo del servicio.
func New(cfg config.Config, pool *pgxpool.Pool) http.Handler {
	return NewWithPushSender(cfg, pool, newPushSender(cfg))
}

// NewWithPushSender es New con el enviador de avisos elegido desde afuera.
//
// Existe para los tests: el enviador real habla con Google, y sin poder
// cambiarlo la unica forma de probar a quien se le avisa seria mirar el log.
// La produccion entra siempre por New.
func NewWithPushSender(cfg config.Config, pool *pgxpool.Pool, sender push.Sender) http.Handler {
	q := sqlc.New(pool)
	tokens := auth.NewTokenManager(cfg.JWT)
	authMiddleware := tokens.Middleware

	// Sin SIGNALING_INTERNAL_URL la revocacion en vivo queda deshabilitada: el
	// permiso se sigue validando al entrar al room, pero a quien ya esta adentro
	// no se lo echa.
	var revoker revocation.Notifier = revocation.Disabled{}
	if cfg.SignalingInternalURL != "" {
		revoker = revocation.New(cfg.SignalingInternalURL, cfg.InternalAPIKey)
	} else {
		slog.Warn("SIGNALING_INTERNAL_URL sin configurar: la revocacion en vivo queda " +
			"deshabilitada, un oyente que pierde el permiso sigue escuchando hasta que se va")
	}

	authHandler := auth.NewHandler(
		auth.NewService(q, tokens),
		auth.NewRateLimiter(cfg.AuthRateLimitPerMinute, cfg.AuthRateLimitBurst),
		authMiddleware,
	)
	pushService := push.NewService(q, sender, cfg.LiveNoticeCooldown)

	usersHandler := users.NewHandler(users.NewService(q, revoker), authMiddleware)
	friendshipsHandler := friendships.NewHandler(
		friendships.NewService(q, revoker, pushService), authMiddleware)
	permissionsHandler := permissions.NewHandler(permissions.NewService(q, revoker), authMiddleware)
	pushHandler := push.NewHandler(pushService, authMiddleware)

	r := chi.NewRouter()

	r.Use(middleware.RequestID)
	// RealIP confia en X-Forwarded-For / X-Real-IP. Es correcto detras del
	// reverse proxy del VPS; si el contenedor quedara expuesto directo a
	// internet habria que sacarlo, porque el cliente podria falsear su IP y
	// esquivar el rate limit.
	r.Use(middleware.RealIP)
	r.Use(requestLogger)
	r.Use(middleware.Recoverer)
	r.Use(middleware.Timeout(15 * time.Second))

	if len(cfg.CORSAllowedOrigins) > 0 {
		// La app movil (Kotlin Multiplatform) no necesita CORS; esto es para un
		// eventual panel web admin.
		r.Use(cors.Handler(cors.Options{
			AllowedOrigins:   cfg.CORSAllowedOrigins,
			AllowedMethods:   []string{http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodDelete, http.MethodOptions},
			AllowedHeaders:   []string{"Accept", "Authorization", "Content-Type"},
			AllowCredentials: false,
			MaxAge:           300,
		}))
	}

	r.Get("/health", healthHandler(pool))

	r.Mount("/auth", authHandler.Routes())
	r.Mount("/users", usersHandler.Routes())
	r.Mount("/friendships", friendshipsHandler.Routes())
	r.Mount("/permissions", permissionsHandler.Routes())
	r.Mount("/devices", pushHandler.DeviceRoutes())
	r.Mount("/notifications", pushHandler.NotificationRoutes())

	// Rutas servicio-a-servicio: las consume soundvibe-media/signaling con la
	// API key compartida, nunca un cliente final con JWT.
	r.Route("/internal", func(r chi.Router) {
		r.Use(auth.InternalAPIKeyMiddleware(cfg.InternalAPIKey))
		authHandler.RegisterInternal(r)
		permissionsHandler.RegisterInternal(r)
		friendshipsHandler.RegisterInternal(r)
		pushHandler.RegisterInternal(r)
	})

	r.NotFound(func(w http.ResponseWriter, r *http.Request) {
		httpx.Fail(w, r, httpx.ErrNotFound)
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
		httpx.Fail(w, r, httpx.NewError(http.StatusMethodNotAllowed,
			"method_not_allowed", "metodo no permitido en esta ruta"))
	})

	return r
}

// newPushSender arma el enviador de avisos, o el que no hace nada si no hay
// credenciales.
//
// Mismo criterio que la revocacion en vivo: la mitad social degrada sola en vez
// de impedir que el servicio arranque. Unas credenciales presentes pero
// invalidas si son un error de despliegue, y ahi se avisa fuerte — pero
// tampoco tumban el servicio, porque el resto de la API (login, amigos,
// permisos) no tiene nada que ver con esto.
func newPushSender(cfg config.Config) push.Sender {
	if len(cfg.FCMCredentials) == 0 {
		slog.Warn("FCM_CREDENTIALS_FILE / FCM_CREDENTIALS_JSON sin configurar: los avisos push " +
			"quedan deshabilitados, nadie se entera cuando un amigo empieza a compartir")
		return push.Disabled{}
	}

	sender, err := push.NewFCM(cfg.FCMCredentials)
	if err != nil {
		slog.Error("credenciales de FCM invalidas: los avisos push quedan deshabilitados",
			"error", err)
		return push.Disabled{}
	}
	sender.LogStartup()
	return sender
}

type healthResponse struct {
	Status   string `json:"status"`
	Database string `json:"database"`
}

// healthHandler no requiere auth: lo usa el healthcheck de Docker y el
// monitoreo. Solo revela si la BD responde, nada mas.
func healthHandler(pool *pgxpool.Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()

		if err := pool.Ping(ctx); err != nil {
			httpx.JSON(w, r, http.StatusServiceUnavailable,
				healthResponse{Status: "degraded", Database: "unreachable"})
			return
		}
		httpx.JSON(w, r, http.StatusOK, healthResponse{Status: "ok", Database: "ok"})
	}
}
