-- Times are TEXT in exactly one form, Go's time.RFC3339 on a UTC time ("2026-12-01T09:00:00Z"). Queries compare them
-- as strings, which orders them correctly only if every value has that form, so each time column's CHECK rejects any
-- other form loudly. Money is REAL dollars.

-- +goose Up
CREATE TABLE monitors (
    id                         INTEGER PRIMARY KEY,
    question                   TEXT    NOT NULL,
    start_url                  TEXT    NOT NULL,
    site                       TEXT    NOT NULL,
    -- condition and interval_minutes stay NULL until the exploration proposes them.
    condition                  TEXT,
    interval_minutes           INTEGER CHECK (interval_minutes >= 5),
    notify_rule                TEXT    NOT NULL DEFAULT 'becomes_true'
                                       CHECK (notify_rule IN ('becomes_true', 'any_change')),
    status                     TEXT    NOT NULL DEFAULT 'exploring'
                                       CHECK (status IN ('exploring', 'awaiting_confirmation', 'active', 'paused',
                                                         'repairing', 'broken', 'exploration_failed')),
    stale                      BOOLEAN NOT NULL DEFAULT FALSE,
    muted                      BOOLEAN NOT NULL DEFAULT FALSE,
    -- NULL means "use settings.default_notify_urls"; a value replaces them. One shoutrrr URL per line.
    notify_override_urls       TEXT,
    current_recipe_id          INTEGER REFERENCES recipes (id) ON DELETE SET NULL,
    last_extract               TEXT,
    last_answer                TEXT,
    last_condition_met         BOOLEAN,
    consecutive_failures       INTEGER NOT NULL DEFAULT 0 CHECK (consecutive_failures >= 0),
    last_success_at            TEXT CHECK (last_success_at = strftime('%Y-%m-%dT%H:%M:%SZ', last_success_at)),
    next_check_at              TEXT CHECK (next_check_at = strftime('%Y-%m-%dT%H:%M:%SZ', next_check_at)),
    last_crosscheck_at         TEXT CHECK (last_crosscheck_at = strftime('%Y-%m-%dT%H:%M:%SZ', last_crosscheck_at)),
    last_unjudged_extract_hash TEXT,
    created_at                 TEXT    NOT NULL CHECK (created_at = strftime('%Y-%m-%dT%H:%M:%SZ', created_at))
);

CREATE INDEX monitors_next_check_at ON monitors (next_check_at);

CREATE TABLE checks (
    id              INTEGER PRIMARY KEY,
    monitor_id      INTEGER NOT NULL REFERENCES monitors (id) ON DELETE CASCADE,
    kind            TEXT    NOT NULL
                            CHECK (kind IN ('routine', 'exploration', 'repair', 'reexplore', 'crosscheck')),
    started_at      TEXT    NOT NULL CHECK (started_at = strftime('%Y-%m-%dT%H:%M:%SZ', started_at)),
    -- finished_at and outcome stay NULL while the check runs.
    finished_at     TEXT CHECK (finished_at = strftime('%Y-%m-%dT%H:%M:%SZ', finished_at)),
    outcome         TEXT CHECK (outcome IN ('unchanged', 'changed', 'recipe_failure', 'transient_error',
                                            'succeeded', 'failed')),
    answer          TEXT,
    condition_met   BOOLEAN,
    error           TEXT,
    screenshot_path TEXT
);

CREATE INDEX checks_monitor_id_started_at ON checks (monitor_id, started_at);

CREATE TABLE recipes (
    id                  INTEGER PRIMARY KEY,
    monitor_id          INTEGER NOT NULL REFERENCES monitors (id) ON DELETE CASCADE,
    url                 TEXT    NOT NULL,
    extract_js          TEXT    NOT NULL,
    created_by_check_id INTEGER REFERENCES checks (id) ON DELETE SET NULL,
    created_at          TEXT    NOT NULL CHECK (created_at = strftime('%Y-%m-%dT%H:%M:%SZ', created_at)),
    retired_at          TEXT CHECK (retired_at = strftime('%Y-%m-%dT%H:%M:%SZ', retired_at))
);

-- Append-only: no query updates or deletes a row (store_test.go enforces this).
CREATE TABLE spend (
    id                 INTEGER PRIMARY KEY,
    at                 TEXT    NOT NULL CHECK (at = strftime('%Y-%m-%dT%H:%M:%SZ', at)),
    monitor_id         INTEGER REFERENCES monitors (id) ON DELETE SET NULL,
    check_id           INTEGER REFERENCES checks (id) ON DELETE SET NULL,
    model              TEXT    NOT NULL,
    input_tokens       INTEGER NOT NULL DEFAULT 0,
    cache_write_tokens INTEGER NOT NULL DEFAULT 0,
    cache_read_tokens  INTEGER NOT NULL DEFAULT 0,
    output_tokens      INTEGER NOT NULL DEFAULT 0,
    cost_usd           REAL    NOT NULL
);

CREATE INDEX spend_at ON spend (at);

CREATE TABLE notifications (
    id              INTEGER PRIMARY KEY,
    -- NULL for budget notifications, which belong to no monitor.
    monitor_id      INTEGER REFERENCES monitors (id) ON DELETE CASCADE,
    check_id        INTEGER REFERENCES checks (id) ON DELETE SET NULL,
    kind            TEXT    NOT NULL
                            CHECK (kind IN ('condition', 'broken', 'stale', 'budget', 'budget_exhausted_change')),
    title           TEXT    NOT NULL,
    message         TEXT    NOT NULL,
    status          TEXT    NOT NULL CHECK (status IN ('pending', 'sent', 'muted', 'failed')),
    attempts        INTEGER NOT NULL DEFAULT 0,
    next_attempt_at TEXT CHECK (next_attempt_at = strftime('%Y-%m-%dT%H:%M:%SZ', next_attempt_at)),
    last_error      TEXT,
    created_at      TEXT    NOT NULL CHECK (created_at = strftime('%Y-%m-%dT%H:%M:%SZ', created_at))
);

CREATE INDEX notifications_status_next_attempt_at ON notifications (status, next_attempt_at);

CREATE TABLE settings (
    id                  INTEGER PRIMARY KEY CHECK (id = 1),
    -- One shoutrrr URL per line.
    default_notify_urls TEXT NOT NULL DEFAULT '',
    monthly_budget_usd  REAL NOT NULL DEFAULT 10 CHECK (monthly_budget_usd >= 0)
);

INSERT INTO settings (id) VALUES (1);

-- +goose Down
DROP TABLE settings;
DROP TABLE notifications;
DROP TABLE spend;
DROP TABLE recipes;
DROP TABLE checks;
DROP TABLE monitors;
