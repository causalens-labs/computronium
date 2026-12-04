-- name: InsertAdmin :one
INSERT INTO admin_credentials (id, name, token_hash) VALUES ($1, $2, $3) RETURNING *;

-- name: UpsertAdmin :one
INSERT INTO admin_credentials (id, name, token_hash) VALUES ($1, $2, $3)
ON CONFLICT (name) DO UPDATE SET token_hash = excluded.token_hash
RETURNING *;

-- name: GetAdminByHash :one
SELECT * FROM admin_credentials WHERE token_hash = $1;

-- name: ListAdmins :many
SELECT id, name, created_at FROM admin_credentials ORDER BY name;

-- name: DeleteAdmin :execrows
DELETE FROM admin_credentials WHERE id = $1;

-- name: InsertGroup :one
INSERT INTO bucket_groups (
    id, name, tenant_id, max_bytes, max_buckets, bucket_max_latest_bytes, bucket_max_version_bytes,
    bucket_max_files, bucket_max_file_size, bucket_max_versions, bucket_max_depth, eviction, allow_patterns, forbid_patterns
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
RETURNING *;

-- name: GetGroup :one
SELECT * FROM bucket_groups WHERE name = $1;

-- name: LockGroup :one
SELECT * FROM bucket_groups WHERE id = $1 FOR UPDATE;

-- name: ListGroups :many
SELECT * FROM bucket_groups WHERE name > sqlc.arg(after)::text ORDER BY name LIMIT sqlc.arg(page_limit)::int;

-- name: UpdateGroup :one
UPDATE bucket_groups SET
    max_bytes = COALESCE(sqlc.narg(max_bytes), max_bytes),
    max_buckets = COALESCE(sqlc.narg(max_buckets), max_buckets),
    bucket_max_latest_bytes = COALESCE(sqlc.narg(bucket_max_latest_bytes), bucket_max_latest_bytes),
    bucket_max_version_bytes = COALESCE(sqlc.narg(bucket_max_version_bytes), bucket_max_version_bytes),
    bucket_max_files = COALESCE(sqlc.narg(bucket_max_files), bucket_max_files),
    bucket_max_file_size = COALESCE(sqlc.narg(bucket_max_file_size), bucket_max_file_size),
    bucket_max_versions = COALESCE(sqlc.narg(bucket_max_versions), bucket_max_versions),
    bucket_max_depth = COALESCE(sqlc.narg(bucket_max_depth), bucket_max_depth),
    eviction = COALESCE(sqlc.narg(eviction), eviction),
    allow_patterns = COALESCE(sqlc.narg(allow_patterns)::text[], allow_patterns),
    forbid_patterns = COALESCE(sqlc.narg(forbid_patterns)::text[], forbid_patterns)
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: DeleteGroup :exec
DELETE FROM bucket_groups WHERE id = $1;

-- name: CountBuckets :one
SELECT count(*) FROM buckets WHERE group_id = $1;

-- name: InsertBucket :one
INSERT INTO buckets (id, group_id, name) VALUES ($1, $2, $3) RETURNING *;

-- name: GetBucket :one
SELECT * FROM buckets WHERE group_id = $1 AND name = $2;

-- name: GetBucketForUpdate :one
SELECT * FROM buckets WHERE group_id = $1 AND name = $2 FOR UPDATE;

-- name: LockBucket :one
SELECT * FROM buckets WHERE id = $1 FOR UPDATE;

-- name: AddBucketUsage :exec
UPDATE buckets SET
    latest_bytes = latest_bytes + sqlc.arg(latest_bytes), version_bytes = version_bytes + sqlc.arg(version_bytes),
    files = files + sqlc.arg(files), last_written_at = clock_timestamp(), last_used_at = clock_timestamp()
WHERE id = sqlc.arg(id);

-- name: TouchBucket :exec
UPDATE buckets SET last_used_at = clock_timestamp() WHERE id = $1;

-- name: SetBucketUsage :exec
UPDATE buckets SET latest_bytes = $2, version_bytes = $3, files = $4 WHERE id = $1;

-- name: ActiveBuckets :many
SELECT id, group_id FROM buckets WHERE last_written_at > $1;

-- name: DBNow :one
SELECT clock_timestamp()::timestamptz;

-- name: SetGroupBytes :one
UPDATE bucket_groups SET bytes = (SELECT COALESCE(sum(latest_bytes + version_bytes), 0) FROM buckets WHERE group_id = $1) WHERE id = $1 RETURNING *;

-- name: TryLockGroupEviction :one
-- Takes the group's eviction lock until the transaction ends; false when another process holds it.
SELECT pg_try_advisory_xact_lock(hashtextextended('satchelfs-evict-' || $1::uuid::text, 0))::bool;

-- name: BucketsLeastRecentlyUsed :many
SELECT * FROM buckets WHERE group_id = $1 ORDER BY last_used_at, id;

-- name: ListBuckets :many
SELECT * FROM buckets WHERE group_id = $1 AND name > sqlc.arg(after)::text ORDER BY name LIMIT sqlc.arg(page_limit)::int;

-- name: DeleteBucket :exec
DELETE FROM buckets WHERE id = $1;

-- name: InsertEntry :one
INSERT INTO entries (id, bucket_id, group_id, parent_id, name, is_dir) VALUES ($1, $2, $3, $4, $5, $6) RETURNING *;

-- name: GetRoot :one
SELECT * FROM entries WHERE bucket_id = $1 AND parent_id IS NULL;

-- name: GetChild :one
SELECT * FROM entries WHERE parent_id = $1 AND name = $2;

-- name: GetChildFolded :one
SELECT * FROM entries WHERE parent_id = $1 AND fold_name(name) = fold_name(sqlc.arg(name)::text);

-- name: ListChildren :many
-- Directories first, then files, each by name; the (after_is_file, after_name) keyset resumes after a row.
SELECT * FROM entries
WHERE parent_id = sqlc.arg(parent_id)
  AND (NOT is_dir, name) > (sqlc.arg(after_is_file)::bool, sqlc.arg(after_name)::text)
  AND (sqlc.arg(include_deleted)::bool OR is_dir OR NOT deleted)
ORDER BY is_dir DESC, name LIMIT sqlc.arg(page_limit)::int;

-- name: CountChildren :one
SELECT count(*) FROM entries WHERE parent_id = $1;

-- name: CountLiveChildren :one
SELECT count(*) FROM entries WHERE parent_id = $1 AND (is_dir OR NOT deleted);

-- name: DeletedChildren :many
SELECT * FROM entries WHERE parent_id = $1 AND NOT is_dir AND deleted;

-- name: SetEntryLatest :exec
-- A new latest is a use of the file.
UPDATE entries SET latest_num = $2, latest_size = $3, latest_sha256 = $4, deleted = $5, updated_at = now(), used_at = now() WHERE id = $1;

-- name: TouchEntry :exec
-- Marks a read; rows used within the last hour (touchEvery in Go) are left alone, so reads rarely write.
UPDATE entries SET used_at = now() WHERE id = $1 AND used_at < now() - interval '1 hour';

-- name: LeastRecentlyUsedFiles :many
-- The group's live files unused since before, least recently used first (at most row_limit), until their bytes reach need.
SELECT o.id, o.bucket_id FROM (
    SELECT l.id, l.bucket_id, l.latest_size, sum(l.latest_size) OVER (ORDER BY l.used_at, l.id) AS running
    FROM (
        SELECT f.id, f.bucket_id, f.latest_size, f.used_at FROM entries f
        WHERE f.group_id = sqlc.arg(group_id) AND NOT f.is_dir AND NOT f.deleted AND f.used_at < sqlc.arg(before)::timestamptz
        ORDER BY f.used_at, f.id LIMIT sqlc.arg(row_limit)::int
    ) l
) o WHERE o.running - o.latest_size < sqlc.arg(need)::bigint
ORDER BY o.running;

-- name: GetEvictableFile :one
-- The file if it is still live and unused since before.
SELECT * FROM entries WHERE id = $1 AND bucket_id = $2 AND NOT is_dir AND NOT deleted AND used_at < sqlc.arg(before)::timestamptz;

-- name: EntryAncestors :many
-- The entry's parent chain up to the root, nearest first.
WITH RECURSIVE chain AS (
    SELECT a.id, a.parent_id, a.name, 1 AS depth FROM entries a WHERE a.id = (SELECT c.parent_id FROM entries c WHERE c.id = $1)
    UNION ALL
    SELECT e.id, e.parent_id, e.name, chain.depth + 1 FROM entries e JOIN chain ON e.id = chain.parent_id
)
SELECT id, parent_id, name FROM chain ORDER BY depth;

-- name: MoveEntry :exec
UPDATE entries SET parent_id = $2, name = $3, updated_at = now() WHERE id = $1;

-- name: DeleteEntry :exec
DELETE FROM entries WHERE id = $1;

-- name: DeleteChildren :exec
DELETE FROM entries WHERE parent_id = $1;

-- name: SubtreeHeight :one
WITH RECURSIVE tree AS (
    SELECT a.id, 0 AS depth FROM entries a WHERE a.id = $1
    UNION ALL
    SELECT e.id, t.depth + 1 FROM entries e JOIN tree t ON e.parent_id = t.id
)
SELECT COALESCE(max(depth), 0)::int FROM tree;

-- name: IsDescendant :one
WITH RECURSIVE chain AS (
    SELECT a.id AS node_id, a.parent_id AS up_id FROM entries a WHERE a.id = sqlc.arg(candidate)
    UNION ALL
    SELECT e.id, e.parent_id FROM entries e JOIN chain ON e.id = chain.up_id
)
SELECT count(*) > 0 AS found FROM entries t JOIN chain ON t.id = chain.node_id WHERE t.id = sqlc.arg(ancestor);

-- name: InsertVersion :one
INSERT INTO versions (id, entry_id, bucket_id, num, size, sha256) VALUES ($1, $2, $3, $4, $5, $6) RETURNING *;

-- name: SupersedeVersion :exec
-- Marks a live file's latest as garbage; a row that already is keeps its time.
UPDATE versions SET superseded_at = clock_timestamp() WHERE entry_id = $1 AND num = $2 AND superseded_at IS NULL;

-- name: EvictOldestGarbage :many
-- Deletes the bucket's oldest garbage rows (at most row_limit) until their bytes reach need.
WITH oldest AS (
    SELECT o.id, o.size, sum(o.size) OVER (ORDER BY o.superseded_at, o.id) AS running
    FROM (
        SELECT g.id, g.size, g.superseded_at FROM versions g
        WHERE g.bucket_id = sqlc.arg(bucket_id) AND g.superseded_at IS NOT NULL
        ORDER BY g.superseded_at, g.id LIMIT sqlc.arg(row_limit)::int
    ) o
)
DELETE FROM versions v USING oldest
WHERE v.id = oldest.id AND oldest.running - oldest.size < sqlc.arg(need)::bigint
RETURNING v.id, v.entry_id, v.size;

-- name: DeleteEmptyDeletedEntries :exec
-- Removes deleted files none of whose versions remain.
DELETE FROM entries e WHERE e.id = ANY(sqlc.arg(ids)::uuid[]) AND e.deleted
  AND NOT EXISTS (SELECT 1 FROM versions v WHERE v.entry_id = e.id);

-- name: GetVersion :one
SELECT * FROM versions WHERE entry_id = $1 AND num = $2;

-- name: ListVersions :many
SELECT * FROM versions WHERE entry_id = sqlc.arg(entry_id) AND num < sqlc.arg(before_num)::int
ORDER BY num DESC LIMIT sqlc.arg(page_limit)::int;

-- name: EntryVersions :many
SELECT * FROM versions WHERE entry_id = $1 ORDER BY num;

-- name: DeleteVersions :exec
DELETE FROM versions WHERE id = ANY(sqlc.arg(ids)::uuid[]);

-- name: SubtreeVersionIDs :many
WITH RECURSIVE tree AS (
    SELECT a.id FROM entries a WHERE a.id = $1
    UNION ALL
    SELECT e.id FROM entries e JOIN tree t ON e.parent_id = t.id
)
SELECT v.id FROM versions v JOIN tree ON v.entry_id = tree.id;

-- name: ChildrenVersionIDs :many
WITH RECURSIVE tree AS (
    SELECT a.id FROM entries a WHERE a.parent_id = $1
    UNION ALL
    SELECT e.id FROM entries e JOIN tree t ON e.parent_id = t.id
)
SELECT v.id FROM versions v JOIN tree ON v.entry_id = tree.id;

-- name: SubtreeFileVersions :many
-- Per file below a subtree root with more than min_rows versions (and every deleted file), its versions in num order.
-- deleted_at is only meaningful for deleted files (updated_at is set when the delete lands).
WITH RECURSIVE tree AS (
    SELECT a.id FROM entries a WHERE a.id = sqlc.arg(root)
    UNION ALL
    SELECT e.id FROM entries e JOIN tree t ON e.parent_id = t.id
)
SELECT e.id AS entry_id, e.deleted, e.updated_at AS deleted_at,
    array_agg(v.id ORDER BY v.num)::uuid[] AS ids,
    array_agg(v.size ORDER BY v.num)::bigint[] AS sizes,
    array_agg(v.created_at ORDER BY v.num)::timestamptz[] AS ats
FROM tree JOIN entries e ON e.id = tree.id JOIN versions v ON v.entry_id = e.id
GROUP BY e.id
HAVING count(*) > sqlc.arg(min_rows)::int OR e.deleted;

-- name: CountBucketEntries :one
SELECT count(*) FROM entries WHERE bucket_id = $1;

-- name: ScanBucketUsage :one
-- The linear definition of the bucket counters.
SELECT
    COALESCE(sum(latest_size) FILTER (WHERE NOT is_dir AND NOT deleted), 0)::bigint AS latest_bytes,
    count(*) FILTER (WHERE parent_id IS NOT NULL AND (is_dir OR NOT deleted))::bigint AS files,
    COALESCE((
        SELECT sum(v.size) FROM versions v WHERE v.bucket_id = sqlc.arg(bucket_id) AND v.superseded_at IS NOT NULL
    ), 0)::bigint AS version_bytes
FROM entries WHERE bucket_id = sqlc.arg(bucket_id);

-- name: CountGarbageMismatches :one
-- Versions whose superseded_at disagrees with the entry's latest and deleted state; always 0.
SELECT count(*) FROM versions v JOIN entries e ON e.id = v.entry_id
WHERE v.bucket_id = $1 AND (v.superseded_at IS NULL) <> (NOT e.deleted AND v.num = e.latest_num);

-- name: SubtreeUsage :one
-- Same numbers as ScanBucketUsage, for the entry and everything below it.
WITH RECURSIVE tree AS (
    SELECT a.* FROM entries a WHERE a.id = $1
    UNION ALL
    SELECT e.* FROM entries e JOIN tree t ON e.parent_id = t.id
)
SELECT
    COALESCE(sum(latest_size) FILTER (WHERE NOT is_dir AND NOT deleted), 0)::bigint AS latest_bytes,
    count(*) FILTER (WHERE parent_id IS NOT NULL AND (is_dir OR NOT deleted))::bigint AS files,
    COALESCE((
        SELECT sum(v.size) FROM versions v JOIN tree t ON v.entry_id = t.id WHERE v.superseded_at IS NOT NULL
    ), 0)::bigint AS version_bytes
FROM tree;

-- name: InsertToken :one
INSERT INTO bucket_tokens (id, token_hash, group_id, bucket_id, can_write, expires_at) VALUES ($1, $2, $3, $4, $5, $6) RETURNING *;

-- name: GetTokenByHash :one
SELECT t.id, t.can_write, t.expires_at, t.revoked_at, t.group_id, g.name AS group_name, g.tenant_id, t.bucket_id, b.name AS bucket_name
FROM bucket_tokens t JOIN bucket_groups g ON g.id = t.group_id LEFT JOIN buckets b ON b.id = t.bucket_id
WHERE t.token_hash = $1;

-- name: RevokeToken :execrows
UPDATE bucket_tokens SET revoked_at = COALESCE(revoked_at, now()) WHERE id = $1;

-- name: ListTokens :many
SELECT t.id, t.can_write, t.expires_at, t.revoked_at, t.created_at, b.name AS bucket_name
FROM bucket_tokens t LEFT JOIN buckets b ON b.id = t.bucket_id
WHERE t.group_id = sqlc.arg(group_id) AND t.id > sqlc.arg(after)::uuid ORDER BY t.id LIMIT sqlc.arg(page_limit)::int;

-- name: InsertChange :exec
-- created_at is the transaction's now(), the same time the write stamps on the entry's updated_at.
INSERT INTO changes (bucket_id, op, path, to_path, sha256, size, version, created_at) VALUES ($1, $2, $3, $4, $5, $6, $7, now());

-- name: ListChanges :many
SELECT * FROM changes WHERE bucket_id = $1 AND seq > sqlc.arg(after)::bigint ORDER BY seq LIMIT sqlc.arg(page_limit)::int;

-- name: ChangesHead :one
-- The newest seq of the bucket's feed, or its floor when none remain.
SELECT GREATEST(b.changes_floor, COALESCE((SELECT max(c.seq) FROM changes c WHERE c.bucket_id = b.id), 0))::bigint AS head, b.changes_floor
FROM buckets b WHERE b.id = $1;

-- name: PruneChanges :exec
WITH gone AS (DELETE FROM changes c WHERE c.created_at < sqlc.arg(before)::timestamptz RETURNING c.bucket_id, c.seq)
UPDATE buckets b SET changes_floor = g.top FROM (SELECT bucket_id, max(seq) AS top FROM gone GROUP BY bucket_id) g WHERE b.id = g.bucket_id;

-- name: CountAdmins :one
SELECT COUNT(*) FROM admin_credentials;
