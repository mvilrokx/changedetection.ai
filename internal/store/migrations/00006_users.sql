-- +goose Up
-- The people who use the app. Each monitor has an owner, and only its owner sees it.
--
-- User 1 is the local user: whoever opens the app while login is off. It has no email. Everything made before users
-- existed belongs to it, and the first admin to log in takes it over by giving it their email.
CREATE TABLE users (
    id                  INTEGER PRIMARY KEY,
    email               TEXT UNIQUE CHECK (email = lower(email)),
    -- One shoutrrr URL per line. A monitor notifies its owner's URLs, unless it has its own.
    default_notify_urls TEXT NOT NULL DEFAULT ''
);

INSERT INTO users (id, default_notify_urls) SELECT 1, default_notify_urls FROM settings;
ALTER TABLE settings DROP COLUMN default_notify_urls;

-- SQLite can't add a column that references another table and has a default other than NULL. CreateMonitor always
-- sets the owner, so the default only gives the existing monitors to the local user.
ALTER TABLE monitors ADD COLUMN owner_id INTEGER NOT NULL DEFAULT 1;
CREATE INDEX monitors_owner_id ON monitors (owner_id);

-- A login's session. The cookie holds a random token; only its SHA-256 is stored, so the table can't be used to log in.
CREATE TABLE sessions (
    token_hash TEXT    PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    expires_at TEXT    NOT NULL CHECK (expires_at = strftime('%Y-%m-%dT%H:%M:%SZ', expires_at))
);

-- +goose Down
DROP TABLE sessions;
DROP INDEX monitors_owner_id;
ALTER TABLE monitors DROP COLUMN owner_id;
ALTER TABLE settings ADD COLUMN default_notify_urls TEXT NOT NULL DEFAULT '';
UPDATE settings SET default_notify_urls = (SELECT default_notify_urls FROM users WHERE id = 1);
DROP TABLE users;
