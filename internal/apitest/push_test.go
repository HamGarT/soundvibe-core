package apitest_test

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/soundvibe/core/internal/db/sqlc"
	"github.com/soundvibe/core/internal/push"
)

// Estos tests viven en apitest y no en internal/push a proposito: la BD de test
// se comparte entre paquetes, y `go test ./...` los corre en paralelo. Un
// segundo paquete truncando las tablas mientras este escribe deja fallos
// intermitentes imposibles de leer — se vio pasar, con una foreign key que
// apuntaba a un usuario que otro paquete acababa de borrar.
//
// El armado va por HTTP, como lo haria la app; la unica parte que se llama
// directo es el envio, porque el enviador real es FCM y hace falta uno falso
// para poder mirar a quien le habria mandado.

// fakeSender guarda a que tokens se mando, y puede fingir que alguno esta
// muerto para ejercitar la limpieza.
type fakeSender struct {
	mu   sync.Mutex
	sent []sentNotification
	dead map[string]bool
}

// sentNotification es un envio que el enviador falso vio pasar.
type sentNotification struct {
	Token        string
	Notification push.Notification
}

func newFakeSender(dead ...string) *fakeSender {
	s := &fakeSender{dead: map[string]bool{}}
	for _, token := range dead {
		s.dead[token] = true
	}
	return s
}

func (s *fakeSender) Send(_ context.Context, token string, n push.Notification) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dead[token] {
		return push.ErrTokenGone
	}
	s.sent = append(s.sent, sentNotification{Token: token, Notification: n})
	return nil
}

func (s *fakeSender) markDead(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dead[token] = true
}

func (s *fakeSender) tokens() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.sent))
	for _, sent := range s.sent {
		out = append(out, sent.Token)
	}
	sort.Strings(out)
	return out
}

func (s *fakeSender) notifications() []sentNotification {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]sentNotification(nil), s.sent...)
}

// waitForSends espera a que lleguen `want` envios.
//
// Los avisos que dispara un handler salen en una goroutine —el request de quien
// mando la solicitud no puede esperar a Google— asi que mirar el enviador justo
// despues del HTTP seria una carrera con el fan-out.
func (s *fakeSender) waitForSends(t *testing.T, want int) []sentNotification {
	t.Helper()

	deadline := time.Now().Add(3 * time.Second)
	for {
		got := s.notifications()
		if len(got) >= want {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("se esperaban %d envios y llegaron %d", want, len(got))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// pushService arma un servicio contra la misma BD que el harness.
//
// Se usa para los avisos de "esta escuchando", que en produccion los dispara
// signaling: llamarlos directo los vuelve sincronicos y el test no depende de
// cuando termina el fan-out.
func (h *harness) pushService(sender push.Sender, cooldown time.Duration) *push.Service {
	h.t.Helper()
	return push.NewService(sqlc.New(h.pool), sender, cooldown)
}

// registerDevice da de alta un token por la API, como hace la app al arrancar.
func (h *harness) registerDevice(u testUser, token string) {
	h.t.Helper()
	h.do(http.MethodPost, "/devices",
		map[string]any{"token": token, "platform": "android"},
		withToken(u.AccessToken),
	).expectStatus(http.StatusNoContent)
}

// muteLiveNotices apaga los avisos de un amigo, por la API.
func (h *harness) muteLiveNotices(u testUser, hostID uuid.UUID) {
	h.t.Helper()
	h.do(http.MethodPut, "/notifications/mutes/"+hostID.String(), nil,
		withToken(u.AccessToken),
	).expectStatus(http.StatusNoContent)
}

// TestLiveNoticeRespetaPermisosYSilencios es el test que importa: un aviso no
// puede salir hacia alguien que no tiene permiso de escuchar al host, ni hacia
// alguien que apago los avisos de ese amigo en particular.
func TestLiveNoticeRespetaPermisosYSilencios(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	host := h.register("host")

	// Amigo comun: tiene que recibirlo.
	amigo := h.register("amigo")
	h.befriend(host, amigo)
	h.registerDevice(amigo, "token-amigo")

	// Excluido por el host: no puede escucharlo, asi que tampoco puede
	// enterarse de que empezo.
	excluido := h.register("excluido")
	h.befriend(host, excluido)
	h.setException(host, excluido.ID, true)
	h.registerDevice(excluido, "token-excluido")

	// Puede escucharlo, pero pidio que no le avisen.
	silencioso := h.register("silencioso")
	h.befriend(host, silencioso)
	h.muteLiveNotices(silencioso, host.ID)
	h.registerDevice(silencioso, "token-silencioso")

	// Ni siquiera es amigo.
	desconocido := h.register("desconocido")
	h.registerDevice(desconocido, "token-desconocido")

	sender := newFakeSender()
	svc := h.pushService(sender, 45*time.Minute)

	result, err := svc.NotifyLive(ctx, push.LiveInput{
		HostID: host.ID, Username: host.Username, Title: "So What",
	})
	if err != nil {
		t.Fatalf("NotifyLive: %v", err)
	}
	if !result.Claimed {
		t.Fatal("el primer aviso de un host tiene que pasar el antirrebote")
	}

	got := sender.tokens()
	if len(got) != 1 || got[0] != "token-amigo" {
		t.Errorf("tokens avisados = %v, solo el amigo con permiso y sin silencio deberia recibirlo", got)
	}
}

func TestLiveNoticeNoAvisaDosVecesDentroDelCooldown(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	host := h.register("host")
	amigo := h.register("amigo")
	h.befriend(host, amigo)
	h.registerDevice(amigo, "token-amigo")

	sender := newFakeSender()
	svc := h.pushService(sender, 45*time.Minute)

	if _, err := svc.NotifyLive(ctx, push.LiveInput{HostID: host.ID, Title: "So What"}); err != nil {
		t.Fatalf("primer aviso: %v", err)
	}

	// El caso real: el telefono pierde la red, reconecta y abre otro socket de
	// presencia. Sin el antirrebote, cada tunel del subte serian avisos nuevos
	// para todos sus amigos.
	result, err := svc.NotifyLive(ctx, push.LiveInput{HostID: host.ID, Title: "Blue in Green"})
	if err != nil {
		t.Fatalf("segundo aviso: %v", err)
	}
	if result.Claimed {
		t.Error("el segundo aviso dentro del cooldown no deberia salir")
	}
	if got := sender.tokens(); len(got) != 1 {
		t.Errorf("tokens avisados = %v, se esperaba uno solo", got)
	}
}

func TestLiveNoticeVuelveAAvisarPasadoElCooldown(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	host := h.register("host")
	amigo := h.register("amigo")
	h.befriend(host, amigo)
	h.registerDevice(amigo, "token-amigo")

	sender := newFakeSender()
	// Cooldown de cero: el aviso siguiente ya esta habilitado.
	svc := h.pushService(sender, 0)

	for i := range 2 {
		result, err := svc.NotifyLive(ctx, push.LiveInput{HostID: host.ID, Title: "So What"})
		if err != nil {
			t.Fatalf("aviso %d: %v", i+1, err)
		}
		if !result.Claimed {
			t.Fatalf("aviso %d: sin cooldown los dos tienen que pasar", i+1)
		}
	}
}

func TestLiveNoticeBorraLosTokensMuertos(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	host := h.register("host")
	amigo := h.register("amigo")
	h.befriend(host, amigo)
	// Dos telefonos, uno con la app desinstalada.
	h.registerDevice(amigo, "token-vivo")
	h.registerDevice(amigo, "token-muerto")

	sender := newFakeSender("token-muerto")
	svc := h.pushService(sender, 45*time.Minute)

	result, err := svc.NotifyLive(ctx, push.LiveInput{HostID: host.ID, Title: "So What"})
	if err != nil {
		t.Fatalf("NotifyLive: %v", err)
	}
	if result.Dropped != 1 {
		t.Errorf("descartados = %d, se esperaba 1", result.Dropped)
	}

	remaining, err := sqlc.New(h.pool).ListDeviceTokensForUsers(ctx, []uuid.UUID{amigo.ID})
	if err != nil {
		t.Fatalf("ListDeviceTokensForUsers: %v", err)
	}
	if len(remaining) != 1 || remaining[0].Token != "token-vivo" {
		t.Errorf("tokens restantes = %v, el muerto tenia que borrarse", remaining)
	}
}

func TestRegistrarDispositivoMueveElTokenDeCuenta(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	primero := h.register("primero")
	segundo := h.register("segundo")

	// El mismo telefono, dos personas que se turnan la app. FCM devuelve el
	// mismo token, y la fila tiene que cambiar de duenio en vez de duplicarse:
	// si no, el primero seguiria recibiendo avisos en un telefono que ya no usa.
	h.registerDevice(primero, "token-compartido")
	h.registerDevice(segundo, "token-compartido")

	q := sqlc.New(h.pool)

	delPrimero, err := q.ListDeviceTokensForUsers(ctx, []uuid.UUID{primero.ID})
	if err != nil {
		t.Fatalf("ListDeviceTokensForUsers: %v", err)
	}
	if len(delPrimero) != 0 {
		t.Errorf("el primer usuario conserva %d tokens, se esperaba ninguno", len(delPrimero))
	}

	delSegundo, err := q.ListDeviceTokensForUsers(ctx, []uuid.UUID{segundo.ID})
	if err != nil {
		t.Fatalf("ListDeviceTokensForUsers: %v", err)
	}
	if len(delSegundo) != 1 {
		t.Errorf("el segundo usuario tiene %d tokens, se esperaba 1", len(delSegundo))
	}
}

func TestBajaDeDispositivoNoBorraElDeOtro(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	duenio := h.register("duenio")
	ajeno := h.register("ajeno")
	h.registerDevice(duenio, "token-del-duenio")

	// Conocer un token no puede alcanzar para dar de baja el telefono de otro.
	h.do(http.MethodDelete, "/devices/token-del-duenio", nil,
		withToken(ajeno.AccessToken),
	).expectStatus(http.StatusNoContent)

	remaining, err := sqlc.New(h.pool).ListDeviceTokensForUsers(ctx, []uuid.UUID{duenio.ID})
	if err != nil {
		t.Fatalf("ListDeviceTokensForUsers: %v", err)
	}
	if len(remaining) != 1 {
		t.Error("el token del duenio no deberia haberse borrado")
	}
}

func TestDispositivosYSilenciosNecesitanSesion(t *testing.T) {
	h := newHarness(t)
	otro := h.register("otro")

	// Los tokens de dispositivo son de una cuenta, no del telefono: sin sesion
	// no hay a quien atarlos.
	h.do(http.MethodPost, "/devices",
		map[string]any{"token": "token-sin-sesion", "platform": "android"},
	).expectStatus(http.StatusUnauthorized)

	h.do(http.MethodPut, "/notifications/mutes/"+otro.ID.String(), nil).
		expectStatus(http.StatusUnauthorized)
}

func TestRegistrarDispositivoRechazaPlataformaDesconocida(t *testing.T) {
	h := newHarness(t)
	u := h.register("usuario")

	h.do(http.MethodPost, "/devices",
		map[string]any{"token": "token-x", "platform": "symbian"},
		withToken(u.AccessToken),
	).expectStatus(http.StatusUnprocessableEntity)
}

func TestSilenciarYVolverAActivar(t *testing.T) {
	h := newHarness(t)
	u := h.register("usuario")
	amigo := h.register("amigo")

	h.muteLiveNotices(u, amigo.ID)

	var body struct {
		Mutes []struct {
			HostID   uuid.UUID `json:"host_id"`
			Username string    `json:"username"`
		} `json:"mutes"`
	}
	h.do(http.MethodGet, "/notifications/mutes", nil, withToken(u.AccessToken)).
		expectStatus(http.StatusOK).decode(&body)

	if len(body.Mutes) != 1 || body.Mutes[0].HostID != amigo.ID {
		t.Fatalf("silencios = %+v, se esperaba solo el amigo", body.Mutes)
	}

	// Silenciar dos veces no puede fallar: la app no lleva la cuenta de si ya
	// lo hizo.
	h.muteLiveNotices(u, amigo.ID)

	h.do(http.MethodDelete, "/notifications/mutes/"+amigo.ID.String(), nil,
		withToken(u.AccessToken)).expectStatus(http.StatusNoContent)

	// Y quitar uno que no estaba es un 404, no un borrado silencioso.
	h.do(http.MethodDelete, "/notifications/mutes/"+amigo.ID.String(), nil,
		withToken(u.AccessToken)).expectStatus(http.StatusNotFound)
}

func TestAvisoInternoNecesitaLaApiKey(t *testing.T) {
	h := newHarness(t)
	host := h.register("host")

	// Sin la clave interna: es la ruta que dispara un push a todos los amigos
	// de alguien, y no puede quedar al alcance de un cliente cualquiera.
	h.do(http.MethodPost, "/internal/live-notification",
		map[string]any{"host_id": host.ID, "username": host.Username, "title": "So What"},
	).expectStatus(http.StatusUnauthorized)

	h.do(http.MethodPost, "/internal/live-notification",
		map[string]any{"host_id": host.ID, "username": host.Username, "title": "So What"},
		withInternalKey(testInternalAPIKey),
	).expectStatus(http.StatusAccepted)
}

// --- solicitudes de amistad ------------------------------------------------
//
// Estos si entran enteros por HTTP: el aviso lo dispara el propio handler de
// core, asi que el enviador falso del harness ve lo que saldria de verdad.

func TestSolicitudDeAmistadAvisaAlDestinatario(t *testing.T) {
	h := newHarness(t)

	quienEnvia := h.register("emisor")
	quienRecibe := h.register("receptor")
	h.registerDevice(quienRecibe, "token-receptor")
	// El que envia tambien tiene telefono, para comprobar que no se avisa a si
	// mismo: sabe perfectamente que acaba de mandar la solicitud.
	h.registerDevice(quienEnvia, "token-emisor")

	h.do(http.MethodPost, "/friendships/requests",
		map[string]any{"addressee_id": quienRecibe.ID},
		withToken(quienEnvia.AccessToken),
	).expectStatus(http.StatusCreated)

	sent := h.sender.waitForSends(t, 1)
	if len(sent) != 1 {
		t.Fatalf("envios = %d, se esperaba uno solo", len(sent))
	}
	if sent[0].Token != "token-receptor" {
		t.Errorf("token = %q, el aviso tiene que ir al destinatario", sent[0].Token)
	}

	n := sent[0].Notification
	if n.Data["type"] != "friend_request" {
		t.Errorf("type = %q, la app descarta lo que no reconoce", n.Data["type"])
	}
	if n.Data["from_id"] != quienEnvia.ID.String() {
		t.Errorf("from_id = %q, se esperaba %q", n.Data["from_id"], quienEnvia.ID)
	}
	if n.ChannelID != push.ChannelFriendRequests {
		t.Errorf("canal = %q, las solicitudes van en su propio canal para poder "+
			"apagarlas sin perder los avisos de musica", n.ChannelID)
	}
	if !strings.Contains(n.Body, "@"+quienEnvia.Username) {
		t.Errorf("cuerpo = %q, tiene que nombrar el handle de quien solicita", n.Body)
	}
}

func TestSolicitudRechazadaNoAvisa(t *testing.T) {
	h := newHarness(t)

	quienEnvia := h.register("emisor")
	quienRecibe := h.register("receptor")
	h.registerDevice(quienRecibe, "token-receptor")

	// Una solicitud a si mismo y una a un usuario inexistente: las dos se
	// rechazan antes de guardar nada, y avisar de algo que no ocurrio seria
	// peor que no avisar.
	h.do(http.MethodPost, "/friendships/requests",
		map[string]any{"addressee_id": quienEnvia.ID},
		withToken(quienEnvia.AccessToken),
	).expectStatus(http.StatusBadRequest)

	h.do(http.MethodPost, "/friendships/requests",
		map[string]any{"addressee_id": uuid.New()},
		withToken(quienEnvia.AccessToken),
	).expectStatus(http.StatusNotFound)

	// Y la repetida, que el indice unico corta con un 409.
	h.do(http.MethodPost, "/friendships/requests",
		map[string]any{"addressee_id": quienRecibe.ID},
		withToken(quienEnvia.AccessToken),
	).expectStatus(http.StatusCreated)
	h.sender.waitForSends(t, 1)

	h.do(http.MethodPost, "/friendships/requests",
		map[string]any{"addressee_id": quienRecibe.ID},
		withToken(quienEnvia.AccessToken),
	).expectStatus(http.StatusConflict)

	// Margen para que un segundo aviso indebido tuviera tiempo de salir.
	time.Sleep(200 * time.Millisecond)
	if got := h.sender.tokens(); len(got) != 1 {
		t.Errorf("envios = %v, la solicitud repetida no puede avisar de nuevo", got)
	}
}

func TestSolicitudDeAmistadSinTelefonoNoRompe(t *testing.T) {
	h := newHarness(t)

	quienEnvia := h.register("emisor")
	quienRecibe := h.register("receptor")

	// Nadie registro un dispositivo: la solicitud tiene que guardarse igual.
	// El aviso es un extra, no parte de la operacion.
	h.do(http.MethodPost, "/friendships/requests",
		map[string]any{"addressee_id": quienRecibe.ID},
		withToken(quienEnvia.AccessToken),
	).expectStatus(http.StatusCreated)

	var pending struct {
		Requests []struct {
			UserID uuid.UUID `json:"user_id"`
		} `json:"requests"`
	}
	h.do(http.MethodGet, "/friendships/requests/pending", nil, withToken(quienRecibe.AccessToken)).
		expectStatus(http.StatusOK).decode(&pending)

	if len(pending.Requests) != 1 || pending.Requests[0].UserID != quienEnvia.ID {
		t.Errorf("pendientes = %+v, la solicitud tenia que quedar guardada", pending.Requests)
	}
}

func TestSolicitudDeAmistadBorraElTokenMuerto(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	quienEnvia := h.register("emisor")
	quienRecibe := h.register("receptor")
	h.registerDevice(quienRecibe, "token-desinstalado")
	h.sender.markDead("token-desinstalado")

	h.do(http.MethodPost, "/friendships/requests",
		map[string]any{"addressee_id": quienRecibe.ID},
		withToken(quienEnvia.AccessToken),
	).expectStatus(http.StatusCreated)

	// La limpieza corre en la goroutine del fan-out, asi que se espera a que la
	// fila desaparezca en vez de mirar una sola vez.
	q := sqlc.New(h.pool)
	deadline := time.Now().Add(3 * time.Second)
	for {
		remaining, err := q.ListDeviceTokensForUsers(ctx, []uuid.UUID{quienRecibe.ID})
		if err != nil {
			t.Fatalf("ListDeviceTokensForUsers: %v", err)
		}
		if len(remaining) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("el token muerto sigue ahi: %v", remaining)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
