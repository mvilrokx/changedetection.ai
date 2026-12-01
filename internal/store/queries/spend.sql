-- The spend ledger is append-only: add no UPDATE or DELETE here (store_test.go enforces this).

-- name: InsertSpend :one
INSERT INTO spend (at, monitor_id, check_id, model, input_tokens, cache_write_tokens, cache_read_tokens,
                   output_tokens, cost_usd)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: SumSpend :one
SELECT CAST(COALESCE(SUM(cost_usd), 0) AS REAL) AS total_usd
FROM spend
WHERE at >= sqlc.arg(since) AND at < sqlc.arg(until);

-- name: ListSpend :many
SELECT * FROM spend ORDER BY id;

-- name: SumMonitorSpend :one
SELECT CAST(COALESCE(SUM(cost_usd), 0) AS REAL) AS total_usd
FROM spend
WHERE monitor_id = sqlc.arg(monitor_id) AND at >= sqlc.arg(since) AND at < sqlc.arg(until);

-- name: SumCheckSpend :one
SELECT CAST(COALESCE(SUM(cost_usd), 0) AS REAL) AS total_usd
FROM spend
WHERE check_id = ?;
