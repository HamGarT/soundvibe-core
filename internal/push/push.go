// Package push avisa a los amigos de alguien que se puso a compartir su musica,
// y guarda lo necesario para poder hacerlo: los tokens de cada dispositivo y a
// quien no quiere que le avisen.
//
// El aviso lo dispara soundvibe-media/signaling, que es el unico que sabe
// cuando un telefono abre su socket de presencia. Pero el envio vive aca porque
// aca estan las tres cosas que hacen falta para decidirlo: quienes son amigos,
// que permitio el host y en que dispositivos esta cada uno. Signaling solo
// avisa que paso algo; core decide si eso le importa a alguien.
package push

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/soundvibe/core/internal/db/sqlc"
	"github.com/soundvibe/core/internal/httpx"
	"github.com/soundvibe/core/internal/permissions"
)

// maxTokenLength acota lo que se acepta como token de registro. Los de FCM
// rondan los 160-200 caracteres; el limite deja aire de sobra y evita que
// alguien use la tabla como almacenamiento.
const maxTokenLength = 4096

// sendConcurrency son los envios en paralelo por aviso.
//
// FCM HTTP v1 no tiene envio en lote — el endpoint /batch quedo deprecado — asi
// que un aviso son N requests. Ocho a la vez vacian una lista de amigos normal
// en una sola vuelta sin abrir cien conexiones a Google por un usuario.
const sendConcurrency = 8

// fanoutTimeout acota el fan-out completo de un aviso. Corre en segundo plano,
// pero no se lo deja colgado: un host que reconecta va a generar otro.
const fanoutTimeout = 30 * time.Second

// Plataformas aceptadas al registrar un dispositivo. Las valida el CHECK de la
// tabla tambien; aca se rechazan antes para dar un error de campo decente.
const (
	PlatformAndroid = "android"
	PlatformIOS     = "ios"
)

type Service struct {
	q        *sqlc.Queries
	sender   Sender
	cooldown time.Duration
}

func NewService(q *sqlc.Queries, sender Sender, cooldown time.Duration) *Service {
	return &Service{q: q, sender: sender, cooldown: cooldown}
}

// RegisterInput es el body de POST /devices.
type RegisterInput struct {
	Token    string `json:"token" validate:"required"`
	Platform string `json:"platform" validate:"required,oneof=android ios"`
}

// RegisterDevice ata un token de FCM a este usuario.
//
// Es idempotente: la app lo llama en cada arranque y cada vez que FCM rota el
// token, porque no tiene forma barata de saber si el servidor ya lo tiene.
func (s *Service) RegisterDevice(ctx context.Context, userID uuid.UUID, in RegisterInput) error {
	token := strings.TrimSpace(in.Token)
	if token == "" {
		return httpx.BadRequest("token es obligatorio")
	}
	if len(token) > maxTokenLength {
		return httpx.BadRequest("el token es demasiado largo")
	}

	if _, err := s.q.UpsertDeviceToken(ctx, sqlc.UpsertDeviceTokenParams{
		Token:    token,
		UserID:   userID,
		Platform: in.Platform,
	}); err != nil {
		return httpx.ErrInternal.Wrap(err)
	}
	return nil
}

// UnregisterDevice borra el token, que es lo que corre la app al cerrar sesion.
//
// Un token que sobrevive al logout es el peor error posible de esta funcion: el
// telefono seguiria recibiendo avisos de los amigos del duenio anterior.
func (s *Service) UnregisterDevice(ctx context.Context, userID uuid.UUID, token string) error {
	rows, err := s.q.DeleteDeviceToken(ctx, sqlc.DeleteDeviceTokenParams{
		Token:  strings.TrimSpace(token),
		UserID: userID,
	})
	if err != nil {
		return httpx.ErrInternal.Wrap(err)
	}
	if rows == 0 {
		// No es un 404: la app borra el token al cerrar sesion sin saber si
		// alguna vez llego a registrarlo, y "no estaba" es el mismo resultado
		// que queria.
		slog.DebugContext(ctx, "baja de un token que no estaba", "user", userID)
	}
	return nil
}

// Mute es un amigo cuyos avisos de "empezo a compartir" este usuario apago.
type Mute struct {
	HostID      uuid.UUID `json:"host_id"`
	Username    string    `json:"username"`
	DisplayName *string   `json:"display_name"`
	CreatedAt   time.Time `json:"created_at"`
}

func (s *Service) ListMutes(ctx context.Context, userID uuid.UUID) ([]Mute, error) {
	rows, err := s.q.ListLiveMutes(ctx, userID)
	if err != nil {
		return nil, httpx.ErrInternal.Wrap(err)
	}
	mutes := make([]Mute, 0, len(rows))
	for _, row := range rows {
		mutes = append(mutes, Mute{
			HostID:      row.HostID,
			Username:    row.Username,
			DisplayName: row.DisplayName,
			CreatedAt:   row.CreatedAt,
		})
	}
	return mutes, nil
}

// SetMute apaga los avisos de un amigo.
//
// No se exige amistad, a diferencia de las excepciones de permiso: silenciar a
// alguien con quien la amistad se rompio y se rehizo tiene que seguir valiendo,
// y una fila de mas no le hace mal a nadie.
func (s *Service) SetMute(ctx context.Context, userID, hostID uuid.UUID) error {
	if userID == hostID {
		return httpx.BadRequest("no puedes silenciarte a ti mismo")
	}
	if err := s.q.UpsertLiveMute(ctx, sqlc.UpsertLiveMuteParams{
		UserID: userID,
		HostID: hostID,
	}); err != nil {
		return httpx.ErrInternal.Wrap(err)
	}
	return nil
}

func (s *Service) DeleteMute(ctx context.Context, userID, hostID uuid.UUID) error {
	rows, err := s.q.DeleteLiveMute(ctx, sqlc.DeleteLiveMuteParams{
		UserID: userID,
		HostID: hostID,
	})
	if err != nil {
		return httpx.ErrInternal.Wrap(err)
	}
	if rows == 0 {
		return httpx.ErrNotFound
	}
	return nil
}

// LiveInput es el body de POST /internal/live-notification, que manda signaling
// cuando un host abre su presencia y anuncia la primera cancion.
type LiveInput struct {
	HostID   uuid.UUID `json:"host_id" validate:"required"`
	Username string    `json:"username"`
	Title    string    `json:"title"`
	Artist   string    `json:"artist"`
}

// Result cuenta que se hizo con un aviso. Se usa para el log; nadie lo espera
// del otro lado del HTTP.
type Result struct {
	Claimed    bool
	Recipients int
	Devices    int
	Sent       int
	Dropped    int
}

// Dispatch corre NotifyLive en segundo plano y responde en el acto.
//
// El fan-out son N requests a Google, y del otro lado del HTTP hay un handler
// de WebSocket de signaling con un telefono esperando para anunciar su primera
// cancion. Nada de eso puede quedar detras de la latencia de FCM.
//
// Contexto propio y no el del request, por lo mismo que en revocation: el
// request termina en cuanto se acepto el aviso, y su contexto muere ahi.
func (s *Service) Dispatch(in LiveInput) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), fanoutTimeout)
		defer cancel()

		result, err := s.NotifyLive(ctx, in)
		if err != nil {
			slog.Error("no se pudo avisar que un host esta en vivo",
				"host", in.HostID, "error", err)
			return
		}
		if !result.Claimed {
			slog.Debug("aviso omitido, todavia en el periodo de espera", "host", in.HostID)
			return
		}
		slog.Info("aviso de host en vivo enviado",
			"host", in.HostID, "destinatarios", result.Recipients,
			"dispositivos", result.Devices, "enviados", result.Sent,
			"tokens_muertos", result.Dropped)
	}()
}

// NotifyLive resuelve a quien le importa que este host empezo y le manda el
// aviso a cada uno de sus dispositivos.
//
// El orden importa: primero el antirrebote, despues los permisos, despues los
// tokens. Cobrar el antirrebote antes de mirar la audiencia hace que un host sin
// un solo amigo tampoco pueda usar reconexiones para golpear la base de datos.
func (s *Service) NotifyLive(ctx context.Context, in LiveInput) (Result, error) {
	var result Result

	claimed, err := s.claim(ctx, in.HostID)
	if err != nil {
		return result, err
	}
	if !claimed {
		return result, nil
	}
	result.Claimed = true

	audience, err := s.audience(ctx, in.HostID)
	if err != nil {
		return result, err
	}
	result.Recipients = len(audience)
	if len(audience) == 0 {
		return result, nil
	}

	devices, err := s.q.ListDeviceTokensForUsers(ctx, audience)
	if err != nil {
		return result, httpx.ErrInternal.Wrap(err)
	}
	result.Devices = len(devices)
	if len(devices) == 0 {
		return result, nil
	}

	notification := buildNotification(in)
	sent, dead := s.send(ctx, devices, notification)
	result.Sent = sent
	result.Dropped = len(dead)

	if len(dead) > 0 {
		// Con su propio contexto: si el fan-out se paso de tiempo, la limpieza
		// sigue siendo correcta y es lo unico que evita reintentar por siempre
		// contra telefonos donde la app ya no esta.
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.q.DeleteDeviceTokensByToken(cleanupCtx, dead); err != nil {
			slog.ErrorContext(ctx, "no se pudieron borrar los tokens muertos", "error", err)
		}
	}

	return result, nil
}

// claim consulta el antirrebote. Devuelve false si ya se aviso hace poco.
func (s *Service) claim(ctx context.Context, hostID uuid.UUID) (bool, error) {
	_, err := s.q.ClaimLiveNotice(ctx, sqlc.ClaimLiveNoticeParams{
		HostID:          hostID,
		CooldownSeconds: int32(s.cooldown / time.Second),
	})
	if err != nil {
		// Sin filas devueltas el ON CONFLICT no actualizo nada, que es
		// exactamente el caso "ya se aviso hace poco".
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, httpx.ErrInternal.Wrap(err)
	}
	return true, nil
}

// audience son los amigos del host que pueden escucharlo y no lo silenciaron.
func (s *Service) audience(ctx context.Context, hostID uuid.UUID) ([]uuid.UUID, error) {
	rows, err := s.q.HostAudienceInputs(ctx, hostID)
	if err != nil {
		return nil, httpx.ErrInternal.Wrap(err)
	}

	allowed := make([]uuid.UUID, 0, len(rows))
	for _, row := range rows {
		if row.Muted {
			continue
		}
		decision, err := permissions.ApplyShareDefault(row.ShareDefault, row.ExceptionExcluded)
		if err != nil {
			// Un share_default corrupto no puede terminar en un aviso: se
			// registra y se saltea a esa persona, igual que hace el permiso.
			slog.ErrorContext(ctx, "no se pudo decidir el permiso para un aviso",
				"host", hostID, "amigo", row.FriendID, "error", err)
			continue
		}
		if decision.Allowed {
			allowed = append(allowed, row.FriendID)
		}
	}
	return allowed, nil
}

// send manda el aviso a cada dispositivo y devuelve cuantos salieron y que
// tokens hay que borrar.
func (s *Service) send(ctx context.Context, devices []sqlc.ListDeviceTokensForUsersRow, n Notification) (int, []string) {
	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		sent int
		dead []string
	)

	slots := make(chan struct{}, sendConcurrency)
	for _, device := range devices {
		wg.Add(1)
		slots <- struct{}{}
		go func(token string) {
			defer wg.Done()
			defer func() { <-slots }()

			err := s.sender.Send(ctx, token, n)

			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				sent++
			case errors.Is(err, ErrTokenGone):
				dead = append(dead, token)
			default:
				// Un fallo puntual no cancela el resto: los otros amigos no
				// tienen la culpa de que un token diera error.
				slog.WarnContext(ctx, "no se pudo enviar un aviso", "error", err)
			}
		}(device.Token)
	}
	wg.Wait()

	return sent, dead
}

// buildNotification arma el texto que se ve en la barra.
//
// El texto sale del servidor y no del telefono porque la notificacion tiene que
// mostrarse igual con la app cerrada, y ahi no hay codigo propio corriendo que
// pueda armarla. La app recibe ademas los datos crudos en `data`, que es lo que
// le permite abrir la pantalla correcta cuando la tocan.
func buildNotification(in LiveInput) Notification {
	who := strings.TrimSpace(in.Username)
	if who == "" {
		who = "A friend"
	}

	body := strings.TrimSpace(in.Title)
	if artist := strings.TrimSpace(in.Artist); artist != "" && body != "" {
		body += " — " + artist
	}
	if body == "" {
		body = "Tap to tune in"
	}

	return Notification{
		Title: who + " is playing",
		Body:  body,
		Data: map[string]string{
			"type":     "friend_live",
			"host_id":  in.HostID.String(),
			"username": in.Username,
			"title":    in.Title,
			"artist":   in.Artist,
		},
		// Una clave por host: dos avisos del mismo amigo se reemplazan en vez de
		// apilarse. Si alguien pone tres canciones seguidas, su amigo termina
		// con una sola linea en la barra y no con tres.
		CollapseKey: "friend_live:" + in.HostID.String(),
		ChannelID:   ChannelFriendsLive,
	}
}

// FriendRequestSent avisa a `addresseeID` que `requesterID` lo quiere agregar.
//
// Dispara y sigue, como revocation: la solicitud ya quedo guardada y es lo que
// importa. Si el aviso no sale, el otro lo va a ver igual al abrir Amigos —
// perder la notificacion no puede hacer fallar el request de quien la envio.
func (s *Service) FriendRequestSent(requesterID, addresseeID uuid.UUID) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), fanoutTimeout)
		defer cancel()

		result, err := s.NotifyFriendRequest(ctx, requesterID, addresseeID)
		if err != nil {
			slog.Error("no se pudo avisar de una solicitud de amistad",
				"de", requesterID, "para", addresseeID, "error", err)
			return
		}
		slog.Info("aviso de solicitud de amistad enviado",
			"de", requesterID, "para", addresseeID,
			"dispositivos", result.Devices, "enviados", result.Sent,
			"tokens_muertos", result.Dropped)
	}()
}

// NotifyFriendRequest le manda a los dispositivos de `addresseeID` el aviso de
// que tiene una solicitud nueva.
//
// Sin antirrebote, a diferencia de los avisos de "esta escuchando": una
// solicitud es un acto deliberado de una persona y no algo que se repita solo
// al reconectar, y el indice unico sobre el par ya impide mandar dos veces la
// misma. Queda abierto el caso de quien cancela y vuelve a solicitar en bucle
// para molestar; hoy no hay bloqueo de usuarios donde apoyarlo.
//
// Tampoco se consultan los silencios: son por host y para los avisos de musica.
// Silenciar lo que alguien escucha no dice nada sobre querer enterarse de que
// una persona nueva quiere agregarte.
func (s *Service) NotifyFriendRequest(ctx context.Context, requesterID, addresseeID uuid.UUID) (Result, error) {
	var result Result

	requester, err := s.q.GetUserByID(ctx, requesterID)
	if err != nil {
		return result, httpx.ErrInternal.Wrap(err)
	}

	devices, err := s.q.ListDeviceTokensForUsers(ctx, []uuid.UUID{addresseeID})
	if err != nil {
		return result, httpx.ErrInternal.Wrap(err)
	}
	result.Recipients = 1
	result.Devices = len(devices)
	if len(devices) == 0 {
		return result, nil
	}

	name := requester.Username
	if requester.DisplayName != nil && strings.TrimSpace(*requester.DisplayName) != "" {
		name = strings.TrimSpace(*requester.DisplayName)
	}

	notification := Notification{
		Title: "New friend request",
		// El @ y no el nombre a secas: el handle es lo unico que identifica sin
		// ambiguedad, y es lo que hay que reconocer para aceptar a alguien.
		Body: name + " (@" + requester.Username + ") wants to be friends",
		Data: map[string]string{
			"type":     "friend_request",
			"from_id":  requesterID.String(),
			"username": requester.Username,
		},
		// Por remitente: dos solicitudes distintas son dos avisos, pero un
		// reintento del mismo no apila una segunda linea.
		CollapseKey: "friend_request:" + requesterID.String(),
		ChannelID:   ChannelFriendRequests,
	}

	sent, dead := s.send(ctx, devices, notification)
	result.Sent = sent
	result.Dropped = len(dead)

	if len(dead) > 0 {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.q.DeleteDeviceTokensByToken(cleanupCtx, dead); err != nil {
			slog.ErrorContext(ctx, "no se pudieron borrar los tokens muertos", "error", err)
		}
	}

	return result, nil
}
