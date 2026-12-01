-- name: CreateMonitor :one
INSERT INTO monitors (question, start_url, site, created_at)
VALUES (?, ?, ?, ?)
RETURNING *;

-- name: GetMonitor :one
SELECT * FROM monitors WHERE id = ?;

-- name: ListMonitors :many
SELECT * FROM monitors ORDER BY id;

-- name: ListDueMonitors :many
SELECT * FROM monitors
WHERE status = 'active' AND next_check_at <= CAST(sqlc.arg(now) AS TEXT)
ORDER BY next_check_at, id;

-- name: UpdateMonitorStatus :exec
UPDATE monitors SET status = ? WHERE id = ?;

-- name: UpdateMonitorSettings :exec
UPDATE monitors
SET condition = ?, interval_minutes = ?, notify_rule = ?, muted = ?, notify_override_urls = ?
WHERE id = ?;

-- name: SetMonitorRecipe :exec
UPDATE monitors SET current_recipe_id = ? WHERE id = ?;

-- name: UpdateMonitorAfterCheck :exec
UPDATE monitors
SET last_extract = ?, last_answer = ?, last_condition_met = ?, consecutive_failures = ?, stale = ?,
    last_success_at = ?, next_check_at = ?, last_crosscheck_at = ?, last_unjudged_extract_hash = ?
WHERE id = ?;

-- name: DeleteMonitor :exec
DELETE FROM monitors WHERE id = ?;

-- name: SetMonitorObservation :exec
UPDATE monitors SET last_answer = ?, last_condition_met = ? WHERE id = ?;

-- name: CountRecipeFailure :one
UPDATE monitors SET consecutive_failures = consecutive_failures + 1 WHERE id = ?
RETURNING consecutive_failures;

-- name: RecordCheckSuccess :exec
UPDATE monitors SET consecutive_failures = 0, stale = FALSE, last_success_at = ? WHERE id = ?;

-- name: SetLastExtract :exec
UPDATE monitors SET last_extract = ?, last_unjudged_extract_hash = NULL WHERE id = ?;

-- name: SetUnjudgedExtractHash :exec
UPDATE monitors SET last_unjudged_extract_hash = ? WHERE id = ?;

-- name: SetNextCheckAt :exec
UPDATE monitors SET next_check_at = ? WHERE id = ?;

-- name: CountRepairFailure :one
UPDATE monitors SET consecutive_repair_failures = consecutive_repair_failures + 1 WHERE id = ?
RETURNING consecutive_repair_failures;

-- name: RecordExplorationSuccess :exec
-- An exploration's recipe has just replaced the old one, so the old recipe's failures no longer count.
UPDATE monitors
SET last_extract = ?, last_unjudged_extract_hash = NULL, consecutive_failures = 0, consecutive_repair_failures = 0,
    stale = FALSE, last_success_at = ?
WHERE id = ?;

-- name: SetLastCrosscheckAt :exec
UPDATE monitors SET last_crosscheck_at = ? WHERE id = ?;

-- name: SetActiveSince :exec
UPDATE monitors SET active_since = ? WHERE id = ?;

-- name: ListStaleCandidates :many
SELECT * FROM monitors WHERE status = 'active' AND NOT stale ORDER BY id;

-- name: MarkStale :exec
UPDATE monitors SET stale = TRUE WHERE id = ?;
