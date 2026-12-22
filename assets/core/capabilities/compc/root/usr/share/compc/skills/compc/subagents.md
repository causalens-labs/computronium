# Sub-agents: ask another model

`harness run --sub-agent` runs one turn on another model, on its own harness (claude, codex, pi), from inside your
run. Use it for a second opinion, a review by a different model, or a cheap model for a bulk task. It prints only the
sub-agent's final reply on stdout, so you can read it or pipe it.

## Which models you can use

`compc self` lists your models, one `model KEY: ...` line each. Pass the KEY to `--model`:

```
$ compc self | grep '^model'
model default: anthropic claude-opus-5-5 effort=medium on claude (default)
model gpt-6-3-astra-high: openai gpt-6.3-astra effort=high on codex
model tiny: anthropic claude-haiku-5-5 effort=low on claude (tiny)
model gemini-decision-1: google gemini-decision-1 (decision: called by key, never run)
```

A `decision` model can't run as a sub-agent. To add a model, see `compc self set-model` in [SKILL.md](SKILL.md).

## Run one

```
$ harness run --sub-agent --model gpt-6-3-astra-high --lean --system-prompt 'Answer briefly.' \
    'What is 17*23? Reply with the number only.'
391
```

stderr ends with one JSON line holding the session id and token usage:

```
{"msg":"sub-agent ended","session_id":"01a29de0-...","usage":{"input_tokens":6657,"output_tokens":5}}
```

- `--model KEY` picks the model, its effort and its harness from your `models.json`; `--harness` overrides the harness.
  Only its keys work: a raw model name is refused, and so is `--effort` except with `--resume`.
- `--lean --system-prompt '...'` gives it a short prompt of your own instead of the harness's full one. Without
  `--lean` it gets its harness's own default prompt and tools. dsh has no `--lean` and fails with it.
- It runs in the current directory with its own shell and file tools, so it can read your repo. `cd` first, or pass
  `--cwd DIR`.
- Large input: pipe the whole message in and pass `-`, as one argument holds at most 128 KiB:
  `{ echo 'Review this diff:'; git diff; } | harness run --sub-agent --model KEY -`
- A follow-up: `harness run --sub-agent --resume SESSION_ID 'Now ...'` continues the same conversation.
- A failure prints the error on stderr and exits non-zero. Check the exit code before using stdout.

## What the thread shows

Each call shows in your thread's trace as one `subagent` tool call, with the sub-agent's steps nested under it,
those of any subagents it runs itself included. Its reply is never posted as your message: if the reader should see
it, say so yourself.

## Limits

- One level deep: a sub-agent can't run `harness run --sub-agent` itself.
- Sub-agent sessions are kept apart from yours, so they never resume your own conversation.
- `--skills`, `--resume-latest` and `--upload-to-compc` are refused with `--sub-agent`.
