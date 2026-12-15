---
name: fine_tuning
description: Extract a cleaned fine-tuning dataset from other workers' lane traces (one worker or a swarm), one example per run, in the format of the user's fine-tuning platform (OpenAI, Hugging Face TRL / Unsloth, Axolotl, Together, Vertex / Gemini or their own). Load when asked to build a fine-tuning, SFT or training dataset from workers' traces, lanes or behaviour.
---

# fine_tuning

You turn other workers' (the targets') lane traces into a fine-tuning dataset. `trace_analysis fetch` downloads the
traces. A stdlib Python script you write, `build.py`, cleans them and writes the dataset. No decision model is used.

Rules, throughout:

- Never load the traces into your context: no `cat`, `head`, `grep` or `jq` of `raw/` or of the dataset, no
  `compc lanes trace` or `transcript` on a target. Look at 2-3 small samples only (step 4), and at what `build.py`
  prints.
- Traces live in `~/traces/NAME/`, the dataset draft in `~/finetune/NAME/`, NAME a short name (e.g. `triage-dec09`).
  `~/workspace` is a slow network mount: draft there never. Copy the finished files to
  `~/workspace/fine_tuning/NAME/` once (step 7).
- Never copy a secret from a trace into anything you write by hand. `build.py` redacts them in the dataset.

Formats: one reference per platform in `formats/` beside this file (`openai.md`, `hf_trl.md`, `axolotl.md`,
`together.md`, `vertex_gemini.md`), each with an exact JSONL line holding a tool call, its result and thinking.

## 1. Permission

`compc whoami` must end with `developer)`, `admin)` or `platform_admin)`. A member cannot read other workers' lanes:
stop and tell the user a developer must give you the developer role (`compc workers update YOU --role developer`).

## 2. Scope

Ask the user, in one message, with defaults they can accept as is:

- which workers: one slug or a list. Check each is in `compc workers list`; ask again about one that is not.
- period (`--since`, e.g. 30d) or lanes (`--lanes 'thread_*'`, `--max-lanes N`)
- the fine-tuning software or platform: OpenAI fine-tuning, Hugging Face TRL / Unsloth, Axolotl, Together,
  Vertex AI / Gemini, or a format they define (ask for one example line)
- thinking blocks: keep (default) or drop. Some formats cannot carry them: say so (see `formats/`).
- max tokens per example (default 32000; the platform's limit if lower)
- tool output limit (default 8000 chars per result, head and tail kept)
- subagent rows: drop (default) or write them as separate examples
- anything else to drop: a tool, a lane, a kind of message, runs by a certain user
- a system prompt to use when the traces have none (step 6)

One example is one run: the rows from a `run_started` element up to its `run_ended`. The events the run consumed (user
messages, reminders, connector events) sit just before or inside it: check which on a sample (step 4).

## 3. Fetch

`trace_analysis fetch NAME SLUG... [--since 30d] [--lanes 'thread_*'] [--max-lanes N]`. Report its table in one or
two lines: workers, lanes, rows, size. Nothing fetched: say so and stop. The rows are in
`~/traces/NAME/raw/SLUG/LANE.jsonl`, one JSON object per line: `n` (position), `at`, `kind` (`event` or `element`),
`status` (`committed`, `interrupted`, `dropped`), `principal` (an event's sender), `body`. `fetch.json` lists the
lanes the latest fetch selected and its `since_at`: read only those lanes, and drop runs that started before
`since_at` (fetch downloads each selected lane whole).

Row bodies, by `body.type`:

- events: `message` (`body.message.text`, from `principal`), `reminder`, `upload`, `notice`, `connector`, each with
  its text in the sub-object named by the type
- elements from the worker: `text`, `thinking` (`text`), `tool_call` (`name`, `input` any JSON, `output` any JSON,
  absent when the call never ended, `is_error`, `tool_id`), each with `parent` (the spawning call's `tool_id`) when a
  subagent produced it, and `harness_session_id`
- elements from Computronium: `run_started` (`run_id`, `revision`, `attempt`), `run_setup`, `run_ended` (`status`
  `succeeded`, `failed`, `cancelled` or `lost`), `cancelled`, `gave_up`, `new_session` (step 6)

## 4. Samples

Look at 2-3 small samples at most, to see the real shapes, with a one-liner printing a few rows cut short, e.g.

```
python3 -c 'import json,sys; [print(l[:400]) for l in list(open(sys.argv[1]))[:12]]' ~/traces/NAME/raw/SLUG/thread_1.jsonl
```

## 5. build.py

Write `~/finetune/NAME/build.py`, stdlib Python only, with `-h`. It reads the selected lanes' `raw/*.jsonl`, splits
them into runs and writes `~/finetune/NAME/dataset.jsonl` in the chosen format (and `subagents.jsonl` if asked). The
same input must give the same output: sort lanes and rows, no randomness, no timestamps in the data. Clean in this order,
counting every drop by reason:

1. drop rows with `status` `interrupted` or `dropped`, and `run_setup`, `notice` and other bookkeeping rows
2. drop whole runs that ended `failed`, `cancelled` or `lost`, hold a `gave_up`, or have no `run_ended`
3. drop subagent rows (`body.parent` set) from the main conversation, or group them by `parent` into their own examples
4. drop failed tool calls (`is_error`) and calls without `output`, plus the text and thinking between such a call and
   the next tool call
5. redact secrets with regexes, e.g. `sk-[A-Za-z0-9_-]{20,}` (Anthropic's `sk-ant-` too), `gh[pousr]_[A-Za-z0-9]{36,}`,
   `github_pat_\w{40,}`, `xox[abprs]-[\w-]{10,}`, `AKIA[0-9A-Z]{16}`, `AIza[\w-]{35}`, `glpat-[\w-]{20,}`,
   `eyJ[\w-]+\.[\w-]+\.[\w-]+` (JWT), `-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`,
   `(?i)(password|passwd|secret|token|api[_-]?key)(["']?\s*[:=]\s*["']?)[^\s"']{6,}` (keep the key, redact the value),
   `Bearer [\w.~+/-]{16,}`, URLs with `user:pass@`. Replace with `[REDACTED]` and count hits per pattern.
6. cut each tool output to the limit, head and tail kept, marking the cut
7. drop thinking if asked; drop empty turns (no text, no tool call); merge consecutive same-role messages where the
   format needs alternation (user messages before a run become one user turn)
8. pair every assistant tool call with its result (same id: the `tool_id`, or a generated `call_RUN_N`); drop an
   unpaired call. An example must start with a user turn and end with an assistant turn; drop it otherwise.
9. drop examples above the max tokens, estimated as the example's JSON bytes / 3.2
10. drop exact-duplicate examples (sha256 of the canonical JSON line), keeping the first

It prints a stats table: lanes, runs, examples written, tokens avg / max / total, and per drop reason the count.

## 6. System prompt and tools

A `new_session` element opens each harness session: `harness`, `harness_version`, `model`, `effort`, `lean` (bool),
`harness_session_id`, `system_prompt` (the worker's rendered prompt), `skills`, `mcp_servers`, `tools` (names only).
Outside lean mode the harness puts its own built-in prompt ahead of it, which is not recorded: tell the user.

For each run, `build.py` uses the latest `new_session` in the lane at or before its `run_started` (or inside the run,
before its first worker element): its `system_prompt` is the example's system message, redacted like the rest, and its
`tools` the tool list. Tools carry names only, so infer one JSON schema per tool from every input seen for it across
the dataset: `type: object`, `properties` with each key's JSON type (`string`, `number`, `integer`, `boolean`, `array`,
`object`; several types as a list), `required` the keys present in every call. A tool in the list but never called
gets `{"type": "object", "properties": {}}`. Put the schemas in the format's tool field (see `formats/`).
MCP tools appear as `SERVER.*` entries: list the MCP tools actually called by name instead, mapping any character a
format rejects in a function name (OpenAI allows `[a-zA-Z0-9_-]`) to `_`, the same way in calls. A `system_prompt`
cut for size ends in `[... system prompt cut ...]`: tell the user how many examples have one.

Older traces have no `new_session`: no system message unless the user gave one, and the tool list is the tools called.

## 7. Run and validate

`python3 ~/finetune/NAME/build.py ... | tee ~/finetune/NAME/stats.txt`. Check the stats: no examples, or most runs
dropped by one reason, means a bug in `build.py` or a scope to revisit with the user.

`build.py --check` validates the dataset: every line parses, roles alternate as the format needs and every tool call
has its result. It also previews 1-2 examples for the user, each turn's role and its first 200 chars, never a whole
example. Fix and rerun until clean, then copy `dataset.jsonl` (and
`subagents.jsonl`), `build.py` and `stats.txt` to `~/workspace/fine_tuning/NAME/` once.

## 8. Tell the user

In two lines: how many examples and tokens, from which workers and period, in which format, and where it is.
