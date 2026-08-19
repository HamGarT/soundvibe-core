-- name: CreateFriendRequest :one
INSERT INTO friendships (requester_id, addressee_id, status)
VALUES (sqlc.arg('requester_id'), sqlc.arg('addressee_id'), 'pending')
RETURNING *;

-- name: GetFriendshipByID :one
SELECT * FROM friendships WHERE id = sqlc.arg('id');

-- name: GetFriendshipBetween :one
SELECT * FROM friendships
WHERE (requester_id = sqlc.arg('user_a') AND addressee_id = sqlc.arg('user_b'))
   OR (requester_id = sqlc.arg('user_b') AND addressee_id = sqlc.arg('user_a'));

-- name: AcceptFriendRequest :one
UPDATE friendships
SET status = 'accepted', responded_at = now()
WHERE id = sqlc.arg('id')
  AND addressee_id = sqlc.arg('addressee_id')
  AND status = 'pending'
RETURNING *;

-- name: DeleteFriendship :execrows
DELETE FROM friendships
WHERE id = sqlc.arg('id')
  AND (requester_id = sqlc.arg('user_id') OR addressee_id = sqlc.arg('user_id'));

-- name: AreFriends :one
SELECT EXISTS (
    SELECT 1 FROM friendships
    WHERE status = 'accepted'
      AND ((requester_id = sqlc.arg('user_a') AND addressee_id = sqlc.arg('user_b'))
        OR (requester_id = sqlc.arg('user_b') AND addressee_id = sqlc.arg('user_a')))
) AS are_friends;

-- name: ListFriends :many
-- Trae ademas lo ultimo que escucho cada amigo y los dos datos que hacen falta
-- para decidir si este usuario puede verlo: el share_default del amigo y la
-- excepcion que tenga puesta sobre el.
--
-- La decision no se toma en SQL. Se devuelven los insumos y quien llama corre
-- permissions.ApplyShareDefault, que es la misma funcion que gobierna la
-- escucha en vivo: escrita dos veces, un dia una de las dos se actualiza sola y
-- se filtra una actividad hacia alguien que dijo que no.
SELECT f.id            AS friendship_id,
       f.created_at    AS friends_since,
       u.id            AS user_id,
       u.username,
       u.display_name,
       u.avatar_url,
       u.share_default,
       e.excluded      AS exception_excluded,
       lp.title        AS last_played_title,
       lp.artist       AS last_played_artist,
       lp.album        AS last_played_album,
       lp.played_at    AS last_played_at
FROM friendships f
JOIN users u ON u.id = CASE
        WHEN f.requester_id = sqlc.arg('user_id') THEN f.addressee_id
        ELSE f.requester_id
    END
LEFT JOIN listening_share_exceptions e
       ON e.user_id = u.id AND e.friend_id = sqlc.arg('user_id')
LEFT JOIN last_played lp ON lp.user_id = u.id
WHERE f.status = 'accepted'
  AND (f.requester_id = sqlc.arg('user_id') OR f.addressee_id = sqlc.arg('user_id'))
ORDER BY u.username;

-- name: ListPendingRequestsReceived :many
SELECT f.id         AS friendship_id,
       f.created_at AS requested_at,
       u.id         AS user_id,
       u.username,
       u.display_name,
       u.avatar_url
FROM friendships f
JOIN users u ON u.id = f.requester_id
WHERE f.addressee_id = sqlc.arg('addressee_id')
  AND f.status = 'pending'
ORDER BY f.created_at DESC;

-- name: ListPendingRequestsSent :many
-- El espejo de ListPendingRequestsReceived: las que este usuario envio y nadie
-- respondio todavia. El perfil que se devuelve es el del destinatario, porque
-- es a quien hay que mostrar en pantalla.
SELECT f.id         AS friendship_id,
       f.created_at AS requested_at,
       u.id         AS user_id,
       u.username,
       u.display_name,
       u.avatar_url
FROM friendships f
JOIN users u ON u.id = f.addressee_id
WHERE f.requester_id = sqlc.arg('requester_id')
  AND f.status = 'pending'
ORDER BY f.created_at DESC;
