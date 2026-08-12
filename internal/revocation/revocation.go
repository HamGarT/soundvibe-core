// Package revocation avisa a soundvibe-media/signaling cuando un cambio de
// permisos deberia echar de un room a alguien que ya estaba adentro.
//
// El permiso de escucha se valida al entrar al room. Sin este aviso, alguien que
// entro legitimamente sigue escuchando aunque despues le saquen el permiso, lo
// cual es exactamente lo que un usuario no espera al apagar el compartir.
//
// Es **best-effort a proposito**: la base de datos es la fuente de verdad y el
// cambio de permisos se guarda igual aunque signaling este caido. En el peor
// caso el comportamiento degrada a "se revalida en el proximo join", que es
// donde estabamos antes de tener esto. Por eso nada de lo que pasa aca puede
// hacer fallar el request del usuario.
package revocation

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
)

// notifyTimeout acota cada aviso. Corre fuera del request del usuario, pero no
// se lo deja colgado indefinidamente.
const notifyTimeout = 5 * time.Second

// Notifier avisa a signaling. La implementacion nula (cuando no hay URL
// configurada) no hace nada, para que el resto del codigo no tenga que
// preguntar si la revocacion esta habilitada.
type Notifier interface {
	// HostPermissionsChanged avisa que los permisos de escucha de `hostID`
	// cambiaron y hay que revisar quien sigue teniendo derecho a estar en su
	// room. No bloquea.
	HostPermissionsChanged(hostIDs ...uuid.UUID)
}

// Disabled es el Notifier que no hace nada. Se usa cuando
// SIGNALING_INTERNAL_URL no esta configurada.
type Disabled struct{}

func (Disabled) HostPermissionsChanged(...uuid.UUID) {}

type Client struct {
	baseURL string
	apiKey  string
	http    *http.Client
}

func New(baseURL, apiKey string) *Client {
	return &Client{
		baseURL: baseURL,
		apiKey:  apiKey,
		http:    &http.Client{Timeout: notifyTimeout},
	}
}

// HostPermissionsChanged dispara un aviso por host en segundo plano.
//
// Se usa una goroutine con contexto propio y no el del request: el request del
// usuario termina en cuanto se guardo el cambio, y su contexto se cancela ahi
// mismo. Colgar el aviso de ese contexto lo cancelaria a mitad de camino.
func (c *Client) HostPermissionsChanged(hostIDs ...uuid.UUID) {
	for _, hostID := range hostIDs {
		if hostID == uuid.Nil {
			continue
		}
		go c.notify(hostID)
	}
}

func (c *Client) notify(hostID uuid.UUID) {
	ctx, cancel := context.WithTimeout(context.Background(), notifyTimeout)
	defer cancel()

	if err := c.post(ctx, hostID); err != nil {
		// Solo se registra. No hay reintentos: si signaling no contesta, el
		// permiso se revalida igual en el proximo join, y un reintento agresivo
		// solo agregaria carga en el peor momento.
		slog.Error("no se pudo avisar a signaling del cambio de permisos",
			"host", hostID, "error", err)
	}
}

func (c *Client) post(ctx context.Context, hostID uuid.UUID) error {
	body, err := json.Marshal(map[string]string{"host_id": hostID.String()})
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.baseURL+"/internal/revoke", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Internal-Api-Key", c.apiKey)

	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		_ = resp.Body.Close()
	}()

	switch resp.StatusCode {
	case http.StatusOK:
		var result struct {
			Room    string `json:"room"`
			Checked int    `json:"checked"`
			Evicted int    `json:"evicted"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&result); err == nil &&
			result.Evicted > 0 {
			slog.Info("participantes expulsados por cambio de permisos",
				"host", hostID, "room", result.Room,
				"revisados", result.Checked, "expulsados", result.Evicted)
		}
		return nil

	case http.StatusNotImplemented:
		// signaling no tiene la API de LiveKit configurada. Es un problema de
		// despliegue, no de este request.
		return fmt.Errorf("signaling tiene la revocacion deshabilitada (falta LIVEKIT_API_URL)")

	case http.StatusUnauthorized:
		return fmt.Errorf("signaling rechazo nuestra INTERNAL_API_KEY (revisar que coincida en los dos servicios)")

	default:
		return fmt.Errorf("signaling respondio %d", resp.StatusCode)
	}
}
