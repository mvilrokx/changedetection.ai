-- name: GetUser :one
SELECT * FROM users WHERE id = ?;

-- name: GetUserByEmail :one
SELECT * FROM users WHERE email = ?;

-- name: ListUsers :many
SELECT * FROM users ORDER BY id;

-- name: CreateUser :one
INSERT INTO users (email) VALUES (?)
RETURNING *;

-- name: ClaimLocalUser :one
-- The first admin to log in takes over the local user, and with it everything made while login was off.
UPDATE users SET email = ? WHERE id = 1 AND email IS NULL
RETURNING *;

-- name: UpdateUserNotifyURLs :exec
UPDATE users SET default_notify_urls = ? WHERE id = ?;
