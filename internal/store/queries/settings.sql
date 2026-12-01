-- name: GetSettings :one
SELECT * FROM settings WHERE id = 1;

-- name: UpdateSettings :exec
UPDATE settings SET default_notify_urls = ?, monthly_budget_usd = ? WHERE id = 1;
