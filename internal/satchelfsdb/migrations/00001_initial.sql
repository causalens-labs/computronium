-- +goose Up
CREATE TABLE admin_credentials (
    id uuid PRIMARY KEY,
    name text NOT NULL UNIQUE,
    token_hash bytea NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now()
);

-- Limits live on the group; the bucket_* ones apply to each bucket in it.
CREATE TABLE bucket_groups (
    id uuid PRIMARY KEY,
    name text NOT NULL UNIQUE,
    tenant_id uuid NOT NULL,
    max_bytes bigint NOT NULL CHECK (max_bytes > 0),
    max_buckets integer NOT NULL CHECK (max_buckets > 0),
    bucket_max_latest_bytes bigint NOT NULL CHECK (bucket_max_latest_bytes > 0),
    bucket_max_version_bytes bigint NOT NULL CHECK (bucket_max_version_bytes >= 0),
    bucket_max_files integer NOT NULL CHECK (bucket_max_files > 0),
    bucket_max_file_size bigint NOT NULL CHECK (bucket_max_file_size > 0),
    bucket_max_versions integer NOT NULL CHECK (bucket_max_versions > 0),
    bucket_max_depth integer NOT NULL CHECK (bucket_max_depth > 0),
    -- What may be deleted to make room: prune frees garbage versions; purge and lru also free garbage first,
    -- then purge empties least recently used buckets and lru deletes least recently used files.
    eviction text NOT NULL DEFAULT 'refuse' CHECK (eviction IN ('refuse', 'prune', 'purge', 'lru')),
    allow_patterns text[] NOT NULL DEFAULT '{}',
    forbid_patterns text[] NOT NULL DEFAULT '{}',
    -- Soft usage: the reconciler sums the buckets' counters, so it lags writes by one interval.
    bytes bigint NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now()
);

-- The row lock serializes a bucket's writers; the counters are kept exact by them and recomputed by the reconciler.
-- latest_bytes: live files' latest sizes; version_bytes: all versions but live files' latest; files: live files and directories, root excluded.
CREATE TABLE buckets (
    id uuid PRIMARY KEY,
    group_id uuid NOT NULL REFERENCES bucket_groups(id) ON DELETE RESTRICT,
    name text NOT NULL,
    latest_bytes bigint NOT NULL DEFAULT 0,
    version_bytes bigint NOT NULL DEFAULT 0,
    files bigint NOT NULL DEFAULT 0,
    last_written_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    -- Set by every write and by touch; purge eviction takes the least recently used buckets first.
    last_used_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    -- The highest seq pruned from the bucket's change feed; a cursor below it missed changes.
    changes_floor bigint NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (group_id, name),
    -- Target of entries' composite FK, which keeps an entry's group_id equal to its bucket's.
    UNIQUE (id, group_id)
);

-- ASCII-only case folding: names must stay unique on case-insensitive disks (macOS), without locale rules.
-- +goose StatementBegin
CREATE FUNCTION fold_name(name text) RETURNS text LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE
RETURN translate(name, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz');
-- +goose StatementEnd

-- A bucket's tree: one root (no parent, empty name) and files and directories below it.
-- A file's latest_* mirror its newest version; deleted hides the file but keeps that version.
CREATE TABLE entries (
    id uuid PRIMARY KEY,
    bucket_id uuid NOT NULL,
    -- Denormalized from the bucket so a group's files in used_at order are one index range.
    group_id uuid NOT NULL,
    parent_id uuid REFERENCES entries(id) ON DELETE CASCADE,
    name text NOT NULL,
    is_dir boolean NOT NULL,
    latest_num integer NOT NULL DEFAULT 0,
    latest_size bigint NOT NULL DEFAULT 0,
    latest_sha256 text NOT NULL DEFAULT '',
    deleted boolean NOT NULL DEFAULT false,
    updated_at timestamptz NOT NULL DEFAULT now(),
    -- A file's last content use: set by every new version, and by reads when over an hour old. Directories keep their creation time.
    used_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (parent_id, name),
    FOREIGN KEY (bucket_id, group_id) REFERENCES buckets(id, group_id) ON DELETE CASCADE
);
-- Siblings differing only in ASCII case would collide in a local mirror.
CREATE UNIQUE INDEX entries_folded_name ON entries (parent_id, fold_name(name));
CREATE UNIQUE INDEX entries_one_root ON entries (bucket_id) WHERE parent_id IS NULL;
CREATE INDEX entries_bucket ON entries (bucket_id);
-- lru eviction walks a group's live files least recently used first.
CREATE INDEX entries_lru ON entries (group_id, used_at, id) WHERE NOT is_dir AND NOT deleted;
CREATE INDEX buckets_last_written ON buckets (last_written_at);
CREATE INDEX buckets_last_used ON buckets (group_id, last_used_at);

-- Every row has bytes in the backend under the version id; a file keeps at most max_versions rows.
CREATE TABLE versions (
    id uuid PRIMARY KEY,
    entry_id uuid NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
    -- Denormalized from the entry so a bucket's garbage is one index range.
    bucket_id uuid NOT NULL REFERENCES buckets(id) ON DELETE CASCADE,
    num integer NOT NULL,
    size bigint NOT NULL,
    sha256 text NOT NULL,
    -- clock_timestamp so created_at follows the bucket-lock order of writes.
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    -- NULL exactly while this is a live file's latest; otherwise garbage (an older version, or a deleted file's latest) since then.
    superseded_at timestamptz,
    UNIQUE (entry_id, num)
);
CREATE INDEX versions_garbage ON versions (bucket_id, superseded_at) WHERE superseded_at IS NOT NULL;

CREATE TABLE bucket_tokens (
    id uuid PRIMARY KEY,
    token_hash bytea NOT NULL UNIQUE,
    group_id uuid NOT NULL REFERENCES bucket_groups(id) ON DELETE CASCADE,
    bucket_id uuid REFERENCES buckets(id) ON DELETE CASCADE,
    can_write boolean NOT NULL,
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX bucket_tokens_group ON bucket_tokens (group_id, id);

-- The change feed: one row per visible change to a bucket's tree, in commit order (writers hold the bucket lock).
CREATE TABLE changes (
    -- Global and increasing; a bucket's rows in seq order are its commit order. The feed cursor is bucket id plus seq.
    seq bigserial PRIMARY KEY,
    bucket_id uuid NOT NULL REFERENCES buckets(id) ON DELETE CASCADE,
    -- put: a file got a new latest version (write, copy, restore); mkdir: an explicit directory create;
    -- delete: a file, or a directory with everything below it, is gone (delete or purge); rename: path moved to to_path.
    op text NOT NULL CHECK (op IN ('put', 'mkdir', 'delete', 'rename')),
    -- The entry the op acts on: the file put, the directory made, the entry deleted, the rename's source; '' is the bucket root (a whole-bucket purge).
    path text NOT NULL,
    -- Only for rename: the destination, replacing a file there; '' otherwise.
    to_path text NOT NULL DEFAULT '',
    -- Only for put: the new latest version's hash, size and number, so a reader can fetch exactly that version; zero values otherwise.
    sha256 text NOT NULL DEFAULT '',
    size bigint NOT NULL DEFAULT 0,
    version integer NOT NULL DEFAULT 0,
    -- Pruning drops rows older than SATCHELFS_CHANGES_RETENTION and raises buckets.changes_floor.
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    -- '' and 0 stand for "not this op's column", like the rest of the schema; these keep each op's shape.
    CHECK ((op = 'rename') = (to_path <> '')),
    CHECK ((op = 'put') = (sha256 <> '' AND version > 0)),
    CHECK (op = 'put' OR size = 0),
    CHECK (path <> '' OR op = 'delete')
);
CREATE INDEX changes_bucket ON changes (bucket_id, seq);
CREATE INDEX changes_created ON changes (created_at);
