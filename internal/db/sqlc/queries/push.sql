-- name: UpsertDeviceToken :one
-- El mismo token puede volver con otro duenio: FCM lo reasigna cuando dos
-- cuentas se turnan el mismo telefono. Por eso el ON CONFLICT pisa el user_id
-- en vez de ignorar el conflicto.
INSERT INTO device_tokens (token, user_id, platform)
VALUES (sqlc.arg('token'), sqlc.arg('user_id'), sqlc.arg('platform'))
ON CONFLICT (token)
DO UPDATE SET user_id    = EXCLUDED.user_id,
              platform   = EXCLUDED.platform,
              updated_at = now()
RETURNING *;

-- name: DeleteDeviceToken :execrows
-- Se pide el user_id ademas del token para que nadie pueda dar de baja el
-- dispositivo de otro conociendo su token.
DELETE FROM device_tokens
WHERE token = sqlc.arg('token') AND user_id = sqlc.arg('user_id');

-- name: DeleteDeviceTokensByToken :exec
-- Limpieza de los tokens que FCM dio por muertos al intentar enviarles. Sin
-- user_id: quien llama no es el usuario, es el resultado del envio.
DELETE FROM device_tokens
WHERE token = ANY(sqlc.arg('tokens')::text[]);

-- name: ListDeviceTokensForUsers :many
SELECT token, user_id, platform
FROM device_tokens
WHERE user_id = ANY(sqlc.arg('user_ids')::uuid[]);

-- name: HostAudienceInputs :many
-- Los datos que necesita la decision de permiso, pero en la direccion contraria
-- a BatchListeningInputs: ahi el oyente es uno y los hosts varios, aca el host
-- es uno y los oyentes todos sus amigos.
--
-- Devuelve los insumos crudos en vez de decidir en SQL. La regla de que
-- significa `excluded` segun el share_default vive en permissions.ApplyShareDefault
-- y tiene que quedarse en un solo lugar: escrita dos veces, un dia una de las dos
-- se actualiza sola y el aviso sale hacia alguien que dijo que no.
SELECT u.id AS friend_id,
       h.share_default,
       e.excluded AS exception_excluded,
       EXISTS (
           SELECT 1 FROM live_notification_mutes m
           WHERE m.user_id = u.id AND m.host_id = h.id
       ) AS muted
FROM users h
JOIN friendships f ON f.status = 'accepted'
                  AND (f.requester_id = h.id OR f.addressee_id = h.id)
JOIN users u ON u.id = CASE
        WHEN f.requester_id = h.id THEN f.addressee_id
        ELSE f.requester_id
    END
LEFT JOIN listening_share_exceptions e ON e.user_id = h.id AND e.friend_id = u.id
WHERE h.id = sqlc.arg('host_id');

-- name: ClaimLiveNotice :one
-- Toma el permiso para avisar que este host arranco, o no devuelve nada si ya
-- se aviso hace poco.
--
-- La decision se toma dentro del INSERT y no leyendo primero: dos anuncios
-- simultaneos del mismo host — el telefono reconectando mientras el anterior
-- socket todavia no murio — pasarian los dos por un if en Go.
INSERT INTO live_notices (host_id, notified_at)
VALUES (sqlc.arg('host_id'), now())
ON CONFLICT (host_id)
DO UPDATE SET notified_at = now()
WHERE live_notices.notified_at < now() - make_interval(secs => sqlc.arg('cooldown_seconds')::int)
RETURNING host_id;

-- name: ListLiveMutes :many
SELECT m.host_id,
       m.created_at,
       u.username,
       u.display_name
FROM live_notification_mutes m
JOIN users u ON u.id = m.host_id
WHERE m.user_id = sqlc.arg('user_id')
ORDER BY u.username;

-- name: UpsertLiveMute :exec
INSERT INTO live_notification_mutes (user_id, host_id)
VALUES (sqlc.arg('user_id'), sqlc.arg('host_id'))
ON CONFLICT (user_id, host_id) DO NOTHING;

-- name: DeleteLiveMute :execrows
DELETE FROM live_notification_mutes
WHERE user_id = sqlc.arg('user_id') AND host_id = sqlc.arg('host_id');

-- name: UpsertLastPlayed :exec
-- Pisa la fila anterior: interesa lo ultimo, no la secuencia.
INSERT INTO last_played (user_id, title, artist, album, played_at)
VALUES (sqlc.arg('user_id'), sqlc.arg('title'), sqlc.arg('artist'), sqlc.arg('album'), now())
ON CONFLICT (user_id)
DO UPDATE SET title     = EXCLUDED.title,
              artist    = EXCLUDED.artist,
              album     = EXCLUDED.album,
              played_at = now();
