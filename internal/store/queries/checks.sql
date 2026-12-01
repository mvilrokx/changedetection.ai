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

-- name: ListCheckScreenshots :many
SELECT screenshot_path FROM checks WHERE monitor_id = ? AND screenshot_path IS NOT NULL ORDER BY id;

-- name: LastRecipeFailure :one
SELECT error FROM checks
WHERE monitor_id = ? AND outcome = 'recipe_failure'
ORDER BY started_at DESC, id DESC
LIMIT 1;

-- name: CountUnfinishedChecks :one
SELECT count(*) FROM checks WHERE monitor_id = ? AND finished_at IS NULL;

-- name: FinishInterruptedChecks :exec
-- A routine check that didn't finish is a transient error, like a browser restart; anything else failed.
UPDATE checks
SET finished_at = ?, outcome = CASE kind WHEN 'routine' THEN 'transient_error' ELSE 'failed' END, error = ?
WHERE finished_at IS NULL;

-- name: GetCheck :one
SELECT * FROM checks WHERE id = ?;

-- name: ListNotableChecks :many
-- The monitor page's timeline: every check but the unchanged routine ones, which it only counts.
SELECT * FROM checks
WHERE monitor_id = ? AND NOT (kind = 'routine' AND outcome IS 'unchanged')
ORDER BY started_at DESC, id DESC
LIMIT ?;

-- name: ListUnchangedCheckTimes :many
SELECT started_at FROM checks
WHERE monitor_id = ? AND kind = 'routine' AND outcome = 'unchanged' AND started_at >= CAST(sqlc.arg(since) AS TEXT)
ORDER BY started_at DESC, id DESC;
