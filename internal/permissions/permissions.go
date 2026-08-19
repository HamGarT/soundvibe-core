// Package permissions decide quien puede escuchar la actividad musical de
// quien, y gestiona las excepciones sobre el default de cada usuario.
//
// La decision combina dos cosas: el `share_default` del host y, opcionalmente,
// una excepcion puntual para ese oyente en listening_share_exceptions.
package permissions

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/soundvibe/core/internal/db/sqlc"
	"github.com/soundvibe/core/internal/httpx"
	"github.com/soundvibe/core/internal/revocation"
	"github.com/soundvibe/core/internal/users"
)

type Service struct {
	q       *sqlc.Queries
	revoker revocation.Notifier
}

func NewService(q *sqlc.Queries, revoker revocation.Notifier) *Service {
	return &Service{q: q, revoker: revoker}
}

// Exception es una excepcion al default del usuario, con el perfil del amigo
// ya resuelto para que el cliente no tenga que pedirlo aparte.
type Exception struct {
	FriendID    uuid.UUID `json:"friend_id"`
	Username    string    `json:"username"`
	DisplayName *string   `json:"display_name"`
	// Excluded true excluye al amigo cuando el default es all_friends;
	// false lo incluye cuando el default es selected_only.
	Excluded  bool      `json:"excluded"`
	CreatedAt time.Time `json:"created_at"`
}

// Decision es el resultado de evaluar un permiso de escucha.
type Decision struct {
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason"`
}

// HostDecision es la decision para un host puntual dentro de una consulta en
// lote. Decision va embebida, asi que en JSON sale plano:
// {"host_id": ..., "allowed": ..., "reason": ...}.
type HostDecision struct {
	HostID uuid.UUID `json:"host_id"`
	Decision
}

// MaxBatchHosts acota el tamano de una consulta en lote. La pantalla de amigos
// cruza la lista de amigos con los hosts activos, que es un conjunto chico; un
// limite generoso alcanza y evita que un cliente pida evaluar miles de ids.
const MaxBatchHosts = 200

// Motivos posibles de una decision. Son estables: el servicio de signaling
// puede loguearlos o mostrarlos.
const (
	ReasonNotFriends         = "not_friends"
	ReasonSharingDisabled    = "sharing_disabled"
	ReasonExplicitlyExcluded = "explicitly_excluded"
	ReasonExplicitlyIncluded = "explicitly_included"
	ReasonNotSelected        = "not_selected"
	ReasonDefaultAllFriends  = "default_all_friends"
	ReasonSelf               = "self"
)

// ListExceptions devuelve las excepciones configuradas por el usuario.
func (s *Service) ListExceptions(ctx context.Context, userID uuid.UUID) ([]Exception, error) {
	rows, err := s.q.ListShareExceptions(ctx, userID)
	if err != nil {
		return nil, httpx.ErrInternal.Wrap(err)
	}

	exceptions := make([]Exception, 0, len(rows))
	for _, row := range rows {
		exceptions = append(exceptions, Exception{
			FriendID:    row.FriendID,
			Username:    row.Username,
			DisplayName: row.DisplayName,
			Excluded:    row.Excluded,
			CreatedAt:   row.CreatedAt,
		})
	}
	return exceptions, nil
}

// SetExceptionInput es el body de PUT /permissions/exceptions/{friend_id}.
type SetExceptionInput struct {
	Excluded *bool `json:"excluded" validate:"required"`
}

// SetException crea o actualiza la excepcion para un amigo.
func (s *Service) SetException(ctx context.Context, userID, friendID uuid.UUID, in SetExceptionInput) (Exception, error) {
	if in.Excluded == nil {
		return Exception{}, httpx.BadRequest("excluded es obligatorio")
	}
	if friendID == userID {
		return Exception{}, httpx.BadRequest("no puedes configurar una excepcion sobre ti mismo")
	}

	// Solo tiene sentido configurar excepciones sobre amigos aceptados: sin
	// amistad el permiso se deniega de todos modos, y aceptar la excepcion
	// dejaria configuracion muerta en la tabla.
	areFriends, err := s.q.AreFriends(ctx, sqlc.AreFriendsParams{UserA: userID, UserB: friendID})
	if err != nil {
		return Exception{}, httpx.ErrInternal.Wrap(err)
	}
	if !areFriends {
		return Exception{}, httpx.BadRequest("solo puedes configurar excepciones para amigos aceptados")
	}

	stored, err := s.q.UpsertShareException(ctx, sqlc.UpsertShareExceptionParams{
		UserID:   userID,
		FriendID: friendID,
		Excluded: *in.Excluded,
	})
	if err != nil {
		return Exception{}, httpx.ErrInternal.Wrap(err)
	}

	friend, err := s.q.GetUserByID(ctx, friendID)
	if err != nil {
		return Exception{}, httpx.ErrInternal.Wrap(err)
	}

	// La excepcion puede haber excluido a alguien que esta escuchando ahora
	// mismo. Se avisa siempre, incluso al incluir: signaling revalida a todos los
	// presentes y decide, asi que aca no hace falta razonar sobre el caso.
	s.revoker.HostPermissionsChanged(userID)

	return Exception{
		FriendID:    stored.FriendID,
		Username:    friend.Username,
		DisplayName: friend.DisplayName,
		Excluded:    stored.Excluded,
		CreatedAt:   stored.CreatedAt,
	}, nil
}

// DeleteException quita la excepcion, con lo que el amigo vuelve a regirse por
// el share_default del usuario.
func (s *Service) DeleteException(ctx context.Context, userID, friendID uuid.UUID) error {
	rows, err := s.q.DeleteShareException(ctx, sqlc.DeleteShareExceptionParams{
		UserID:   userID,
		FriendID: friendID,
	})
	if err != nil {
		return httpx.ErrInternal.Wrap(err)
	}
	if rows == 0 {
		return httpx.ErrNotFound
	}

	// Quitar una excepcion tambien puede quitar permiso: si el default es
	// selected_only, el amigo que estaba incluido deja de estarlo.
	s.revoker.HostPermissionsChanged(userID)

	return nil
}

// CanListen resuelve si `listener` puede escuchar la actividad de `host`.
//
// Orden de evaluacion (definido en el plan del proyecto):
//  1. Sin amistad aceptada -> denegar.
//  2. share_default del host = nobody        -> denegar siempre.
//  3. share_default del host = all_friends   -> permitir salvo excepcion excluded=true.
//  4. share_default del host = selected_only -> permitir solo si hay excepcion excluded=false.
func (s *Service) CanListen(ctx context.Context, hostID, listenerID uuid.UUID) (Decision, error) {
	// Escucharse a si mismo siempre se permite: es el propio dueno de la
	// actividad, por ejemplo al reconectar desde otro dispositivo.
	if hostID == listenerID {
		return Decision{Allowed: true, Reason: ReasonSelf}, nil
	}

	areFriends, err := s.q.AreFriends(ctx, sqlc.AreFriendsParams{UserA: hostID, UserB: listenerID})
	if err != nil {
		return Decision{}, httpx.ErrInternal.Wrap(err)
	}
	if !areFriends {
		return Decision{Allowed: false, Reason: ReasonNotFriends}, nil
	}

	host, err := s.q.GetUserByID(ctx, hostID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Decision{}, httpx.ErrNotFound
		}
		return Decision{}, httpx.ErrInternal.Wrap(err)
	}

	if host.ShareDefault == users.ShareNobody {
		return Decision{Allowed: false, Reason: ReasonSharingDisabled}, nil
	}

	exception, err := s.q.GetShareException(ctx, sqlc.GetShareExceptionParams{
		UserID:   hostID,
		FriendID: listenerID,
	})
	var excluded *bool
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			return Decision{}, httpx.ErrInternal.Wrap(err)
		}
	} else {
		excluded = &exception.Excluded
	}

	return ApplyShareDefault(host.ShareDefault, excluded)
}

// ApplyShareDefault es la parte de la decision que depende solo del
// share_default del host y de la excepcion para ese oyente (nil si no hay).
// Asume que la amistad ya fue verificada.
//
// Vive aparte porque la comparten CanListen, CanListenBatch y el paquete push,
// que resuelve a quien avisarle que un amigo empezo a compartir: si cada camino
// reimplementara las reglas podrian divergir, y la peor forma de divergir es un
// aviso que sale hacia alguien que justamente dijo que no.
func ApplyShareDefault(shareDefault string, excluded *bool) (Decision, error) {
	switch shareDefault {
	case users.ShareNobody:
		return Decision{Allowed: false, Reason: ReasonSharingDisabled}, nil

	case users.ShareAllFriends:
		if excluded != nil && *excluded {
			return Decision{Allowed: false, Reason: ReasonExplicitlyExcluded}, nil
		}
		return Decision{Allowed: true, Reason: ReasonDefaultAllFriends}, nil

	case users.ShareSelectedOnly:
		if excluded != nil && !*excluded {
			return Decision{Allowed: true, Reason: ReasonExplicitlyIncluded}, nil
		}
		return Decision{Allowed: false, Reason: ReasonNotSelected}, nil

	default:
		// La constraint CHECK de la tabla impide llegar aca; si pasara, se
		// falla cerrado en vez de permitir por defecto.
		return Decision{}, httpx.ErrInternal.Wrap(
			errors.New("share_default desconocido: " + shareDefault))
	}
}

// BatchInput es el body de POST /internal/listening-permissions.
//
// Va por POST y no por query string porque la lista de hosts puede ser larga:
// 200 UUIDs son ~7 KB, mas de lo que conviene meter en una URL.
type BatchInput struct {
	Listener uuid.UUID `json:"listener" validate:"required"`
	// Hosts vacio es valido y devuelve una lista vacia: le ahorra a quien llama
	// tener que ramificar cuando no hay ningun host activo.
	Hosts []uuid.UUID `json:"hosts"`
}

// CanListenBatch resuelve de una vez si `listener` puede escuchar a cada uno de
// `hosts`. Aplica exactamente las mismas reglas que CanListen, pero con una sola
// consulta a la BD en vez de tres por host.
//
// Lo consume la pantalla de amigos via soundvibe-media/signaling, que se
// refresca seguido: pedir permiso host por host serian N llamadas HTTP y 3N
// queries cada vez.
//
// El resultado conserva el orden de llegada de `hosts`, deduplicado. Un host
// que no existe se responde como not_friends, sin revelar si la cuenta existe.
func (s *Service) CanListenBatch(ctx context.Context, listenerID uuid.UUID, hostIDs []uuid.UUID) ([]HostDecision, error) {
	if len(hostIDs) > MaxBatchHosts {
		return nil, httpx.BadRequest(fmt.Sprintf(
			"no se pueden consultar mas de %d hosts por llamada", MaxBatchHosts))
	}

	unique := make([]uuid.UUID, 0, len(hostIDs))
	seen := make(map[uuid.UUID]struct{}, len(hostIDs))
	for _, hostID := range hostIDs {
		if _, dup := seen[hostID]; dup {
			continue
		}
		seen[hostID] = struct{}{}
		unique = append(unique, hostID)
	}
	if len(unique) == 0 {
		return []HostDecision{}, nil
	}

	rows, err := s.q.BatchListeningInputs(ctx, sqlc.BatchListeningInputsParams{
		ListenerID: listenerID,
		HostIds:    unique,
	})
	if err != nil {
		return nil, httpx.ErrInternal.Wrap(err)
	}

	byHost := make(map[uuid.UUID]sqlc.BatchListeningInputsRow, len(rows))
	for _, row := range rows {
		byHost[row.HostID] = row
	}

	decisions := make([]HostDecision, 0, len(unique))
	for _, hostID := range unique {
		decision, err := s.decideFromRow(hostID, listenerID, byHost)
		if err != nil {
			return nil, err
		}
		decisions = append(decisions, HostDecision{HostID: hostID, Decision: decision})
	}
	return decisions, nil
}

func (s *Service) decideFromRow(
	hostID, listenerID uuid.UUID,
	byHost map[uuid.UUID]sqlc.BatchListeningInputsRow,
) (Decision, error) {
	// Mismo criterio que CanListen: la propia actividad siempre se permite.
	if hostID == listenerID {
		return Decision{Allowed: true, Reason: ReasonSelf}, nil
	}

	// Sin fila el host no existe, y un usuario inexistente no es amigo de nadie.
	row, ok := byHost[hostID]
	if !ok || !row.AreFriends {
		return Decision{Allowed: false, Reason: ReasonNotFriends}, nil
	}

	return ApplyShareDefault(row.ShareDefault, row.ExceptionExcluded)
}
