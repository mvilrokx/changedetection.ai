-- name: InsertNotification :one
INSERT INTO notifications (monitor_id, check_id, kind, title, message, status, next_attempt_at, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: ListDueNotifications :many
SELECT * FROM notifications
WHERE status = 'pending' AND next_attempt_at <= CAST(sqlc.arg(now) AS TEXT)
ORDER BY next_attempt_at, id;

-- name: UpdateNotificationDelivery :exec
UPDATE notifications
SET status = ?, attempts = ?, next_attempt_at = ?, last_error = ?
WHERE id = ?;

-- name: ListMonitorNotifications :many
SELECT * FROM notifications WHERE monitor_id = ? ORDER BY id;
