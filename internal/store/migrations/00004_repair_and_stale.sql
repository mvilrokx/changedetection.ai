-- +goose Up
-- Repairs that failed in a row; at 2 the monitor is broken. A successful repair or re-explore resets it.
ALTER TABLE monitors ADD COLUMN consecutive_repair_failures INTEGER NOT NULL DEFAULT 0
    CHECK (consecutive_repair_failures >= 0);
-- When monitoring last started or resumed. The stale timer runs from this or last_success_at, whichever is later.
ALTER TABLE monitors ADD COLUMN active_since TEXT
    CHECK (active_since = strftime('%Y-%m-%dT%H:%M:%SZ', active_since));

-- +goose Down
ALTER TABLE monitors DROP COLUMN active_since;
ALTER TABLE monitors DROP COLUMN consecutive_repair_failures;
