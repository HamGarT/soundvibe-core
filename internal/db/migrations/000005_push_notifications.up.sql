-- Los tokens de FCM de cada dispositivo donde el usuario tiene la app.
--
-- El token es la clave primaria y no (user_id, token): FCM puede mudar un token
-- de una cuenta a otra en el mismo telefono — dos personas que se turnan la app
-- reciben el mismo token — y en ese caso la fila tiene que cambiar de duenio,
-- no duplicarse. Sin esto el usuario anterior seguiria recibiendo avisos en un
-- telefono que ya no es suyo.
CREATE TABLE device_tokens (
    token TEXT PRIMARY KEY,
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    platform TEXT NOT NULL CHECK (platform IN ('android', 'ios')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_device_tokens_user ON device_tokens(user_id);

-- A quien NO se le avisa que tal amigo se puso a compartir.
--
-- Es una tabla aparte de listening_share_exceptions a proposito, porque son dos
-- preguntas distintas: "dejo que Ana me escuche" la decide Ana sobre su propia
-- actividad, y "quiero que me avisen cuando Ana empiece" la decide quien
-- recibe. Mezclarlas obligaria a elegir cual de las dos gana.
CREATE TABLE live_notification_mutes (
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    host_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, host_id),
    CHECK (user_id != host_id)
);

-- Cuando fue la ultima vez que se aviso que este host esta en vivo.
--
-- Es el antirrebote, y es lo que decide si esta funcion se quiere o se
-- desinstala. Un telefono que pierde la red reabre el socket de presencia al
-- volver, y sin esta tabla cada tunel del metro serian avisos nuevos a todos
-- sus amigos. Vive en la BD y no en memoria porque un reinicio del servicio no
-- puede ser una forma de saltarse el limite.
CREATE TABLE live_notices (
    host_id UUID PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    notified_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
