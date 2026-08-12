// Package permissions decide quien puede escuchar la actividad musical de
// quien, y gestiona las excepciones sobre el default de cada usuario.
//
// La decision combina dos cosas: el `share_default` del host y, opcionalmente,
// una excepcion puntual para ese oyente en listening_share_exceptions.
package permissions

import (
	"context"
	"errors"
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
	hasException := true
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			return Decision{}, httpx.ErrInternal.Wrap(err)
		}
		hasException = false
	}

	switch host.ShareDefault {
	case users.ShareAllFriends:
		if hasException && exception.Excluded {
			return Decision{Allowed: false, Reason: ReasonExplicitlyExcluded}, nil
		}
		return Decision{Allowed: true, Reason: ReasonDefaultAllFriends}, nil

	case users.ShareSelectedOnly:
		if hasException && !exception.Excluded {
			return Decision{Allowed: true, Reason: ReasonExplicitlyIncluded}, nil
		}
		return Decision{Allowed: false, Reason: ReasonNotSelected}, nil

	default:
		// La constraint CHECK de la tabla impide llegar aca; si pasara, se
		// falla cerrado en vez de permitir por defecto.
		return Decision{}, httpx.ErrInternal.Wrap(
			errors.New("share_default desconocido: " + host.ShareDefault))
	}
}
