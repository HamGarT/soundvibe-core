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
SELECT f.id            AS friendship_id,
       f.created_at    AS friends_since,
       u.id            AS user_id,
       u.username,
       u.display_name,
       u.avatar_url
FROM friendships f
JOIN users u ON u.id = CASE
        WHEN f.requester_id = sqlc.arg('user_id') THEN f.addressee_id
        ELSE f.requester_id
    END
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
