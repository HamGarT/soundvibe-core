-- name: ListShareExceptions :many
SELECT e.user_id,
       e.friend_id,
       e.excluded,
       e.created_at,
       u.username,
       u.display_name
FROM listening_share_exceptions e
JOIN users u ON u.id = e.friend_id
WHERE e.user_id = sqlc.arg('user_id')
ORDER BY u.username;

-- name: GetShareException :one
SELECT * FROM listening_share_exceptions
WHERE user_id = sqlc.arg('user_id') AND friend_id = sqlc.arg('friend_id');

-- name: BatchListeningInputs :many
-- Resuelve de una sola vez los tres datos que necesita la decision de permiso
-- (amistad, share_default del host y excepcion para el oyente) para una lista
-- de hosts. Sin esto la pantalla de amigos costaria 3 queries por host.
--
-- Los hosts inexistentes simplemente no vuelven en el resultado; quien llama los
-- trata como "sin amistad", igual que el endpoint individual.
SELECT h.id AS host_id,
       h.share_default,
       EXISTS (
           SELECT 1 FROM friendships f
           WHERE f.status = 'accepted'
             AND ((f.requester_id = h.id AND f.addressee_id = sqlc.arg('listener_id'))
               OR (f.requester_id = sqlc.arg('listener_id') AND f.addressee_id = h.id))
       ) AS are_friends,
       e.excluded AS exception_excluded
FROM users h
LEFT JOIN listening_share_exceptions e
       ON e.user_id = h.id AND e.friend_id = sqlc.arg('listener_id')
WHERE h.id = ANY(sqlc.arg('host_ids')::uuid[]);

-- name: UpsertShareException :one
INSERT INTO listening_share_exceptions (user_id, friend_id, excluded)
VALUES (sqlc.arg('user_id'), sqlc.arg('friend_id'), sqlc.arg('excluded'))
ON CONFLICT (user_id, friend_id)
DO UPDATE SET excluded = EXCLUDED.excluded
RETURNING *;

-- name: DeleteShareException :execrows
DELETE FROM listening_share_exceptions
WHERE user_id = sqlc.arg('user_id') AND friend_id = sqlc.arg('friend_id');
