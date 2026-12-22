-- +goose Up
-- How many commands a kept sandbox's VM took: in all, and since it last booted (booted_at). A row exists only once a
-- command took it, so both are at least 1; no row needs a value as the service deletes them all at start.
ALTER TABLE sandboxes ADD COLUMN runs INTEGER NOT NULL DEFAULT 1 CHECK (runs >= 1);
ALTER TABLE sandboxes ADD COLUMN runs_since_boot INTEGER NOT NULL DEFAULT 1 CHECK (runs_since_boot BETWEEN 1 AND runs);

-- +goose Down
ALTER TABLE sandboxes DROP COLUMN runs_since_boot;
ALTER TABLE sandboxes DROP COLUMN runs;
