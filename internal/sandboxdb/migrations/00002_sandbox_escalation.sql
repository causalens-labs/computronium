-- +goose Up
-- A kept sandbox's escalation, extra egress and credentials a command bound it to until escalated_until: an HMAC like
-- binding's, null when it has none. A command differing only in it rebinds the VM in place, keeping its disk.
ALTER TABLE sandboxes ADD COLUMN escalation BLOB CHECK (escalation IS NULL OR length(escalation) = 32);
ALTER TABLE sandboxes ADD COLUMN escalated_until TEXT CHECK ((escalation IS NULL) = (escalated_until IS NULL));

-- +goose Down
ALTER TABLE sandboxes DROP COLUMN escalated_until;
ALTER TABLE sandboxes DROP COLUMN escalation;
