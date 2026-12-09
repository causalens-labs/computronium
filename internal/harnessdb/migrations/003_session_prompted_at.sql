-- +goose Up
-- prompted_at: when the latest run's message was built (its {{sh:}} commands ran); NULL for sessions from before it.
ALTER TABLE sessions ADD COLUMN prompted_at TEXT;

-- +goose Down
ALTER TABLE sessions DROP COLUMN prompted_at;
