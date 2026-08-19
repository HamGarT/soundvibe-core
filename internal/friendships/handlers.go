package friendships

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/soundvibe/core/internal/auth"
	"github.com/soundvibe/core/internal/httpx"
)

// Handler expone los endpoints de /friendships. Todas sus rutas requieren auth.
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

	r.Get("/", h.list)
	r.Post("/requests", h.sendRequest)
	r.Get("/requests/pending", h.pendingReceived)
	r.Get("/requests/sent", h.pendingSent)
	r.Post("/{id}/accept", h.accept)
	r.Post("/{id}/reject", h.reject)
	r.Delete("/{id}", h.remove)

	return r
}

func (h *Handler) sendRequest(w http.ResponseWriter, r *http.Request) {
	userID, err := auth.MustUserID(r.Context())
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}

	var in CreateRequestInput
	if err := httpx.DecodeAndValidate(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}

	friendship, err := h.svc.SendRequest(r.Context(), userID, in)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.JSON(w, r, http.StatusCreated, friendship)
}

// RegisterInternal monta las rutas servicio-a-servicio. El middleware de API
// key lo aplica el router principal.
func (h *Handler) RegisterInternal(r chi.Router) {
	r.Post("/last-played", h.recordLastPlayed)
}

// recordLastPlayed lo llama signaling cuando un host cambia de tema.
//
// El user_id viene en el body y no de un token de usuario porque quien llama es
// el otro servicio: ya resolvio la identidad del host al abrir el socket de
// presencia, y pedirle que reenvie el access token del usuario solo para esto
// seria hacer circular una credencial de mas.
func (h *Handler) recordLastPlayed(w http.ResponseWriter, r *http.Request) {
	var in LastPlayedInput
	if err := httpx.DecodeAndValidate(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}

	if err := h.svc.RecordLastPlayed(r.Context(), in.UserID, in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.JSON(w, r, http.StatusNoContent, nil)
}

// pendingSent lista las solicitudes que el usuario envio y siguen sin
// responder. Se cancelan con la misma ruta que las rechaza.
func (h *Handler) pendingSent(w http.ResponseWriter, r *http.Request) {
	userID, err := auth.MustUserID(r.Context())
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}

	requests, err := h.svc.PendingSent(r.Context(), userID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.JSON(w, r, http.StatusOK, map[string]any{"requests": requests})
}

func (h *Handler) accept(w http.ResponseWriter, r *http.Request) {
	userID, friendshipID, err := userAndFriendshipID(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}

	friendship, err := h.svc.Accept(r.Context(), userID, friendshipID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.JSON(w, r, http.StatusOK, friendship)
}

func (h *Handler) reject(w http.ResponseWriter, r *http.Request) {
	userID, friendshipID, err := userAndFriendshipID(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}

	if err := h.svc.Reject(r.Context(), userID, friendshipID); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.JSON(w, r, http.StatusNoContent, nil)
}

func (h *Handler) remove(w http.ResponseWriter, r *http.Request) {
	userID, friendshipID, err := userAndFriendshipID(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}

	if err := h.svc.Remove(r.Context(), userID, friendshipID); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.JSON(w, r, http.StatusNoContent, nil)
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	userID, err := auth.MustUserID(r.Context())
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}

	friends, err := h.svc.List(r.Context(), userID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.JSON(w, r, http.StatusOK, map[string]any{"friends": friends})
}

func (h *Handler) pendingReceived(w http.ResponseWriter, r *http.Request) {
	userID, err := auth.MustUserID(r.Context())
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}

	requests, err := h.svc.PendingReceived(r.Context(), userID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.JSON(w, r, http.StatusOK, map[string]any{"requests": requests})
}

func userAndFriendshipID(r *http.Request) (uuid.UUID, uuid.UUID, error) {
	userID, err := auth.MustUserID(r.Context())
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	friendshipID, err := httpx.UUIDParam(chi.URLParam(r, "id"), "id")
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	return userID, friendshipID, nil
}
