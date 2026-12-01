-- +goose Up
-- Why the exploration proposed its interval, shown when the person confirms the monitor.
ALTER TABLE monitors ADD COLUMN interval_reason TEXT;
-- Check now: the scheduler runs a routine check at its next pass, whatever the status and next_check_at, paused
-- monitors included. The routine check clears it.
ALTER TABLE monitors ADD COLUMN check_requested INTEGER NOT NULL DEFAULT 0 CHECK (check_requested IN (0, 1));
-- Set only while paused: the status Resume restores. A repair or re-explore that ends while the monitor is paused
-- changes this instead of the status, so the monitor stays paused.
ALTER TABLE monitors ADD COLUMN resume_status TEXT CHECK (resume_status IN ('active', 'broken'));

-- +goose Down
ALTER TABLE monitors DROP COLUMN resume_status;
ALTER TABLE monitors DROP COLUMN check_requested;
ALTER TABLE monitors DROP COLUMN interval_reason;
