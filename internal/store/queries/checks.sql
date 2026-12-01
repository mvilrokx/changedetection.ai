-- name: InsertCheck :one
INSERT INTO checks (monitor_id, kind, started_at)
VALUES (?, ?, ?)
RETURNING *;

-- name: FinishCheck :exec
UPDATE checks
SET finished_at = ?, outcome = ?, answer = ?, condition_met = ?, error = ?, screenshot_path = ?
WHERE id = ?;

-- name: ListRecentChecks :many
SELECT * FROM checks
WHERE monitor_id = ?
ORDER BY started_at DESC, id DESC
LIMIT ?;

-- name: DeleteOldUnchangedChecks :execrows
DELETE FROM checks
WHERE kind = 'routine' AND outcome = 'unchanged' AND started_at < sqlc.arg(before);

-- name: SetCheckObservation :exec
UPDATE checks SET answer = ?, condition_met = ? WHERE id = ?;

-- name: FinishCheckOutcome :exec
UPDATE checks SET finished_at = ?, outcome = ?, error = ? WHERE id = ?;

-- name: CountChecksSince :one
SELECT count(*) FROM checks
WHERE monitor_id = ? AND kind = ? AND started_at >= CAST(sqlc.arg(since) AS TEXT);

-- name: SetCheckScreenshot :exec
UPDATE checks SET screenshot_path = ? WHERE id = ?;
