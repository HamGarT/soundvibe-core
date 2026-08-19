// Package friendships gestiona solicitudes y relaciones de amistad.
//
// Modelo: una fila por par de usuarios. `requester_id` es quien envio la
// solicitud, `addressee_id` quien la recibio, y el estado avanza de 'pending' a
// 'accepted'. Rechazar o eliminar borra la fila, de modo que el par pueda
// volver a intentarlo mas adelante.
package friendships

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/soundvibe/core/internal/db/sqlc"
	"github.com/soundvibe/core/internal/httpx"
	"github.com/soundvibe/core/internal/permissions"
	"github.com/soundvibe/core/internal/revocation"
)

// Estados admitidos por la columna friendships.status.
const (
	StatusPending  = "pending"
	StatusAccepted = "accepted"
	StatusBlocked  = "blocked"
)

// RequestNotifier avisa al destinatario de una solicitud de amistad.
//
// La interfaz se declara aca y no en push por la misma razon que
// revocation.Notifier: este paquete define lo que necesita, y quien lo cumple
// se elige al armar el servidor. Asi friendships no sabe que existe FCM, y push
// no necesita saber que existen las amistades.
//
// No devuelve error a proposito: la solicitud ya se guardo cuando esto se
// llama, y nada de lo que pase con el aviso puede cambiar esa respuesta.
type RequestNotifier interface {
	// FriendRequestSent no debe bloquear: corre dentro del request de quien
	// envio la solicitud.
	FriendRequestSent(requesterID, addresseeID uuid.UUID)
}

type Service struct {
	q        *sqlc.Queries
	revoker  revocation.Notifier
	notifier RequestNotifier
}

func NewService(q *sqlc.Queries, revoker revocation.Notifier, notifier RequestNotifier) *Service {
	return &Service{q: q, revoker: revoker, notifier: notifier}
}

// Friendship es la vista de una relacion tal como se devuelve al cliente.
type Friendship struct {
	ID          uuid.UUID  `json:"id"`
	RequesterID uuid.UUID  `json:"requester_id"`
	AddresseeID uuid.UUID  `json:"addressee_id"`
	Status      string     `json:"status"`
	CreatedAt   time.Time  `json:"created_at"`
	RespondedAt *time.Time `json:"responded_at"`
}

// Friend es un amigo aceptado, con el perfil publico ya resuelto.
type Friend struct {
	FriendshipID uuid.UUID `json:"friendship_id"`
	UserID       uuid.UUID `json:"user_id"`
	Username     string    `json:"username"`
	DisplayName  *string   `json:"display_name"`
	AvatarURL    *string   `json:"avatar_url"`
	FriendsSince time.Time `json:"friends_since"`
	// LastPlayed es lo ultimo que se le escucho, o nil si nunca compartio nada
	// —o si quien pregunta no tiene permiso para verlo.
	LastPlayed *LastPlayed `json:"last_played,omitempty"`
}

// LastPlayed es la ultima cancion que un amigo compartio.
//
// Se omite entero cuando no corresponde mostrarlo, en vez de mandar campos
// vacios: "no hay nada que contar" y "no podes ver esto" se ven igual del lado
// del cliente, que es exactamente lo que tiene que pasar.
type LastPlayed struct {
	Title    string    `json:"title"`
	Artist   string    `json:"artist"`
	Album    string    `json:"album"`
	PlayedAt time.Time `json:"played_at"`
}

// PendingRequest es una solicitud recibida y todavia sin responder.
type PendingRequest struct {
	FriendshipID uuid.UUID `json:"friendship_id"`
	UserID       uuid.UUID `json:"user_id"`
	Username     string    `json:"username"`
	DisplayName  *string   `json:"display_name"`
	AvatarURL    *string   `json:"avatar_url"`
	RequestedAt  time.Time `json:"requested_at"`
}

func toFriendship(f sqlc.Friendship) Friendship {
	return Friendship{
		ID:          f.ID,
		RequesterID: f.RequesterID,
		AddresseeID: f.AddresseeID,
		Status:      f.Status,
		CreatedAt:   f.CreatedAt,
		RespondedAt: f.RespondedAt,
	}
}

// CreateRequestInput es el body de POST /friendships/requests.
type CreateRequestInput struct {
	AddresseeID uuid.UUID `json:"addressee_id" validate:"required"`
}

// SendRequest crea una solicitud de amistad de requester hacia addressee.
func (s *Service) SendRequest(ctx context.Context, requesterID uuid.UUID, in CreateRequestInput) (Friendship, error) {
	if in.AddresseeID == uuid.Nil {
		return Friendship{}, httpx.BadRequest("addressee_id es obligatorio")
	}
	if in.AddresseeID == requesterID {
		return Friendship{}, httpx.BadRequest("no puedes enviarte una solicitud a ti mismo")
	}

	// Se comprueba que el destinatario exista para poder responder 404 en vez
	// de un 500 por violacion de foreign key.
	if _, err := s.q.GetUserByID(ctx, in.AddresseeID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Friendship{}, httpx.ErrNotFound
		}
		return Friendship{}, httpx.ErrInternal.Wrap(err)
	}

	existing, err := s.q.GetFriendshipBetween(ctx, sqlc.GetFriendshipBetweenParams{
		UserA: requesterID,
		UserB: in.AddresseeID,
	})
	switch {
	case err == nil:
		return Friendship{}, conflictForExisting(existing, requesterID)
	case !errors.Is(err, pgx.ErrNoRows):
		return Friendship{}, httpx.ErrInternal.Wrap(err)
	}

	created, err := s.q.CreateFriendRequest(ctx, sqlc.CreateFriendRequestParams{
		RequesterID: requesterID,
		AddresseeID: in.AddresseeID,
	})
	if err != nil {
		// Carrera con otra solicitud simultanea del mismo par: el indice unico
		// sobre el par normalizado la corta y aca se traduce a 409.
		if isUniqueViolation(err) {
			return Friendship{}, httpx.Conflict("ya existe una relacion con ese usuario")
		}
		return Friendship{}, httpx.ErrInternal.Wrap(err)
	}

	// Despues del INSERT y no antes: solo se avisa de una solicitud que
	// realmente quedo guardada.
	s.notifier.FriendRequestSent(requesterID, in.AddresseeID)

	return toFriendship(created), nil
}

// Accept acepta una solicitud pendiente. Solo el destinatario puede aceptar.
func (s *Service) Accept(ctx context.Context, userID, friendshipID uuid.UUID) (Friendship, error) {
	accepted, err := s.q.AcceptFriendRequest(ctx, sqlc.AcceptFriendRequestParams{
		ID:          friendshipID,
		AddresseeID: userID,
	})
	if err == nil {
		return toFriendship(accepted), nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Friendship{}, httpx.ErrInternal.Wrap(err)
	}

	// La query no toco ninguna fila: hay que distinguir "no existe" de "no es
	// tuya" y de "ya no esta pendiente".
	return Friendship{}, s.explainFailedTransition(ctx, userID, friendshipID)
}

// Reject rechaza una solicitud pendiente recibida, o cancela una enviada.
// En ambos casos se borra la fila para que el par pueda reintentar despues.
func (s *Service) Reject(ctx context.Context, userID, friendshipID uuid.UUID) error {
	existing, err := s.q.GetFriendshipByID(ctx, friendshipID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return httpx.ErrNotFound
		}
		return httpx.ErrInternal.Wrap(err)
	}
	if existing.RequesterID != userID && existing.AddresseeID != userID {
		// 404 y no 403: quien no participa de la relacion no deberia poder
		// confirmar ni siquiera que existe.
		return httpx.ErrNotFound
	}
	if existing.Status != StatusPending {
		return httpx.Conflict("esa solicitud ya fue respondida")
	}

	rows, err := s.q.DeleteFriendship(ctx, sqlc.DeleteFriendshipParams{
		ID:     friendshipID,
		UserID: userID,
	})
	if err != nil {
		return httpx.ErrInternal.Wrap(err)
	}
	if rows == 0 {
		return httpx.ErrNotFound
	}
	return nil
}

// Remove elimina una amistad existente. Cualquiera de los dos puede hacerlo.
func (s *Service) Remove(ctx context.Context, userID, friendshipID uuid.UUID) error {
	// Se lee antes de borrar para saber quien era la otra parte: despues del
	// DELETE esa informacion ya no esta, y hace falta para avisar de la
	// revocacion.
	existing, err := s.q.GetFriendshipByID(ctx, friendshipID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return httpx.ErrInternal.Wrap(err)
	}

	rows, err := s.q.DeleteFriendship(ctx, sqlc.DeleteFriendshipParams{
		ID:     friendshipID,
		UserID: userID,
	})
	if err != nil {
		return httpx.ErrInternal.Wrap(err)
	}
	if rows == 0 {
		return httpx.ErrNotFound
	}

	// Romper la amistad quita el permiso en **ambas** direcciones, asi que hay
	// que revisar los dos rooms: cualquiera de los dos podia estar escuchando al
	// otro en este momento.
	if existing.ID != uuid.Nil {
		s.revoker.HostPermissionsChanged(existing.RequesterID, existing.AddresseeID)
	}

	return nil
}

// List devuelve los amigos aceptados del usuario.
func (s *Service) List(ctx context.Context, userID uuid.UUID) ([]Friend, error) {
	rows, err := s.q.ListFriends(ctx, userID)
	if err != nil {
		return nil, httpx.ErrInternal.Wrap(err)
	}

	friends := make([]Friend, 0, len(rows))
	for _, row := range rows {
		friends = append(friends, Friend{
			FriendshipID: row.FriendshipID,
			UserID:       row.UserID,
			Username:     row.Username,
			DisplayName:  row.DisplayName,
			AvatarURL:    row.AvatarUrl,
			FriendsSince: row.FriendsSince,
			LastPlayed:   lastPlayedFor(ctx, row),
		})
	}
	return friends, nil
}

// lastPlayedFor decide si este usuario puede ver lo ultimo que escucho ese
// amigo, y lo arma si corresponde.
//
// Es el mismo permiso que gobierna la escucha en vivo, y tiene que serlo: lo
// que alguien escucho hace una hora no es menos privado que lo que suena ahora,
// y un usuario que se saco de la lista de otro esperaria dejar de ver las dos
// cosas al mismo tiempo.
//
// Ojo con lo que NO se filtra aca: la amistad, porque la query ya solo devuelve
// amistades aceptadas.
func lastPlayedFor(ctx context.Context, row sqlc.ListFriendsRow) *LastPlayed {
	if row.LastPlayedTitle == nil || row.LastPlayedAt == nil {
		return nil
	}

	decision, err := permissions.ApplyShareDefault(row.ShareDefault, row.ExceptionExcluded)
	if err != nil {
		// Un share_default corrupto se falla cerrado, igual que en el permiso
		// de escucha: ante la duda no se muestra.
		slog.ErrorContext(ctx, "no se pudo decidir el permiso de last_played",
			"amigo", row.UserID, "error", err)
		return nil
	}
	if !decision.Allowed {
		return nil
	}

	return &LastPlayed{
		Title:    *row.LastPlayedTitle,
		Artist:   derefOr(row.LastPlayedArtist, ""),
		Album:    derefOr(row.LastPlayedAlbum, ""),
		PlayedAt: *row.LastPlayedAt,
	}
}

func derefOr(value *string, fallback string) string {
	if value == nil {
		return fallback
	}
	return *value
}

// RecordLastPlayed guarda lo que un usuario esta escuchando ahora como su
// ultima cancion.
//
// Lo llama signaling cuando cambia el tema de un host, no en cada latido: un
// tema dura minutos y el latido son quince segundos, asi que escribir por
// latido serian cuatro veces mas escrituras para guardar lo mismo.
//
// Solo llega lo que el usuario compartio: el socket de presencia se abre unicamente
// con SHARE encendido, asi que la musica escuchada con el compartir apagado no
// pasa por aca.
func (s *Service) RecordLastPlayed(ctx context.Context, userID uuid.UUID, in LastPlayedInput) error {
	title := strings.TrimSpace(in.Title)
	if title == "" {
		// Un anuncio sin titulo no tiene nada que guardar, y pisar lo anterior
		// con vacio seria perder el dato bueno que ya estaba.
		return httpx.BadRequest("title es obligatorio")
	}
	if len(title) > maxTrackFieldLength ||
		len(in.Artist) > maxTrackFieldLength ||
		len(in.Album) > maxTrackFieldLength {
		return httpx.BadRequest("los datos de la cancion son demasiado largos")
	}

	err := s.q.UpsertLastPlayed(ctx, sqlc.UpsertLastPlayedParams{
		UserID: userID,
		Title:  title,
		Artist: strings.TrimSpace(in.Artist),
		Album:  strings.TrimSpace(in.Album),
	})
	if err != nil {
		return httpx.ErrInternal.Wrap(err)
	}
	return nil
}

// LastPlayedInput es el body de POST /internal/last-played.
type LastPlayedInput struct {
	UserID uuid.UUID `json:"user_id" validate:"required"`
	Title  string    `json:"title" validate:"required"`
	Artist string    `json:"artist"`
	Album  string    `json:"album"`
}

// maxTrackFieldLength acota los tags que llegan del telefono. Salen de
// archivos locales, donde cualquiera puede escribir lo que quiera.
const maxTrackFieldLength = 512

// PendingReceived devuelve las solicitudes que el usuario recibio y no
// respondio todavia.
func (s *Service) PendingReceived(ctx context.Context, userID uuid.UUID) ([]PendingRequest, error) {
	rows, err := s.q.ListPendingRequestsReceived(ctx, userID)
	if err != nil {
		return nil, httpx.ErrInternal.Wrap(err)
	}

	requests := make([]PendingRequest, 0, len(rows))
	for _, row := range rows {
		requests = append(requests, PendingRequest{
			FriendshipID: row.FriendshipID,
			UserID:       row.UserID,
			Username:     row.Username,
			DisplayName:  row.DisplayName,
			AvatarURL:    row.AvatarUrl,
			RequestedAt:  row.RequestedAt,
		})
	}
	return requests, nil
}

// PendingSent son las solicitudes que este usuario envio y todavia no le
// respondieron.
//
// Existe para poder cancelarlas: sin esta lista, una solicitud mandada a un
// handle mal tipeado —o a quien no se queria— no se puede deshacer desde la
// app, y el par queda bloqueado para siempre porque una segunda solicitud choca
// con el indice unico. Cancelar es POST /{id}/reject, que ya sirve para las dos
// direcciones.
func (s *Service) PendingSent(ctx context.Context, userID uuid.UUID) ([]PendingRequest, error) {
	rows, err := s.q.ListPendingRequestsSent(ctx, userID)
	if err != nil {
		return nil, httpx.ErrInternal.Wrap(err)
	}

	requests := make([]PendingRequest, 0, len(rows))
	for _, row := range rows {
		requests = append(requests, PendingRequest{
			FriendshipID: row.FriendshipID,
			UserID:       row.UserID,
			Username:     row.Username,
			DisplayName:  row.DisplayName,
			AvatarURL:    row.AvatarUrl,
			RequestedAt:  row.RequestedAt,
		})
	}
	return requests, nil
}

// AreFriends indica si dos usuarios tienen una amistad aceptada. Lo usa el
// paquete permissions.
func (s *Service) AreFriends(ctx context.Context, a, b uuid.UUID) (bool, error) {
	ok, err := s.q.AreFriends(ctx, sqlc.AreFriendsParams{UserA: a, UserB: b})
	if err != nil {
		return false, httpx.ErrInternal.Wrap(err)
	}
	return ok, nil
}

func (s *Service) explainFailedTransition(ctx context.Context, userID, friendshipID uuid.UUID) error {
	existing, err := s.q.GetFriendshipByID(ctx, friendshipID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return httpx.ErrNotFound
		}
		return httpx.ErrInternal.Wrap(err)
	}
	switch {
	case existing.AddresseeID != userID && existing.RequesterID != userID:
		return httpx.ErrNotFound
	case existing.RequesterID == userID:
		return httpx.ErrForbidden
	case existing.Status == StatusAccepted:
		return httpx.Conflict("esa solicitud ya fue aceptada")
	default:
		return httpx.Conflict("esa solicitud no esta pendiente")
	}
}

func conflictForExisting(existing sqlc.Friendship, requesterID uuid.UUID) error {
	switch existing.Status {
	case StatusAccepted:
		return httpx.Conflict("ya son amigos")
	case StatusBlocked:
		// Mismo mensaje para ambos lados: revelar quien bloqueo a quien seria
		// filtrar informacion del otro usuario.
		return httpx.Conflict("no se puede enviar una solicitud a ese usuario")
	case StatusPending:
		if existing.RequesterID == requesterID {
			return httpx.Conflict("ya enviaste una solicitud a ese usuario")
		}
		return httpx.Conflict("ese usuario ya te envio una solicitud, aceptala en vez de enviar una nueva")
	default:
		return httpx.Conflict("ya existe una relacion con ese usuario")
	}
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
