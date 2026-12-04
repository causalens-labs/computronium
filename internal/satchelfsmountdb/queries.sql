-- name: GetEntry :one
SELECT * FROM entries WHERE path = ?;

-- name: UpsertEntry :exec
-- Writes a file's local columns, keeping what the node had.
INSERT INTO entries (path, is_dir, base_sha, local_sha, size, mtime_ns, state) VALUES (?, 0, ?, ?, ?, ?, ?)
ON CONFLICT (path) DO UPDATE SET is_dir = 0, base_sha = excluded.base_sha, local_sha = excluded.local_sha,
    size = excluded.size, mtime_ns = excluded.mtime_ns, state = excluded.state;

-- name: UpsertServer :exec
-- Writes what the node has at path, keeping the local columns; a directory clears them.
INSERT INTO entries (path, is_dir, server_version, server_sha, server_size, server_modified_ns) VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (path) DO UPDATE SET is_dir = excluded.is_dir, server_version = excluded.server_version, server_sha = excluded.server_sha,
    server_size = excluded.server_size, server_modified_ns = excluded.server_modified_ns,
    base_sha = iif(excluded.is_dir, '', base_sha), local_sha = iif(excluded.is_dir, '', local_sha),
    size = iif(excluded.is_dir, 0, size), mtime_ns = iif(excluded.is_dir, 0, mtime_ns)
WHERE excluded.is_dir = 0 OR entries.state = 'clean';

-- name: InsertDir :exec
-- A parent directory the node made implicitly; an existing row stays.
INSERT INTO entries (path, is_dir) VALUES (?, 1) ON CONFLICT (path) DO NOTHING;

-- name: ListDirty :many
SELECT * FROM entries WHERE state = 'dirty' ORDER BY path;

-- name: DeleteTree :exec
-- Removes the row at path and every row below it.
DELETE FROM entries WHERE path = sqlc.arg(path) OR substr(path, 1, length(sqlc.arg(path)) + 1) = sqlc.arg(path) || '/';

-- name: MoveTree :exec
UPDATE entries SET path = sqlc.arg(dst) || substr(path, length(CAST(sqlc.arg(src) AS TEXT)) + 1)
WHERE path = sqlc.arg(src) OR substr(path, 1, length(CAST(sqlc.arg(src) AS TEXT)) + 1) = sqlc.arg(src) || '/';

-- name: GetMeta :one
SELECT value FROM meta WHERE key = ?;

-- name: SetMeta :exec
INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value;

-- name: ListEntries :many
SELECT * FROM entries ORDER BY path;

-- name: ListChildren :many
-- The rows directly inside a directory: lo and hi bound the paths below it, and the rest of the path has no '/'.
SELECT * FROM entries WHERE path > sqlc.arg(lo) AND path < sqlc.arg(hi) AND instr(substr(path, length(sqlc.arg(lo)) + 1), '/') = 0 ORDER BY path;
