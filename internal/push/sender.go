package push

import (
	"context"
	"errors"
	"log/slog"
)

// ErrTokenGone significa que ese token ya no sirve: la app se desinstalo, se
// borraron sus datos, o FCM lo roto. Quien lo reciba tiene que borrar la fila,
// no reintentar — no hay nada del otro lado a lo que reintentarle.
var ErrTokenGone = errors.New("el token de dispositivo ya no existe")

// Notification es un aviso listo para mandar, sin nada especifico de FCM.
//
// La interfaz no habla de FCM a proposito: el dia que haya iOS de verdad, APNs
// entra como otra implementacion de [Sender] sin tocar el servicio.
type Notification struct {
	Title string
	Body  string
	// Data viaja junto al aviso y llega a la app tal cual. Es lo que le permite
	// saber a que host corresponde y abrir la pantalla de tune in.
	Data map[string]string
	// CollapseKey junta los avisos que se pisan entre si. Dos del mismo host se
	// reemplazan en vez de apilarse.
	CollapseKey string
	// ChannelID es el canal de Android al que va. Tiene que existir en la app o
	// Android descarta la notificacion sin decir nada; son dos canales
	// separados —lo que suena un amigo y las solicitudes— para que el usuario
	// pueda apagar uno sin perder el otro.
	ChannelID string
}

// Sender manda un aviso a un dispositivo.
//
// Un token por llamada porque FCM HTTP v1 no tiene envio en lote: el endpoint
// /batch quedo deprecado y el SDK oficial tambien manda de a uno por dentro.
type Sender interface {
	Send(ctx context.Context, token string, n Notification) error
}

// Disabled es el Sender que no manda nada. Se usa cuando no hay credenciales de
// FCM configuradas, para que el resto del codigo no tenga que preguntar si los
// avisos estan habilitados.
//
// Mismo criterio que revocation.Disabled: la funcion social degrada sola en vez
// de impedir que el servicio arranque. Registrar dispositivos y silenciar
// amigos siguen funcionando; lo unico que no pasa es el envio.
type Disabled struct{}

func (Disabled) Send(ctx context.Context, token string, n Notification) error {
	slog.DebugContext(ctx, "aviso descartado: FCM no esta configurado", "titulo", n.Title)
	return nil
}
