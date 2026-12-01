-- name: CreateRecipe :one
INSERT INTO recipes (monitor_id, url, extract_js, created_by_check_id, created_at)
VALUES (?, ?, ?, ?, ?)
RETURNING *;

-- name: GetCurrentRecipe :one
SELECT recipes.* FROM recipes
JOIN monitors ON monitors.current_recipe_id = recipes.id
WHERE monitors.id = sqlc.arg(monitor_id);

-- name: RetireRecipe :exec
UPDATE recipes SET retired_at = ? WHERE id = ?;

-- name: ListMonitorRecipes :many
SELECT * FROM recipes WHERE monitor_id = ? ORDER BY id;
