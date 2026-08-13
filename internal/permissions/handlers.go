package permissions

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/soundvibe/core/internal/auth"
	"github.com/soundvibe/core/internal/httpx"
)

// Handler expone /permissions (usuario final) y /internal/listening-permission
// (servicio a servicio).
type Handler struct {
	svc  *Service
	auth func(http.Handler) http.Handler
}

func NewHandler(svc *Service, authMiddleware func(http.Handler) http.Handler) *Handler {
	return &Handler{svc: svc, auth: authMiddleware}
}

// Routes son las rutas de usuario final, protegidas con JWT.
func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()
	r.Use(h.auth)

	r.Get("/exceptions", h.listExceptions)
	r.Put("/exceptions/{friend_id}", h.setException)
	r.Delete("/exceptions/{friend_id}", h.deleteException)

	return r
}

// RegisterInternal monta las rutas servicio-a-servicio sobre el router de
// /internal. El middleware de API key lo aplica el router principal.
func (h *Handler) RegisterInternal(r chi.Router) {
	r.Get("/listening-permission", h.listeningPermission)
	r.Post("/listening-permissions", h.listeningPermissionsBatch)
}

func (h *Handler) listExceptions(w http.ResponseWriter, r *http.Request) {
	userID, err := auth.MustUserID(r.Context())
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}

	exceptions, err := h.svc.ListExceptions(r.Context(), userID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.JSON(w, r, http.StatusOK, map[string]any{"exceptions": exceptions})
}

func (h *Handler) setException(w http.ResponseWriter, r *http.Request) {
	userID, err := auth.MustUserID(r.Context())
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	friendID, err := httpx.UUIDParam(chi.URLParam(r, "friend_id"), "friend_id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}

	var in SetExceptionInput
	if err := httpx.DecodeAndValidate(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}

	exception, err := h.svc.SetException(r.Context(), userID, friendID, in)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.JSON(w, r, http.StatusOK, exception)
}

func (h *Handler) deleteException(w http.ResponseWriter, r *http.Request) {
	userID, err := auth.MustUserID(r.Context())
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	friendID, err := httpx.UUIDParam(chi.URLParam(r, "friend_id"), "friend_id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}

	if err := h.svc.DeleteException(r.Context(), userID, friendID); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.JSON(w, r, http.StatusNoContent, nil)
}

// listeningPermission responde 200 si el oyente puede escuchar al host, 403 si
// no. Lo consume soundvibe-media/signaling antes de dejar entrar a un room.
//
// El cuerpo lleva el motivo en ambos casos para poder depurar del otro lado sin
// tener que replicar la logica.
func (h *Handler) listeningPermission(w http.ResponseWriter, r *http.Request) {
	hostID, err := httpx.UUIDParam(r.URL.Query().Get("host"), "host")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	listenerID, err := httpx.UUIDParam(r.URL.Query().Get("listener"), "listener")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}

	decision, err := h.svc.CanListen(r.Context(), hostID, listenerID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}

	status := http.StatusOK
	if !decision.Allowed {
		status = http.StatusForbidden
	}
	httpx.JSON(w, r, status, decision)
}

// listeningPermissionsBatch responde la decision para varios hosts a la vez. Lo
// consume la pantalla de amigos (via signaling), que necesita saber de quienes
// puede mostrar actividad antes de pintar la lista.
//
// A diferencia del endpoint individual, siempre responde 200: el resultado es
// una mezcla de permitidos y denegados, asi que el status no puede representar
// la decision. Cada elemento lleva la suya.
func (h *Handler) listeningPermissionsBatch(w http.ResponseWriter, r *http.Request) {
	var in BatchInput
	if err := httpx.DecodeAndValidate(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}

	decisions, err := h.svc.CanListenBatch(r.Context(), in.Listener, in.Hosts)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.JSON(w, r, http.StatusOK, map[string]any{
		"listener": in.Listener,
		"results":  decisions,
	})
}
