-- Lo ultimo que se le escucho a cada usuario, para que la lista de amigos
-- pueda decir algo de quien no esta escuchando ahora.
--
-- Una fila por usuario y no un historial: la pregunta que responde es "que
-- estaba escuchando la ultima vez", y guardar la secuencia entera seria
-- construir un registro de habitos de escucha que nadie pidio. El historial
-- propio ya vive en el telefono, en playEvent, y ahi se queda.
--
-- Solo llega aca lo que el usuario compartio: el socket de presencia se abre
-- unicamente con SHARE encendido, asi que lo que se escucha con el compartir
-- apagado no pasa por ningun servidor. Y quien puede verlo lo decide el mismo
-- permiso que gobierna la escucha en vivo, aplicado al leer.
CREATE TABLE last_played (
    user_id UUID PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    title TEXT NOT NULL,
    artist TEXT NOT NULL DEFAULT '',
    album TEXT NOT NULL DEFAULT '',
    played_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
