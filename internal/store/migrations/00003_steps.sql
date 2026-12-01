-- +goose Up
-- The live feed of an exploration: one row per tool call, in the order they ran. seq counts from 1 within a check.
-- Times follow 00001_init.sql: Go's time.RFC3339 on a UTC time, and nothing else.
CREATE TABLE steps (
    id       INTEGER PRIMARY KEY,
    check_id INTEGER NOT NULL REFERENCES checks (id) ON DELETE CASCADE,
    seq      INTEGER NOT NULL,
    at       TEXT    NOT NULL CHECK (at = strftime('%Y-%m-%dT%H:%M:%SZ', at)),
    text     TEXT    NOT NULL,
    UNIQUE (check_id, seq)
);

-- +goose Down
DROP TABLE steps;
