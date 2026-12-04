-- +goose Up
CREATE TABLE sessions (
    id TEXT PRIMARY KEY NOT NULL,
    harness TEXT NOT NULL,
    model TEXT NOT NULL,
    system_prompt TEXT NOT NULL,
    cwd TEXT NOT NULL,
    harness_session_id TEXT NOT NULL,
    created_at TEXT NOT NULL,
    skills BLOB NOT NULL DEFAULT '[]' CHECK (json_valid(skills) AND json_type(skills) = 'array'),
    mcps BLOB NOT NULL DEFAULT '[]' CHECK (json_valid(mcps) AND json_type(mcps) = 'array'),
    -- lean: the session runs its harness with a minimal prompt, tools and ambient context (harness run --lean).
    lean BOOLEAN NOT NULL DEFAULT FALSE,
    -- effort: the reasoning effort of the session's latest turn (harness run --effort); empty is the harness's default.
    effort TEXT NOT NULL DEFAULT '',
    -- model_definition: the model registry definition the session runs (harness run --model-definition), its ref, resolved
    -- version and binding as JSON; NULL for a session started with --model.
    model_definition BLOB CHECK (model_definition IS NULL OR (json_valid(model_definition) AND json_type(model_definition) = 'object'))
);

CREATE TABLE turns (
    id TEXT PRIMARY KEY NOT NULL,
    session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    turn_index INTEGER NOT NULL CHECK (turn_index >= 0),
    status TEXT NOT NULL CHECK (status IN ('running', 'succeeded', 'failed', 'cancelled', 'timed_out')),
    started_at TEXT NOT NULL,
    ended_at TEXT,
    exit_code INTEGER,
    inactivity_limit INTEGER NOT NULL CHECK (inactivity_limit > 0),
    runtime_limit INTEGER NOT NULL CHECK (runtime_limit > 0),
    items BLOB NOT NULL CHECK (json_valid(items) AND json_type(items) = 'array'),
    result TEXT NOT NULL,
    input_tokens INTEGER,
    output_tokens INTEGER,
    -- context_tokens: estimated context window use after the turn (claude and pi report it, codex's is an estimate); NULL when unknown.
    context_tokens INTEGER,
    cost_usd REAL,
    error_message TEXT,
    error_retriable BOOLEAN NOT NULL,
    mcp_failures BLOB NOT NULL DEFAULT '[]' CHECK (json_valid(mcp_failures) AND json_type(mcp_failures) = 'array'),
    UNIQUE (session_id, turn_index),
    CHECK ((status = 'running' AND ended_at IS NULL) OR (status <> 'running' AND ended_at IS NOT NULL)),
    CHECK ((input_tokens IS NULL) = (output_tokens IS NULL))
);

CREATE UNIQUE INDEX turns_one_running_per_session ON turns(session_id) WHERE status = 'running';

-- +goose Down
DROP TABLE turns;
DROP TABLE sessions;
