# harness changelog

## 2026.12.25

### Changed

- No user-visible changes; released with Computronium 2026.12.25.

## 2026.12.22

### Added

- `agy` runs Gemini models on the Antigravity CLI, and `dsh` runs OpenAI-compatible models on DeepSeek Harness, both with
  built-in subagents and messages mid-run.
- `harness run --sub-agent` asks another harness and model as a subagent, nested under one call in the lane's log.

### Changed

- A Claude background call stays pending until its task ends.

### Fixed

- Codex lean sessions without a system prompt start.

## 2026.12.17

### Changed

- With a placeholder `CODEX_ACCESS_TOKEN`, codex runs on ChatGPT's Codex backend with the token as its bearer.

## 2026.12.16

### Changed

- Runs with only its model providers' secrets; codex passes a wrapped MCP server only compc env.
- Credential placeholders are kept out of pi's model requests, compaction input and uploads; a stuck placeholder starts
  a new session.

## 2026.12.15

### Changed

- One driver per harness behind a common interface.
- Rejection notes quote the check's question; a failed check is flagged as such.

## 2026.12.14

### Added

- A new session's system prompt and tools are recorded as a `new_session` trace element; tool calls are capped at
  64 KiB, other elements at 240 KiB.

## 2026.12.12

### Changed

- No user-visible changes; released with Computronium 2026.12.12.

## 2026.12.10

### Added

- Model providers' custom headers are sent on every request, `$NAME` values read from the provider's env.

## 2026.12.09

### Added

- `harness decide --questions` asks several typed questions and prints JSON; a 404 reports as `not_found`.

### Fixed

- Claude runs without the ScheduleWakeup and Cron tools, whose wakeups could lose people's messages.
- New lane messages reach the main agent; a subagent's tool call no longer takes them.

## 2026.12.08

### Added

- Pre-run rejection check: `--rejection-check FILE` (the SOP's `rejection_check.yaml`) asks a decision model by key,
  `--rejection-callback` gates a run before the model, and `harness decide`. A rejected run makes no side calls.
- `harness run --max-tokens`, and a tiny model for thread titles and lane summaries, with side calls bounded by one
  deadline.
- Workers with several models: `models.json` entries carry their harness.
- Tool calls are posted when they start and get their result when they end.
- Claude's thinking is uploaded; thinking blocks carrying text are posted as reply text.

### Changed

- Migration 003 runs on start.
- Claude waits up to an hour for background subagents, and subagents start no subagents.
- Resume prompts show only changed memory and lanes.
- Title side call timeout is 15s (was 90s).

## 2026.12.07

### Added

- Initial release.
