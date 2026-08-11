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

-- name: UpsertShareException :one
INSERT INTO listening_share_exceptions (user_id, friend_id, excluded)
VALUES (sqlc.arg('user_id'), sqlc.arg('friend_id'), sqlc.arg('excluded'))
ON CONFLICT (user_id, friend_id)
DO UPDATE SET excluded = EXCLUDED.excluded
RETURNING *;

-- name: DeleteShareException :execrows
DELETE FROM listening_share_exceptions
WHERE user_id = sqlc.arg('user_id') AND friend_id = sqlc.arg('friend_id');
