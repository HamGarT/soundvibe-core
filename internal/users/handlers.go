package users

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/soundvibe/core/internal/auth"
	"github.com/soundvibe/core/internal/httpx"
)

// Handler expone los endpoints de /users. Todas sus rutas requieren auth.
type Handler struct {
	svc  *Service
	auth func(http.Handler) http.Handler
}

func NewHandler(svc *Service, authMiddleware func(http.Handler) http.Handler) *Handler {
	return &Handler{svc: svc, auth: authMiddleware}
}

func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()
	r.Use(h.auth)

	r.Get("/me", h.me)
	r.Patch("/me", h.updateMe)
	r.Get("/{username}", h.byUsername)

	return r
}

func (h *Handler) me(w http.ResponseWriter, r *http.Request) {
	userID, err := auth.MustUserID(r.Context())
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}

	profile, err := h.svc.Me(r.Context(), userID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.JSON(w, r, http.StatusOK, profile)
}

func (h *Handler) updateMe(w http.ResponseWriter, r *http.Request) {
	userID, err := auth.MustUserID(r.Context())
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}

	var in UpdateInput
	if err := httpx.DecodeAndValidate(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}

	profile, err := h.svc.Update(r.Context(), userID, in)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.JSON(w, r, http.StatusOK, profile)
}

func (h *Handler) byUsername(w http.ResponseWriter, r *http.Request) {
	username := chi.URLParam(r, "username")
	if username == "" {
		httpx.Fail(w, r, httpx.BadRequest("falta el username"))
		return
	}

	profile, err := h.svc.ByUsername(r.Context(), username)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.JSON(w, r, http.StatusOK, profile)
}
