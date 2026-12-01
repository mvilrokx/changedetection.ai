-- name: InsertNotification :one
INSERT INTO notifications (monitor_id, check_id, kind, title, message, status, next_attempt_at, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: ListDueNotifications :many
-- A pending row without a next attempt has never been tried, so it's due now.
SELECT * FROM notifications
WHERE status = 'pending' AND (next_attempt_at IS NULL OR next_attempt_at <= CAST(sqlc.arg(now) AS TEXT))
ORDER BY next_attempt_at, id;

-- name: GetNotification :one
SELECT * FROM notifications WHERE id = ?;

-- name: UpdateNotificationDelivery :exec
UPDATE notifications
SET status = ?, attempts = ?, next_attempt_at = ?, last_error = ?
WHERE id = ?;

-- name: ListMonitorNotifications :many
SELECT * FROM notifications WHERE monitor_id = ? ORDER BY id;

-- name: ListMonitorsWithFailedNotifications :many
-- For "Needs attention". Budget notifications belong to no monitor, so they aren't listed.
SELECT DISTINCT CAST(monitor_id AS INTEGER) AS monitor_id FROM notifications
WHERE status = 'failed' AND monitor_id IS NOT NULL
ORDER BY monitor_id;
