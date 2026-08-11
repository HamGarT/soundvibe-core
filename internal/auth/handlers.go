package auth

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/soundvibe/core/internal/httpx"
)

// Handler expone los endpoints de /auth.
type Handler struct {
	svc  *Service
	rate *RateLimiter
	auth func(http.Handler) http.Handler
}

// NewHandler arma el handler de auth. `authMiddleware` protege /auth/logout,
// que si requiere access token valido.
func NewHandler(svc *Service, limiter *RateLimiter, authMiddleware func(http.Handler) http.Handler) *Handler {
	return &Handler{svc: svc, rate: limiter, auth: authMiddleware}
}

// Routes monta las rutas de auth.
func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()

	// Rate limit solo en los endpoints que aceptan credenciales sin auth
	// previa, que son los expuestos a fuerza bruta.
	r.Group(func(r chi.Router) {
		r.Use(h.rate.Middleware)
		r.Post("/register", h.register)
		r.Post("/login", h.login)
	})

	r.Post("/refresh", h.refresh)

	r.Group(func(r chi.Router) {
		r.Use(h.auth)
		r.Post("/logout", h.logout)
	})

	return r
}

// RegisterInternal monta las rutas servicio-a-servicio de auth sobre el router
// de /internal. El middleware de API key lo aplica el router principal.
func (h *Handler) RegisterInternal(r chi.Router) {
	r.Post("/introspect", h.introspect)
}

type IntrospectInput struct {
	AccessToken string `json:"access_token" validate:"required,max=4096"`
}

// introspect resuelve un access token a la identidad del usuario. Lo consume
// soundvibe-media/signaling, que no tiene el secreto de firma.
func (h *Handler) introspect(w http.ResponseWriter, r *http.Request) {
	var in IntrospectInput
	if err := httpx.DecodeAndValidate(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}

	identity, err := h.svc.Introspect(r.Context(), in)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.JSON(w, r, http.StatusOK, identity)
}

type RegisterInput struct {
	Username    string  `json:"username" validate:"required,min=3,max=50,alphanum"`
	Email       string  `json:"email" validate:"required,email,max=255"`
	Password    string  `json:"password" validate:"required,min=10,max=72"`
	DisplayName *string `json:"display_name" validate:"omitempty,max=100"`
}

type LoginInput struct {
	Email    string `json:"email" validate:"required,email,max=255"`
	Password string `json:"password" validate:"required,max=72"`
}

type RefreshInput struct {
	RefreshToken string `json:"refresh_token" validate:"required,max=512"`
}

type LogoutInput struct {
	// Vacio = cerrar todas las sesiones del usuario.
	RefreshToken string `json:"refresh_token" validate:"omitempty,max=512"`
}

type authResponse struct {
	User   UserSummary `json:"user"`
	Tokens TokenPair   `json:"tokens"`
}

func (h *Handler) register(w http.ResponseWriter, r *http.Request) {
	var in RegisterInput
	if err := httpx.DecodeAndValidate(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}

	user, tokens, err := h.svc.Register(r.Context(), in)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.JSON(w, r, http.StatusCreated, authResponse{User: user, Tokens: tokens})
}

func (h *Handler) login(w http.ResponseWriter, r *http.Request) {
	var in LoginInput
	if err := httpx.DecodeAndValidate(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}

	user, tokens, err := h.svc.Login(r.Context(), in)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.JSON(w, r, http.StatusOK, authResponse{User: user, Tokens: tokens})
}

func (h *Handler) refresh(w http.ResponseWriter, r *http.Request) {
	var in RefreshInput
	if err := httpx.DecodeAndValidate(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}

	user, tokens, err := h.svc.Refresh(r.Context(), in)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.JSON(w, r, http.StatusOK, authResponse{User: user, Tokens: tokens})
}

func (h *Handler) logout(w http.ResponseWriter, r *http.Request) {
	userID, err := MustUserID(r.Context())
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}

	var in LogoutInput
	// El body es opcional: sin body se cierran todas las sesiones.
	if r.ContentLength > 0 {
		if err := httpx.DecodeAndValidate(r, &in); err != nil {
			httpx.Fail(w, r, err)
			return
		}
	}

	if err := h.svc.Logout(r.Context(), userID, in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.JSON(w, r, http.StatusNoContent, nil)
}

// isUniqueViolation detecta la violacion de una constraint UNIQUE concreta.
func isUniqueViolation(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	return pgErr.Code == "23505" && pgErr.ConstraintName == constraint
}

// decoyHash es el hash bcrypt de una password aleatoria que nadie conoce. Se
// usa para igualar el costo temporal del login cuando el email no existe, de
// modo que el tiempo de respuesta no revele si hay cuenta con ese email.
//
// Se genera una sola vez y bajo demanda: hashear con costo 12 es caro y no
// tiene sentido pagarlo al arrancar si nunca se falla un login.
var decoyHash = sync.OnceValue(func() string {
	secret := make([]byte, 24)
	if _, err := rand.Read(secret); err != nil {
		// Sin aleatoriedad se cae a un valor fijo: el unico efecto es perder la
		// proteccion de timing, no la correccion del login.
		return "$2a$12$" + strings.Repeat("x", 53)
	}
	hash, err := HashPassword(base64.RawStdEncoding.EncodeToString(secret))
	if err != nil {
		return "$2a$12$" + strings.Repeat("x", 53)
	}
	return hash
})

func decoyPasswordCheck(password string) {
	_ = CheckPassword(decoyHash(), password)
}
