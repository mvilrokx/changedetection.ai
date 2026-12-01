-- name: InsertStep :one
-- seq is the check's next number, worked out in the same statement so that two writers can't take the same one.
INSERT INTO steps (check_id, seq, at, text)
VALUES (sqlc.arg(check_id),
        (SELECT COALESCE(MAX(seq), 0) + 1 FROM steps WHERE check_id = sqlc.arg(check_id)),
        sqlc.arg(at),
        sqlc.arg(text))
RETURNING *;

-- name: ListSteps :many
SELECT * FROM steps
WHERE check_id = ?
ORDER BY seq;
