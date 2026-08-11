-- name: CreateUser :one
INSERT INTO users (username, email, password_hash, display_name)
VALUES (sqlc.arg('username'), sqlc.arg('email'), sqlc.arg('password_hash'),
        sqlc.narg('display_name'))
RETURNING *;

-- name: GetUserByID :one
SELECT * FROM users WHERE id = sqlc.arg('id');

-- name: GetUserByEmail :one
SELECT * FROM users WHERE email = lower(sqlc.arg('email'));

-- name: GetUserByUsername :one
SELECT * FROM users WHERE username = lower(sqlc.arg('username'));

-- name: UpdateUser :one
-- COALESCE cubre el caso "no enviado" (NULL = dejar como esta), y los flags
-- clear_* cubren el caso "borrar el valor", que COALESCE por si solo no puede
-- expresar porque NULL ya significa "no tocar".
UPDATE users
SET display_name  = CASE WHEN sqlc.arg('clear_display_name')::boolean THEN NULL
                         ELSE COALESCE(sqlc.narg('display_name'), display_name) END,
    avatar_url    = CASE WHEN sqlc.arg('clear_avatar_url')::boolean THEN NULL
                         ELSE COALESCE(sqlc.narg('avatar_url'), avatar_url) END,
    share_default = COALESCE(sqlc.narg('share_default'), share_default),
    updated_at    = now()
WHERE id = sqlc.arg('id')
RETURNING *;
