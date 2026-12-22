-- name: UpsertAdmin :exec
-- The bootstrap admin from config, by name, so a changed token replaces the old one.
INSERT INTO admins (id, name, token_hash, created_at) VALUES (?, ?, ?, ?)
ON CONFLICT (name) DO UPDATE SET token_hash = excluded.token_hash;

-- name: InsertAdmin :one
INSERT INTO admins (id, name, token_hash, created_at) VALUES (?, ?, ?, ?) RETURNING *;

-- name: GetAdminByHash :one
SELECT * FROM admins WHERE token_hash = ?;

-- name: ListAdmins :many
SELECT * FROM admins ORDER BY name;

-- name: DeleteAdmin :execrows
DELETE FROM admins WHERE id = ?;

-- name: InsertImage :one
INSERT INTO images (id, base_image, build_argv, build_timeout_ms, cpu, memory_bytes, disk_bytes, replicas, state, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'unbuilt', sqlc.arg(now), sqlc.arg(now)) RETURNING *;

-- name: UpdateImageSpec :execrows
-- Resets the image to unbuilt when its build inputs change, guarded in one statement so no build or command starts between the
-- check and the edit; a sizing or build timeout change keeps its state, pack and build log.
UPDATE images SET base_image = sqlc.arg(base_image), build_argv = sqlc.arg(build_argv), build_timeout_ms = sqlc.arg(build_timeout_ms),
    cpu = sqlc.arg(cpu), memory_bytes = sqlc.arg(memory_bytes), disk_bytes = sqlc.arg(disk_bytes), replicas = sqlc.arg(replicas),
    state = CASE WHEN (base_image, build_argv) != (sqlc.arg(base_image), sqlc.arg(build_argv)) THEN 'unbuilt' ELSE state END,
    build_log = CASE WHEN (base_image, build_argv) != (sqlc.arg(base_image), sqlc.arg(build_argv)) THEN '' ELSE build_log END,
    error = CASE WHEN (base_image, build_argv) != (sqlc.arg(base_image), sqlc.arg(build_argv)) THEN '' ELSE error END, updated_at = sqlc.arg(now)
WHERE images.id = sqlc.arg(id) AND images.state IN ('unbuilt', 'ready', 'failed')
  AND NOT EXISTS (SELECT 1 FROM commands c WHERE c.image_id = images.id AND c.state = 'running');

-- name: RequestBuild :execrows
-- A ready image builds again only with no command running, as the build replaces the pack their VMs boot from.
UPDATE images SET state = 'queued', error = '', updated_at = sqlc.arg(now)
WHERE images.id = sqlc.arg(id) AND (images.state IN ('unbuilt', 'failed')
    OR images.state = 'ready' AND NOT EXISTS (SELECT 1 FROM commands c WHERE c.image_id = images.id AND c.state = 'running'));

-- name: StartBuild :execrows
-- Waits until the image's kept sandboxes are gone, as a build replaces the pack they booted from.
UPDATE images SET state = 'building', build = build + 1, updated_at = sqlc.arg(now)
WHERE images.id = sqlc.arg(id) AND images.state = 'queued' AND NOT EXISTS (SELECT 1 FROM sandboxes s WHERE s.image_id = images.id);

-- name: GetImage :one
SELECT * FROM images WHERE id = ?;

-- name: ListImages :many
-- A host holds few images, so the list is not paginated (ADR 0010).
SELECT * FROM images ORDER BY id;

-- name: InUse :one
-- Capacity held by running commands and builds, each one VM of its image, and by kept sandboxes not busy until they are
-- gone: all of it while their VM runs, only their disk once stopped. A sandbox whose command is still recorded running
-- counts through it alone, so the moment between idling and ending never counts a VM twice.
SELECT CAST(COALESCE(SUM(vm.cpu), 0) AS INTEGER) AS cpu,
       CAST(COALESCE(SUM(vm.memory_bytes), 0) AS INTEGER) AS memory_bytes,
       CAST(COALESCE(SUM(vm.disk_bytes), 0) AS INTEGER) AS disk_bytes
FROM (SELECT i.cpu, i.memory_bytes, i.disk_bytes FROM commands c JOIN images i ON i.id = c.image_id WHERE c.state = 'running'
      UNION ALL
      SELECT cpu, memory_bytes, disk_bytes FROM images WHERE state = 'building'
      UNION ALL
      SELECT running * cpu, running * memory_bytes, disk_bytes FROM sandboxes sb WHERE state != 'busy'
        AND NOT EXISTS (SELECT 1 FROM commands c WHERE c.sandbox_id = sb.id AND c.state = 'running')) AS vm;

-- name: QueuedImages :many
-- Oldest first, as the queue builds them; ids may be the caller's, so they do not order.
SELECT * FROM images WHERE state = 'queued' ORDER BY created_at, id;

-- name: FinishImageBuild :exec
-- Only a build in progress ends, so an image that moved on keeps its state.
UPDATE images SET state = ?, build_log = ?, error = ?, pack_bytes = ?, updated_at = ? WHERE id = ? AND state IN ('queued', 'building');

-- name: FailInterruptedBuilds :exec
UPDATE images SET state = 'failed', error = ?, updated_at = ? WHERE state IN ('queued', 'building');

-- name: InsertCommand :one
INSERT INTO commands (id, image_id, spec, state, created_at) VALUES (?, ?, ?, 'queued', ?) RETURNING *;

-- name: GetCommand :one
SELECT * FROM commands WHERE id = ?;

-- name: ActiveCommands :many
-- Open commands and those ended at or after ended_since; unordered, so SQLite reads both partial indexes.
SELECT * FROM commands WHERE state IN ('queued', 'running') OR ended_at >= sqlc.arg(ended_since);

-- name: ListImageCommands :many
SELECT * FROM commands WHERE image_id = sqlc.arg(image_id) AND id > sqlc.arg(after) ORDER BY id LIMIT sqlc.arg(lim);

-- name: RunningPerImage :many
-- VMs per image: running commands and kept sandboxes not busy whose VM runs, counted once as InUse does.
SELECT vm.image_id, COUNT(*) AS running
FROM (SELECT image_id FROM commands WHERE state = 'running'
      UNION ALL
      SELECT image_id FROM sandboxes sb WHERE state != 'busy' AND running = 1
        AND NOT EXISTS (SELECT 1 FROM commands c WHERE c.sandbox_id = sb.id AND c.state = 'running')) AS vm
GROUP BY vm.image_id;

-- name: RunningCommandIDs :many
SELECT id FROM commands WHERE state = 'running';

-- name: QueuedCommands :many
-- Oldest first across images, as the queue starts them; ids may be the caller's, so they do not order.
SELECT * FROM commands WHERE state = 'queued' ORDER BY created_at, id;

-- name: StartCommand :execrows
UPDATE commands SET state = 'running', started_at = sqlc.arg(now), sandbox_id = sqlc.arg(sandbox_id),
    build = (SELECT i.build FROM images i WHERE i.id = commands.image_id)
WHERE commands.id = sqlc.arg(id) AND commands.state = 'queued'
  AND EXISTS (SELECT 1 FROM images i WHERE i.id = commands.image_id AND i.state = 'ready');

-- name: EndCommand :execrows
-- Moves an open command to its terminal state; a command that already ended keeps how it ended.
UPDATE commands SET state = sqlc.arg(state), status = sqlc.arg(status), error = sqlc.arg(error), ended_at = sqlc.arg(now)
WHERE id = sqlc.arg(id) AND state IN ('queued', 'running');

-- name: RequestCancel :execrows
UPDATE commands SET cancel_requested = 1 WHERE id = ? AND state = 'running';

-- name: LoseOpenCommands :exec
UPDATE commands SET state = 'lost', error = sqlc.arg(error), ended_at = sqlc.arg(now) WHERE state IN ('queued', 'running');

-- name: CancelQueued :execrows
UPDATE commands SET state = 'cancelled', cancel_requested = 1, ended_at = sqlc.arg(now) WHERE id = sqlc.arg(id) AND state = 'queued';

-- name: MarkImageDeleting :execrows
-- Guarded in one statement, so no command can be queued between the check and the mark.
UPDATE images SET state = 'deleting', updated_at = sqlc.arg(now)
WHERE images.id = sqlc.arg(id) AND images.state IN ('unbuilt', 'ready', 'failed')
  AND NOT EXISTS (SELECT 1 FROM commands c WHERE c.image_id = images.id AND c.state IN ('queued', 'running'));

-- name: DeletingImageIDs :many
SELECT id FROM images WHERE state = 'deleting' ORDER BY id;

-- name: CountAdmins :one
SELECT COUNT(*) FROM admins;

-- name: EndedImageCommandIDs :many
SELECT id FROM commands WHERE image_id = ? AND state NOT IN ('queued', 'running');

-- name: DeleteEndedImageCommands :exec
DELETE FROM commands WHERE image_id = ? AND state NOT IN ('queued', 'running');

-- name: DeleteImage :exec
-- Fails on the foreign key while a command of the image is still open; the sweeper retries.
DELETE FROM images WHERE id = ?;

-- name: ExpiredCommandIDs :many
SELECT id FROM commands WHERE ended_at < ? ORDER BY ended_at LIMIT 1000;

-- name: DeleteCommand :exec
DELETE FROM commands WHERE id = ?;

-- name: IdleByKey :many
SELECT * FROM sandboxes WHERE key = ? AND state IN ('standby', 'stopping', 'stopped') ORDER BY id;

-- name: InsertBusySandbox :exec
-- A kept command's fresh VM, of its image's current build.
INSERT INTO sandboxes (id, key, image_id, build, cpu, memory_bytes, disk_bytes, binding, escalation, escalated_until, state, created_at, last_used, booted_at, runs, runs_since_boot)
SELECT sqlc.arg(id), sqlc.arg(key), i.id, i.build, i.cpu, i.memory_bytes, i.disk_bytes, sqlc.arg(binding), sqlc.narg(escalation), sqlc.narg(escalated_until),
    'busy', sqlc.arg(now), sqlc.arg(now), sqlc.arg(now), 1, 1
FROM images i WHERE i.id = sqlc.arg(image_id);

-- name: ClaimIdle :execrows
-- Hands an idle sandbox, standby or stopped as planned, to a command, unless it expired or its image moved on (a new
-- build or size) meanwhile, bound to the command's escalation, counting the run. booted_at is set when it boots again:
-- stopped, or rebound to another escalation, which restarts it; runs_since_boot then starts over.
UPDATE sandboxes SET state = 'busy', running = 1, last_used = sqlc.arg(now), expires_at = NULL,
    booted_at = COALESCE(sqlc.narg(booted_at), sandboxes.booted_at),
    runs = sandboxes.runs + 1,
    runs_since_boot = CASE WHEN sqlc.narg(booted_at) IS NULL THEN sandboxes.runs_since_boot + 1 ELSE 1 END,
    escalation = sqlc.narg(escalation), escalated_until = sqlc.narg(escalated_until)
WHERE sandboxes.id = sqlc.arg(id) AND sandboxes.state = sqlc.arg(state) AND sandboxes.expires_at > sqlc.arg(now)
  AND EXISTS (SELECT 1 FROM images i WHERE i.id = sandboxes.image_id AND i.state = 'ready' AND i.build = sandboxes.build
    AND (i.cpu, i.memory_bytes, i.disk_bytes) = (sandboxes.cpu, sandboxes.memory_bytes, sandboxes.disk_bytes));

-- name: DisplaceIdle :execrows
-- Retires the key's idle sandbox, so another can idle under the key.
UPDATE sandboxes SET state = 'removing' WHERE key = ? AND state IN ('standby', 'stopped');

-- name: IdleSandbox :one
-- A busy sandbox idles as standby, or as stopping when its escalation ended, so its credentials' values go at once.
UPDATE sandboxes SET last_used = sqlc.arg(now), expires_at = sqlc.arg(expires_at),
    state = CASE WHEN escalated_until IS NOT NULL AND escalated_until <= sqlc.arg(now) THEN 'stopping' ELSE 'standby' END
WHERE id = sqlc.arg(id) AND state = 'busy'
RETURNING state;

-- name: RetireIdle :execrows
UPDATE sandboxes SET state = 'removing' WHERE id = ? AND state IN ('standby', 'stopped');

-- name: StopEscalatedStandbys :execrows
-- Stops the standbys whose escalation ended, so their credentials' values go with the VM's start.
UPDATE sandboxes SET state = 'stopping' WHERE state = 'standby' AND escalated_until <= sqlc.arg(now);

-- name: StopStandby :execrows
UPDATE sandboxes SET state = 'stopping' WHERE id = ? AND state = 'standby';

-- name: FinishStop :exec
-- A stopped sandbox idles on, unless a later-ending one of its key took its place meanwhile.
UPDATE sandboxes SET running = 0, state = CASE
    WHEN EXISTS (SELECT 1 FROM sandboxes o WHERE o.key = sandboxes.key AND o.state IN ('standby', 'stopped')) THEN 'removing'
    ELSE 'stopped' END
WHERE sandboxes.id = sqlc.arg(id) AND sandboxes.state = 'stopping';

-- name: FailStop :exec
UPDATE sandboxes SET state = 'removing' WHERE id = ? AND state = 'stopping';

-- name: ReleasableSandboxes :many
-- Kept sandboxes not busy, least recently used first: the ones to evict for room, and those already being released.
SELECT * FROM sandboxes WHERE state != 'busy' ORDER BY last_used, id;

-- name: ListSandboxes :many
-- Each holds host resources, so capacity keeps the list small and it is not paginated (ADR 0010).
SELECT * FROM sandboxes ORDER BY id;

-- name: GetSandbox :one
SELECT * FROM sandboxes WHERE id = ?;

-- name: RetireSandboxes :execrows
-- Retires idle sandboxes past their expiry or off their image's ready build or size, and busy ones no running command holds.
UPDATE sandboxes SET state = 'removing'
WHERE (state IN ('standby', 'stopped') AND (expires_at <= sqlc.arg(now)
    OR NOT EXISTS (SELECT 1 FROM images i WHERE i.id = sandboxes.image_id AND i.state = 'ready' AND i.build = sandboxes.build
      AND (i.cpu, i.memory_bytes, i.disk_bytes) = (sandboxes.cpu, sandboxes.memory_bytes, sandboxes.disk_bytes))))
  OR (state = 'busy' AND NOT EXISTS (SELECT 1 FROM commands c WHERE c.sandbox_id = sandboxes.id AND c.state = 'running'));

-- name: StoppingSandboxIDs :many
SELECT id FROM sandboxes WHERE state = 'stopping' ORDER BY id;

-- name: RemovingSandboxIDs :many
SELECT id FROM sandboxes WHERE state = 'removing' ORDER BY id;

-- name: DeleteSandbox :exec
-- Never an idle one: only a busy one whose command could not keep it, or a removing one once its VM is gone.
DELETE FROM sandboxes WHERE id = ? AND state IN ('busy', 'removing');

-- name: DeleteAllSandboxes :exec
DELETE FROM sandboxes;

-- name: CountImageSandboxes :one
SELECT COUNT(*) FROM sandboxes WHERE image_id = ?;
