package push

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// FCM habla el HTTP v1 de Firebase Cloud Messaging directo, sin el SDK oficial.
//
// El SDK de Firebase para Go arrastra la mitad de google-api-go-client y
// grpc para lo que aca son dos requests: firmar un JWT con la clave de la
// cuenta de servicio y hacer un POST por dispositivo. El envio en lote, que
// seria el motivo real para usar el SDK, no existe mas — /batch quedo deprecado
// y el propio SDK manda de a uno por dentro.
//
// Lo que si hay que respetar es lo que el SDK hace bien: cachear el access
// token en vez de firmar uno por mensaje, y distinguir un token muerto de un
// error transitorio.
type FCM struct {
	projectID   string
	clientEmail string
	privateKey  *rsa.PrivateKey
	tokenURI    string
	http        *http.Client

	mu          sync.Mutex
	accessToken string
	expiresAt   time.Time
}

// sendTimeout acota cada envio. Son requests chicos contra Google; si uno
// tarda mas que esto, el aviso ya perdio sentido igual.
const sendTimeout = 10 * time.Second

// tokenSkew es cuanto antes del vencimiento se renueva el access token, para no
// mandar con uno que expira en el camino.
const tokenSkew = 60 * time.Second

// messageTTL es cuanto vale el aviso si el telefono esta apagado o sin red.
//
// Media hora y no el default de cuatro semanas: "esta escuchando algo ahora" no
// es cierto mas alla de un rato, y una notificacion que llega maniana invitando
// a sintonizar algo que termino hace horas es peor que ninguna.
const messageTTL = "1800s"

// Canales de Android. Tienen que coincidir con los que crea la app: si no
// coinciden, Android 8+ descarta la notificacion en silencio.
//
// Dos y no uno porque son dos cosas distintas de apagar. Quien no quiere que le
// avisen cada vez que un amigo pone musica igual quiere enterarse de que
// alguien lo agrego, y con un solo canal esa eleccion no existe.
const (
	ChannelFriendsLive    = "friends_live"
	ChannelFriendRequests = "friend_requests"
)

// serviceAccount es lo que interesa del JSON que descarga la consola de
// Firebase. El archivo trae mas campos; se ignoran.
type serviceAccount struct {
	Type        string `json:"type"`
	ProjectID   string `json:"project_id"`
	PrivateKey  string `json:"private_key"`
	ClientEmail string `json:"client_email"`
	TokenURI    string `json:"token_uri"`
}

// NewFCM arma el sender a partir del JSON de la cuenta de servicio.
//
// Falla al arrancar y no al primer envio: unas credenciales mal montadas tienen
// que verse en el log de arranque, no descubrirse la primera vez que alguien
// comparte musica.
func NewFCM(credentials []byte) (*FCM, error) {
	var account serviceAccount
	if err := json.Unmarshal(credentials, &account); err != nil {
		return nil, fmt.Errorf("las credenciales de FCM no son JSON valido: %w", err)
	}
	if account.ClientEmail == "" || account.PrivateKey == "" || account.ProjectID == "" {
		return nil, errors.New("las credenciales de FCM no tienen project_id, client_email o private_key: " +
			"tiene que ser el JSON de una cuenta de servicio, no el google-services.json de la app")
	}

	key, err := parsePrivateKey(account.PrivateKey)
	if err != nil {
		return nil, err
	}

	tokenURI := account.TokenURI
	if tokenURI == "" {
		tokenURI = "https://oauth2.googleapis.com/token"
	}

	return &FCM{
		projectID:   account.ProjectID,
		clientEmail: account.ClientEmail,
		privateKey:  key,
		tokenURI:    tokenURI,
		http:        &http.Client{Timeout: sendTimeout},
	}, nil
}

// ProjectID es el proyecto de Firebase al que se le va a mandar. Se loguea al
// arrancar: es la forma barata de detectar que se monto la credencial del
// proyecto equivocado.
func (f *FCM) ProjectID() string { return f.projectID }

func parsePrivateKey(pemKey string) (*rsa.PrivateKey, error) {
	// El JSON trae los saltos de linea escapados; json.Unmarshal ya los
	// desescapo. Lo que puede pasar es que la credencial venga de una variable
	// de entorno donde se perdieron, y ahi pem.Decode falla sin explicar nada.
	block, _ := pem.Decode([]byte(pemKey))
	if block == nil {
		return nil, errors.New("la private_key de FCM no es PEM valido " +
			"(revisar que los saltos de linea no se hayan perdido al pasarla por env)")
	}

	if key, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		rsaKey, ok := key.(*rsa.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("la private_key de FCM es %T y se esperaba RSA", key)
		}
		return rsaKey, nil
	}

	// Las cuentas de servicio de Google emiten PKCS#8, pero una clave rotada a
	// mano puede venir en PKCS#1.
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("no se pudo leer la private_key de FCM: %w", err)
	}
	return key, nil
}

// fcmMessage es el body de messages:send. Los nombres son los de la API, que
// usa snake_case en JSON aunque el proto sea camelCase.
type fcmMessage struct {
	Message struct {
		Token        string            `json:"token"`
		Notification fcmNotification   `json:"notification"`
		Data         map[string]string `json:"data,omitempty"`
		Android      fcmAndroidConfig  `json:"android"`
	} `json:"message"`
}

type fcmNotification struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

type fcmAndroidConfig struct {
	// Priority alta porque el aviso solo vale mientras el amigo sigue
	// escuchando: en normal, un telefono en Doze puede guardarlo hasta la
	// proxima ventana de mantenimiento y entregarlo cuando ya dejo de ser cierto.
	// El antirrebote de live_notices es lo que impide que esto se vuelva ruido.
	Priority     string             `json:"priority"`
	TTL          string             `json:"ttl"`
	CollapseKey  string             `json:"collapse_key,omitempty"`
	Notification fcmAndroidNotifica `json:"notification"`
}

type fcmAndroidNotifica struct {
	ChannelID string `json:"channel_id"`
	Tag       string `json:"tag,omitempty"`
	Sound     string `json:"sound,omitempty"`
}

// fcmError es la forma del error de la API. Interesa `status` y el errorCode de
// los detalles, que es el unico lugar donde FCM dice "este token no existe".
type fcmError struct {
	Error struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
		Details []struct {
			Type      string `json:"@type"`
			ErrorCode string `json:"errorCode"`
		} `json:"details"`
	} `json:"error"`
}

// Send manda un aviso a un token.
func (f *FCM) Send(ctx context.Context, token string, n Notification) error {
	accessToken, err := f.token(ctx)
	if err != nil {
		return err
	}

	var msg fcmMessage
	msg.Message.Token = token
	msg.Message.Notification = fcmNotification{Title: n.Title, Body: n.Body}
	msg.Message.Data = n.Data
	msg.Message.Android = fcmAndroidConfig{
		Priority:    "high",
		TTL:         messageTTL,
		CollapseKey: n.CollapseKey,
		Notification: fcmAndroidNotifica{
			ChannelID: channelOrDefault(n.ChannelID),
			// El tag hace que un aviso nuevo del mismo host reemplace al
			// anterior en la barra, igual que collapse_key hace en el camino.
			Tag:   n.CollapseKey,
			Sound: "default",
		},
	}

	body, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("no se pudo serializar el mensaje: %w", err)
	}

	endpoint := "https://fcm.googleapis.com/v1/projects/" + url.PathEscape(f.projectID) + "/messages:send"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")

	resp, err := f.http.Do(req)
	if err != nil {
		return fmt.Errorf("no se pudo llamar a FCM: %w", err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode == http.StatusOK {
		return nil
	}
	return f.classify(resp)
}

// channelOrDefault evita mandar un channel_id vacio, que en Android se
// resuelve al canal por defecto del manifest y termina en el lugar equivocado.
func channelOrDefault(channel string) string {
	if channel == "" {
		return ChannelFriendsLive
	}
	return channel
}

// classify traduce el error de FCM a algo que el servicio pueda accionar.
func (f *FCM) classify(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))

	var apiErr fcmError
	_ = json.Unmarshal(raw, &apiErr)

	errorCode := ""
	for _, detail := range apiErr.Error.Details {
		if detail.ErrorCode != "" {
			errorCode = detail.ErrorCode
			break
		}
	}

	// UNREGISTERED y NOT_FOUND son los dos unicos que significan "ese
	// dispositivo ya no esta". Deliberadamente NO se incluye INVALID_ARGUMENT:
	// tambien lo devuelve un payload mal armado, y tratarlo como token muerto
	// vaciaria la tabla entera por un bug de serializacion.
	if errorCode == "UNREGISTERED" || apiErr.Error.Status == "NOT_FOUND" {
		return ErrTokenGone
	}

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		// El access token cacheado ya no sirve, o la cuenta de servicio no
		// tiene el rol de Firebase Messaging API Admin. Se descarta el cache
		// para que el proximo envio pida uno nuevo.
		f.mu.Lock()
		f.accessToken = ""
		f.mu.Unlock()
	}

	message := apiErr.Error.Message
	if message == "" {
		message = strings.TrimSpace(string(raw))
	}
	return fmt.Errorf("FCM respondio %d (%s %s): %s",
		resp.StatusCode, apiErr.Error.Status, errorCode, message)
}

// token devuelve un access token OAuth valido, reusando el cacheado.
//
// Vale una hora, y firmar uno por mensaje seria una operacion RSA y un round
// trip a Google por cada amigo de cada host.
func (f *FCM) token(ctx context.Context) (string, error) {
	f.mu.Lock()
	if f.accessToken != "" && time.Now().Before(f.expiresAt.Add(-tokenSkew)) {
		defer f.mu.Unlock()
		return f.accessToken, nil
	}
	f.mu.Unlock()

	accessToken, expiresIn, err := f.exchange(ctx)
	if err != nil {
		return "", err
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	f.accessToken = accessToken
	f.expiresAt = time.Now().Add(time.Duration(expiresIn) * time.Second)
	return accessToken, nil
}

// exchange firma el JWT de la cuenta de servicio y lo canjea por un access
// token. Es el flujo de dos patas de OAuth (RFC 7523).
func (f *FCM) exchange(ctx context.Context) (string, int, error) {
	assertion, err := f.assertion()
	if err != nil {
		return "", 0, err
	}

	form := url.Values{}
	form.Set("grant_type", "urn:ietf:params:oauth:grant-type:jwt-bearer")
	form.Set("assertion", assertion)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.tokenURI,
		strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := f.http.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("no se pudo pedir el access token de FCM: %w", err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		_ = resp.Body.Close()
	}()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode != http.StatusOK {
		return "", 0, fmt.Errorf("google rechazo la cuenta de servicio (%d): %s",
			resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	var payload struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return "", 0, fmt.Errorf("respuesta de token ilegible: %w", err)
	}
	if payload.AccessToken == "" {
		return "", 0, errors.New("google devolvio un access token vacio")
	}
	if payload.ExpiresIn <= 0 {
		payload.ExpiresIn = 3600
	}
	return payload.AccessToken, payload.ExpiresIn, nil
}

func (f *FCM) assertion() (string, error) {
	now := time.Now()
	header := map[string]string{"alg": "RS256", "typ": "JWT"}
	claims := map[string]any{
		"iss":   f.clientEmail,
		"scope": "https://www.googleapis.com/auth/firebase.messaging",
		"aud":   f.tokenURI,
		"iat":   now.Unix(),
		// Una hora es el maximo que acepta Google. Este JWT no se cachea: lo
		// que se cachea es el access token que devuelve.
		"exp": now.Add(time.Hour).Unix(),
	}

	headerJSON, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	claimsJSON, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}

	encode := base64.RawURLEncoding.EncodeToString
	signingInput := encode(headerJSON) + "." + encode(claimsJSON)

	digest := sha256.Sum256([]byte(signingInput))
	signature, err := rsa.SignPKCS1v15(rand.Reader, f.privateKey, crypto.SHA256, digest[:])
	if err != nil {
		return "", fmt.Errorf("no se pudo firmar el JWT de FCM: %w", err)
	}

	return signingInput + "." + encode(signature), nil
}

// LogStartup deja constancia de contra que proyecto se va a mandar.
func (f *FCM) LogStartup() {
	slog.Info("avisos push habilitados", "proyecto_firebase", f.projectID,
		"cuenta_servicio", f.clientEmail)
}
