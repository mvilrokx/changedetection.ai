-- name: CreateMonitor :one
INSERT INTO monitors (owner_id, question, start_url, site, created_at)
VALUES (?, ?, ?, ?, ?)
RETURNING *;

-- name: GetMonitor :one
SELECT * FROM monitors WHERE id = ?;

-- name: ListMonitors :many
SELECT * FROM monitors ORDER BY id;

-- name: GetOwnedMonitor :one
-- The UI reads monitors only through the Owned queries, so a person can't see or change someone else's.
SELECT * FROM monitors WHERE id = ? AND owner_id = ?;

-- name: ListOwnedMonitors :many
SELECT * FROM monitors WHERE owner_id = ? ORDER BY id;

-- name: ListDueMonitors :many
-- A requested check (Check now) is due whatever the status, so that it runs on a paused monitor too.
SELECT * FROM monitors
WHERE (status = 'active' AND next_check_at <= CAST(sqlc.arg(now) AS TEXT)) OR check_requested = 1
ORDER BY next_check_at, id;

-- name: ListMonitorsByStatus :many
SELECT * FROM monitors WHERE status = ? ORDER BY id;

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

-- name: RequestCheck :exec
UPDATE monitors SET check_requested = 1 WHERE id = ?;

-- name: ScheduleAfterRoutineCheck :exec
UPDATE monitors SET next_check_at = ?, check_requested = 0 WHERE id = ?;

-- name: RecordProposal :exec
-- What a new monitor's exploration found, for the person to confirm.
UPDATE monitors
SET status = 'awaiting_confirmation', condition = ?, interval_minutes = ?, interval_reason = ?, last_extract = ?,
    last_answer = ?, last_condition_met = ?
WHERE id = ?;

-- name: StartMonitoring :exec
UPDATE monitors
SET status = 'active', condition = ?, interval_minutes = ?, active_since = ?, next_check_at = ?
WHERE id = ?;

-- name: SetCondition :exec
UPDATE monitors SET condition = ? WHERE id = ?;

-- name: UpdateMonitorPreferences :exec
UPDATE monitors SET interval_minutes = ?, notify_rule = ?, muted = ?, notify_override_urls = ? WHERE id = ?;

-- name: PauseMonitor :exec
-- Resume restores broken, and active otherwise: a repair running now ends in one of the two and updates it.
UPDATE monitors
SET status = 'paused', resume_status = CASE status WHEN 'broken' THEN 'broken' ELSE 'active' END
WHERE id = ?;

-- name: ResumeMonitor :one
UPDATE monitors SET status = resume_status, resume_status = NULL, active_since = ? WHERE id = ?
RETURNING *;

-- name: SettleMonitorStatus :exec
-- How a repair or re-explore ends. One that ends while the monitor is paused leaves it paused, and its status
-- becomes the one Resume restores.
UPDATE monitors
SET status        = CASE WHEN status = 'paused' THEN 'paused' ELSE CAST(sqlc.arg(status) AS TEXT) END,
    resume_status = CASE WHEN status = 'paused' THEN CAST(sqlc.arg(status) AS TEXT) ELSE resume_status END
WHERE id = sqlc.arg(id);

-- name: FailInterruptedExplorations :exec
UPDATE monitors SET status = 'exploration_failed' WHERE status = 'exploring';

-- name: EndInterruptedRepairs :exec
-- consecutive_failures is kept, so the next recipe failure queues the repair again.
UPDATE monitors SET status = 'active' WHERE status = 'repairing';
