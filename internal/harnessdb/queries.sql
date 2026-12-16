-- name: GetSession :one
SELECT * FROM sessions WHERE id = ?;

-- name: GetTurns :many
SELECT * FROM turns WHERE session_id = ? ORDER BY turn_index;

-- name: PutSession :exec
INSERT INTO sessions (id, harness, model, system_prompt, cwd, harness_session_id, created_at, skills, lean, effort, prompted_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
    harness_session_id = excluded.harness_session_id,
    effort = excluded.effort,
    prompted_at = excluded.prompted_at;

-- name: PutTurn :exec
INSERT INTO turns (id, session_id, turn_index, status, started_at, ended_at, exit_code,
    inactivity_limit, runtime_limit, items, result, input_tokens, output_tokens, context_tokens, cost_usd, error_message, error_retriable)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(session_id, turn_index) DO UPDATE SET
    status = excluded.status,
    ended_at = excluded.ended_at,
    exit_code = excluded.exit_code,
    items = excluded.items,
    result = excluded.result,
    input_tokens = excluded.input_tokens,
    output_tokens = excluded.output_tokens,
    context_tokens = excluded.context_tokens,
    cost_usd = excluded.cost_usd,
    error_message = excluded.error_message,
    error_retriable = excluded.error_retriable;

-- name: LatestSession :one
-- The newest session matching the optional filters, with its last turn's facts. A session whose every turn was rejected
-- before the harness ran (succeeded without an exit code, harness run --rejection-check) has no conversation to resume.
SELECT s.id, s.harness, s.model, s.cwd, s.harness_session_id, s.lean, s.prompted_at, t.started_at, t.ended_at, t.context_tokens,
    t.error_message, t.error_retriable
FROM sessions s JOIN turns t ON t.session_id = s.id
WHERE t.turn_index = (SELECT MAX(turn_index) FROM turns WHERE session_id = s.id)
  AND EXISTS (SELECT 1 FROM turns r WHERE r.session_id = s.id AND NOT (r.status = 'succeeded' AND r.exit_code IS NULL))
  AND (sqlc.narg(harness) IS NULL OR s.harness = sqlc.narg(harness))
  AND (sqlc.narg(model) IS NULL OR s.model = sqlc.narg(model))
ORDER BY s.created_at DESC LIMIT 1;
