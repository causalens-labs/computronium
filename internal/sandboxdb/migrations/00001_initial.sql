-- +goose Up
-- Admins hold the only credential kind; tokens are random, so a sha256 lookup needs no slow KDF.
CREATE TABLE admins (
    id TEXT PRIMARY KEY NOT NULL CHECK (length(id) = 36),
    name TEXT NOT NULL UNIQUE CHECK (length(name) BETWEEN 1 AND 100),
    token_hash BLOB NOT NULL UNIQUE CHECK (length(token_hash) = 32),
    created_at TEXT NOT NULL
) STRICT;

-- An image is a base OCI image plus one build command, packed into a VM image every command boots a copy of.
-- It is built on request; editing it resets it to unbuilt, and its next build replaces the pack.
-- Each of its commands holds (cpu, memory, disk) of the service's capacity while it runs, at most replicas at once.
CREATE TABLE images (
    id TEXT PRIMARY KEY NOT NULL CHECK (length(id) = 36),
    base_image TEXT NOT NULL CHECK (length(base_image) BETWEEN 1 AND 1000),
    build_argv TEXT NOT NULL CHECK (json_valid(build_argv) AND json_type(build_argv) = 'array'),
    build_timeout_ms INTEGER NOT NULL CHECK (build_timeout_ms > 0),
    cpu INTEGER NOT NULL CHECK (cpu > 0),
    memory_bytes INTEGER NOT NULL CHECK (memory_bytes > 0),
    disk_bytes INTEGER NOT NULL CHECK (disk_bytes > 0),
    replicas INTEGER NOT NULL CHECK (replicas > 0),
    -- queued: a build was requested and waits for capacity. deleting: its pack is being removed, then the row goes.
    state TEXT NOT NULL CHECK (state IN ('unbuilt', 'queued', 'building', 'ready', 'failed', 'deleting')),
    build INTEGER NOT NULL DEFAULT 0 CHECK (build >= 0), -- builds started, so the latest one's number
    build_log TEXT NOT NULL DEFAULT '', -- tail of the build's output
    error TEXT NOT NULL DEFAULT '', -- why the build failed
    pack_bytes INTEGER NOT NULL DEFAULT 0, -- size of the built pack
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
) STRICT;

-- A command runs setup, command and teardown once in a VM of an image, fresh unless its keep key's idle one; env is never stored.
CREATE TABLE commands (
    id TEXT PRIMARY KEY NOT NULL CHECK (length(id) = 36),
    image_id TEXT NOT NULL REFERENCES images(id),
    -- The phases' argv and timeouts, kill grace and log limit, as JSON; the job the agent gets minus its env.
    spec TEXT NOT NULL CHECK (json_valid(spec)),
    state TEXT NOT NULL CHECK (state IN ('queued', 'running', 'finished', 'cancelled', 'failed', 'lost')),
    cancel_requested INTEGER NOT NULL DEFAULT 0 CHECK (cancel_requested IN (0, 1)),
    -- The agent's status (each phase's result) once it reported; set for finished and for cancelled once started.
    status TEXT CHECK (status IS NULL OR json_valid(status)),
    error TEXT NOT NULL DEFAULT '', -- infrastructure failure for failed and lost
    created_at TEXT NOT NULL,
    started_at TEXT,
    build INTEGER, -- the image's build the command ran on, set when it starts
    ended_at TEXT,
    sandbox_id TEXT, -- the VM it runs in, set when it starts: its own id unless it is kept
    CHECK ((state IN ('queued', 'running')) = (ended_at IS NULL))
) STRICT;
CREATE INDEX commands_image ON commands(image_id, id);
CREATE INDEX commands_open ON commands(state, image_id, id) WHERE state IN ('queued', 'running');
CREATE INDEX commands_ended ON commands(ended_at) WHERE ended_at IS NOT NULL;

-- A kept sandbox is a VM a keyed command left for the next command of its key; unkept commands' VMs have no row.
-- busy: a command runs in it. standby: idle and running until expires_at. stopping: being stopped to make room.
-- stopped: stopped to make room, its disk kept until expires_at. removing: being deleted.
CREATE TABLE sandboxes (
    id TEXT PRIMARY KEY NOT NULL CHECK (length(id) = 36),
    key TEXT NOT NULL CHECK (length(key) BETWEEN 1 AND 200),
    image_id TEXT NOT NULL REFERENCES images(id),
    build INTEGER NOT NULL, -- the image's build it booted from, so a rebuilt image never reuses it
    cpu INTEGER NOT NULL,
    memory_bytes INTEGER NOT NULL,
    disk_bytes INTEGER NOT NULL,
    -- HMAC, under a key that dies with the process, of the egress and credentials it booted with; never the values.
    binding BLOB NOT NULL CHECK (length(binding) = 32),
    state TEXT NOT NULL CHECK (state IN ('busy', 'standby', 'stopping', 'stopped', 'removing')),
    -- Whether its VM runs, holding its cpu, memory and an image replica besides its disk; a removing one keeps its last.
    running INTEGER NOT NULL DEFAULT 1 CHECK (running IN (0, 1)),
    created_at TEXT NOT NULL,
    last_used TEXT NOT NULL, -- when a command last took or left it, so the least recently used is evicted first
    expires_at TEXT,
    CHECK ((state = 'busy') = (expires_at IS NULL)),
    CHECK (state = 'removing' OR (state = 'stopped') = (running = 0))
) STRICT;
-- One idle VM per key; a command of a key whose VM is busy boots another, and the later to end displaces the earlier.
CREATE UNIQUE INDEX sandboxes_idle_key ON sandboxes(key) WHERE state IN ('standby', 'stopped');
CREATE INDEX sandboxes_image ON sandboxes(image_id);

-- +goose Down
DROP TABLE sandboxes;
DROP TABLE commands;
DROP TABLE images;
DROP TABLE admins;
