-- +goose Up
-- One row per budget threshold reported, so each is reported at most once per calendar month. month is the UTC month
-- as "2026-12".
CREATE TABLE budget_alerts (
    month     TEXT    NOT NULL,
    threshold INTEGER NOT NULL CHECK (threshold IN (80, 100)),
    PRIMARY KEY (month, threshold)
);

-- +goose Down
DROP TABLE budget_alerts;
