-- +goose Up
-- One row per entry of the bucket this mount knows of; a file's bytes land in latest/<path> first, then its local columns.
CREATE TABLE entries (
    path TEXT PRIMARY KEY,
    -- 1 for a directory, which has no bytes: its hash, size and version columns stay empty.
    is_dir INTEGER NOT NULL DEFAULT 0 CHECK (is_dir IN (0, 1)),
    -- The node's latest version as this mount last saw it; 0 and '' before the node has the file.
    server_version INTEGER NOT NULL DEFAULT 0,
    server_sha TEXT NOT NULL DEFAULT '',
    -- Its size and modified time (unix nanos), for listings while offline; 0 for a directory.
    server_size INTEGER NOT NULL DEFAULT 0,
    server_modified_ns INTEGER NOT NULL DEFAULT 0,
    -- Node hash a local edit started from; '' for a file not yet on the node.
    base_sha TEXT NOT NULL DEFAULT '',
    -- Hash of latest/<path> when clean; '' while dirty or not downloaded.
    local_sha TEXT NOT NULL DEFAULT '',
    -- Of latest/<path> when its local columns were written, so a file replaced without its row is not trusted.
    size INTEGER NOT NULL DEFAULT 0,
    mtime_ns INTEGER NOT NULL DEFAULT 0,
    state TEXT NOT NULL DEFAULT 'clean' CHECK (state IN ('clean', 'dirty')),
    CHECK (is_dir = 0 OR (server_sha = '' AND local_sha = '' AND state = 'clean'))
);

CREATE TABLE meta (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL
);
