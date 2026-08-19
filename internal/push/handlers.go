package push

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/soundvibe/core/internal/auth"
	"github.com/soundvibe/core/internal/httpx"
)

// Handler expone /devices y /notifications (usuario final) y
// /internal/live-notification (servicio a servicio).
type Handler struct {
	svc  *Service
	auth func(http.Handler) http.Handler
}

func NewHandler(svc *Service, authMiddleware func(http.Handler) http.Handler) *Handler {
	return &Handler{svc: svc, auth: authMiddleware}
}

// DeviceRoutes son las rutas de alta y baja de dispositivos.
func (h *Handler) DeviceRoutes() chi.Router {
	r := chi.NewRouter()
	r.Use(h.auth)

	r.Post("/", h.registerDevice)
	// El token va en el path y no en el body porque un DELETE con body es
	// legal pero lo mastican mal varios proxies e implementaciones de cliente.
	r.Delete("/{token}", h.unregisterDevice)

	return r
}

// NotificationRoutes son las preferencias de aviso del usuario.
func (h *Handler) NotificationRoutes() chi.Router {
	r := chi.NewRouter()
	r.Use(h.auth)

	r.Get("/mutes", h.listMutes)
	r.Put("/mutes/{host_id}", h.setMute)
	r.Delete("/mutes/{host_id}", h.deleteMute)

	return r
}

// RegisterInternal monta la ruta que llama signaling cuando alguien se pone a
// compartir. El middleware de API key lo aplica el router principal.
func (h *Handler) RegisterInternal(r chi.Router) {
	r.Post("/live-notification", h.liveNotification)
}

func (h *Handler) registerDevice(w http.ResponseWriter, r *http.Request) {
	userID, err := auth.MustUserID(r.Context())
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}

	var in RegisterInput
	if err := httpx.DecodeAndValidate(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}

	if err := h.svc.RegisterDevice(r.Context(), userID, in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.JSON(w, r, http.StatusNoContent, nil)
}

func (h *Handler) unregisterDevice(w http.ResponseWriter, r *http.Request) {
	userID, err := auth.MustUserID(r.Context())
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}

	token := strings.TrimSpace(chi.URLParam(r, "token"))
	if token == "" {
		httpx.Fail(w, r, httpx.BadRequest("falta el token"))
		return
	}

	if err := h.svc.UnregisterDevice(r.Context(), userID, token); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.JSON(w, r, http.StatusNoContent, nil)
}

func (h *Handler) listMutes(w http.ResponseWriter, r *http.Request) {
	userID, err := auth.MustUserID(r.Context())
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}

	mutes, err := h.svc.ListMutes(r.Context(), userID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.JSON(w, r, http.StatusOK, map[string]any{"mutes": mutes})
}

func (h *Handler) setMute(w http.ResponseWriter, r *http.Request) {
	userID, hostID, err := h.userAndHost(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}

	if err := h.svc.SetMute(r.Context(), userID, hostID); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.JSON(w, r, http.StatusNoContent, nil)
}

func (h *Handler) deleteMute(w http.ResponseWriter, r *http.Request) {
	userID, hostID, err := h.userAndHost(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}

	if err := h.svc.DeleteMute(r.Context(), userID, hostID); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.JSON(w, r, http.StatusNoContent, nil)
}

// userAndHost resuelve los dos ids que necesitan las dos rutas de silencio: el
// del usuario autenticado y el del amigo que nombra el path.
func (h *Handler) userAndHost(r *http.Request) (uuid.UUID, uuid.UUID, error) {
	userID, err := auth.MustUserID(r.Context())
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	hostID, err := httpx.UUIDParam(chi.URLParam(r, "host_id"), "host_id")
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	return userID, hostID, nil
}

// liveNotification acepta el aviso de que un host arranco y responde en el
// acto.
//
// 202 y no 200 a proposito: cuando esta respuesta sale, todavia no se sabe si
// se le va a mandar algo a alguien — el antirrebote, los permisos y el envio
// corren despues. Del otro lado hay un handler de WebSocket que no puede
// esperar a FCM para dejar que el telefono anuncie su primera cancion.
func (h *Handler) liveNotification(w http.ResponseWriter, r *http.Request) {
	var in LiveInput
	if err := httpx.DecodeAndValidate(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}

	h.svc.Dispatch(in)
	httpx.JSON(w, r, http.StatusAccepted, map[string]any{"accepted": true})
}
