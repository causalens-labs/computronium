-- +goose Up
-- When a kept sandbox's VM last booted: when it was created, or when a command claimed it and it booted again, from its
-- disk once stopped or rebound to another escalation. No row needs a value: the service deletes them all at start.
ALTER TABLE sandboxes ADD COLUMN booted_at TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE sandboxes DROP COLUMN booted_at;
