-- name: GetSettings :one
SELECT * FROM settings WHERE id = 1;

-- name: UpdateBudget :exec
UPDATE settings SET monthly_budget_usd = ? WHERE id = 1;
