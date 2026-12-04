# Writing a SOP

For developers changing how workers run. The platform's default SOP, `runtime_dir/defaults` in the repo, is the
reference: start from a copy of it. [self_edit.md](self_edit.md) describes its files.

## A lane run

When a lane has a triggering event queued, Computronium runs the revision's command (`compc sop exec` for every checkout push)
in a VM of the worker's image. That execs the one `run.*` with `sop.env`, its keys overridden by the
lane's env (only those `worker.yaml`'s `lane_env` allows), and these in its environment:

- `COMPC_URL`, `COMPC_TOKEN`: the run's worker token, valid only while the run is live.
- `COMPC_LANE`: the routing key. `COMPC_REVISION`: the revision, so `compc sop cat` reads this run's files.
- `COMPC_LANE_ENV`: the lane's env as a JSON object, which `compc sop exec` applies over `sop.env`.
- `COMPC_IMAGE`: the image and its build, `<image id>.<build>`, changed by every rebuild.
- `COMPC_RUN_ID`: the run's id, which names its log of compc commands that `compc run check` reads.
- `SSH_AUTH_SOCK`, only when the worker has `ssh_key` secrets granted: an ssh-agent (`compc ssh-agent`) that signs with
  them through Computronium, so `ssh` and `git` over SSH work while the key never enters the VM.

The VM is the one the lane's last run left, with its files, while the node keeps it: up to `worker.yaml`'s
`sandbox.keep_seconds` (default 21600, 6h; at most 86400; 0 never keeps; a developer approves raising it), unless other
work needs the room or the image, egress or credentials changed. A VM stopped for room keeps only its disk: no
processes but its services, which start again, no `/run` or `/tmp`. A run that fails drops its VM, so the next starts fresh from the last good cache.
Otherwise the run gets a fresh VM, so a run must work in either. Services a capability declares in
`/etc/sandbox/services.d/` run from boot under `sandbox-agent`, not the run: it never starts or waits for them, and
`<vm>` shows each one's state.

Exit 0 commits what the run consumed and wrote. Any other exit requeues the events and backs the lane off. When the
revision has mounts, Computronium runs `compc lanes mount` as root before the run and `compc lanes unmount`, which waits for
pending uploads, after it.

## The run script

The default `run.sh` does, in order:

1. `compc sop cat prompts/system_"$PERSONA".md` etc. to read the lane's persona's prompts.
2. `compc cache restore`, a cold start when there is none. It writes `$COMPC_IMAGE` to `~/.local/state/compc/image`, and
   in a kept VM that holds it restores nothing, as the VM's files are newer, unless given `--cache` or it already restored
   in this run. A custom `run.sh` that skips it gets a `<vm>` that calls a kept VM booted again fresh.
3. `compc sop setup`, the revision's `setup.sh` (none is a no-op) with the granted secrets in its env: its `compc step`
   and `compc cache with` set the VM up and record each outcome in the journal, which `compc vm status --prompt` renders
   as `<vm>` in the prompts. A failure only warns. It succeeds once per boot: a kept VM still running skips it, one stopped
   and booted, whose setup failed, or whose `setup.sh` or granted secret names changed, runs it again. `<vm>` says which.
4. `compc secrets exec --granted -- harness run --harness "$HARNESS" --models FILE --model "$MODEL" ...`, with
   `models.json` written to FILE (`compc sop cat models.json`), so the model's key from a granted secret is in its
   environment. harness maps the model to the harness's call and checks no key: [models.md](models.md#harness-auth) says
   where keys and endpoints go.
   - `--upload-to-compc` writes the turn into the lane as it runs: text (posted to the lane's thread), pi and opencode thinking, and tool calls.
   - `--template` with `{{sh: compc lanes transcript --consume}}` takes the queue and gives the model the lane.
   - `--updates 'compc lanes updates'` hands the model what arrives during the run.
   - `--capability-skills` adds every skill the image's capabilities ship, this one included.
   - `--capability-mcp` runs the MCP servers your capabilities declare: local stdio ones, or remote ones with a static key,
     each with its capability's `secrets` keys from the env (under claude, pi and opencode, the whole env).
   - `--mcp-servers 'compc self mcp-servers'` adds your OAuth remote servers (your integrations' MCP connections). They go through
     Computronium's proxy with the run token, so the provider's tokens never reach the sandbox.
     A changed set of servers starts a new session.
   - `--resume-latest` continues the lane's last harness session, which the cache keeps.
   - `--check "compc run check --require 'lanes set'"` runs when the model stops: until the run has a successful
     `compc lanes set`, its output goes back to the model as the next message. In a lane run every compc command
     appends its name and success, without args, to `~/.local/state/compc/runs/$COMPC_RUN_ID.jsonl`, which `run check` reads.
     A misconfigured check exits 2: the model is told once to tell the user, and the run ends.
5. `compc cache save` only after harness succeeded. It first runs each cache's `before_save`, e.g. patchright's stops Chrome.

A script that drives the lane itself uses `compc lanes next`, `emit` and `checkpoint` instead of harness. `compc
lanes overview` adds the worker's other lanes to a prompt, `compc delegates` the workers it may hand tasks to. `compc memory show [STORE...]` adds its memory stores whole,
`compc memory stores` lists them by guidance without entries: render the small ones and list the rest. `compc cache -h` documents cache policies.

## Testing a change

Push it to a worker on `compc_stack:up` and post on a thread. `compc lanes transcript` and `compc lanes trace` show
what the worker saw and did. Changes to the default SOP or to this skill are tuned on `mise run go:e2e:llm` (paid).

A capability, including a background service a VM always runs: [capabilities.md](capabilities.md).
