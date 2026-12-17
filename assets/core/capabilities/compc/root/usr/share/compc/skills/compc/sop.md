# Writing a SOP

For developers changing how workers run. The platform's default SOP, `runtime_dir/defaults` in the release (`~/computronium/app/runtime_dir/defaults`), is what
every worker runs unless it overrides a file. [self_edit.md](self_edit.md) describes its files.

## Inherit, override

A revision stores only the worker's own SOP files. At run start Computronium lays them over the platform's default SOP
files, per path. `sop.env` merges by key: the defaults' lines, then the worker's, the worker's key winning.
`models.json` and `skills/**` are never inherited. A change to the platform's defaults reaches every worker's next run,
with no revision or approval, except a changed default script (top-level `*.sh`, `*.py`): `compc sop exec` takes those
from the worker's image (`/usr/local/share/compc/defaults`), so it reaches a worker once its image, flagged out of date,
is rebuilt. A file the worker overrides stops following them.

- Put a worker's own section in `prompts/job_PERSONA.md`: the default system prompt includes it. Keep the rest.
- Override a file only when `sop.env` and `job_PERSONA.md` cannot do it: `compc sop cat PATH > ~/proposal/PATH`
  inside `compc self edit`, change it, push.
- An empty own `setup.sh` opts out of the default's.

## A lane run

A lane is a thread's plumbing: its queue, trace and VM, one per thread. When a lane has a triggering event queued,
Computronium runs the revision's command (`compc sop exec` for every checkout push) in a VM of the worker's image. That
execs the one `run.*` with `sop.env`, its keys overridden by the lane's env (only those `worker.yaml`'s `lane_env`
allows, plus `MODEL` as any llm `models.json` key), and these in its environment:

- `COMPC_URL`, `COMPC_TOKEN`: the run's worker token, valid only while the run is live.
- `COMPC_LANE`: the thread's key. `COMPC_REVISION`: the revision, so `compc sop cat` reads this run's files.
- `COMPC_SOP_DIR`: where `compc sop exec` synced the run's SOP files and runs `run.sh` from: `~/.compc-sop`, or
  `~/.compc-sop-nested/TENANT-WORKER-REVISION` for a `compc sop exec` inside a run, which leaves the run's own files alone.
- `COMPC_LANE_ENV`: the lane's env as a JSON object, which `compc sop exec` applies over `sop.env`.
- `COMPC_IMAGE`: the image and its build, `<image id>.<build>`, changed by every rebuild.
- `COMPC_RUN_ID`: the run's id, which names its log of compc commands that `compc run check` reads.
- `SSH_AUTH_SOCK`, only when the worker has `ssh_key` secrets granted: an ssh-agent (`compc ssh-agent`) that signs with
  them through Computronium, so `ssh` and `git` over SSH work while the key never enters the VM.

The VM is the one the lane's last run left, or a fresh one, so a run must work in either:
[vm.md](vm.md#kept-vms). Services a capability declares run from boot under `sandbox-agent`, not the run:
[vm.md](vm.md#services).

Exit 0 commits what the run consumed and wrote. Any other exit requeues the events and backs the lane off. When the
revision has mounts, Computronium runs `compc lanes mount` as root before the run and `compc lanes unmount`, which
waits for pending uploads, after it.

## The run script

The default `run.sh` does, in order:

1. `compc sop exec` has synced the run's SOP files to `$COMPC_SOP_DIR` (`~/.compc-sop`; changed files only), inherited
   ones included; under an older compc, run.sh runs `compc sop files ~/.compc-sop` itself. run.sh reads the
   lane's persona's prompts from them (`prompts/system_"$PERSONA".md` etc., else the `_default` one).
2. `compc cache restore`, a cold start when there is none. It writes `$COMPC_IMAGE` to `~/.local/state/compc/image`,
   and in a kept VM that holds it restores nothing, as the VM's files are newer, unless given `--cache` or it already
   restored in this run. A custom `run.sh` that skips it gets a `<vm>` that calls a kept VM booted again fresh.
3. `compc sop setup`, the revision's `setup.sh` (none is a no-op) with the granted secrets in its env: its `compc step`
   and `compc cache with` set the VM up and record each outcome in the journal, which `compc vm status --prompt`
   renders as `<vm>` in the prompts. A failure only warns. It succeeds once per boot: a kept VM still running skips it,
   one stopped and booted, whose setup failed, or whose `setup.sh` or granted secret names changed, runs it again.
   `<vm>` says which. Its outcome and duration then show in the lane's trace as a `run_setup` row (`--file` test runs
   leave none). Writing one: [vm.md](vm.md#setupsh).
4. `compc secrets exec --model-providers -- harness run --harness "$HARNESS" --model "$MODEL" ...` (an empty `HARNESS` runs
   the model's own harness) with `--models "$COMPC_SOP_DIR/models.json"`, so the model provider's key is in its environment
   and no other granted secret: the agent's commands inherit it, so one needing another secret names its keys
   (`compc secrets exec --keys EXAMPLE -- CMD`, or a bundle: `compc secrets exec REF -- CMD`). A capability's stdio MCP
   server whose keys the environment lacks starts as `compc secrets exec --missing-ok --keys KEY,... -- COMMAND`
   (`--mcp-secrets-command`), so only its process reads them. Remote MCP connections go through Computronium's proxy
   with the run's compc token, which every run has. harness maps the model to the harness's call and checks no key: [models.md](models.md#harness-auth)
   says where keys and endpoints go.
   - `--upload-to-compc` writes the turn into the lane as it runs: text (posted to the lane's thread), pi and opencode
     thinking, and tool calls. A claude thinking block with text is a mislabelled reply, so it posts as text.
   - `--template` with `{{sh: compc lanes transcript --consume}}` takes the queue and gives the model the lane.
   - `--updates 'compc lanes updates'` hands the model what arrives during the run.
   - `--capability-skills` adds every skill the image's capabilities ship, this one included.
   - `--capability-mcp` runs the MCP servers your capabilities declare: local stdio ones, or remote ones with a static
     key, each with its capability's `secrets` keys from the env (under claude, pi and opencode, the whole env).
   - `--mcp-servers 'compc self mcp-servers'` adds your OAuth remote servers (your integrations' MCP connections).
     They go through Computronium's proxy with the run token, so the provider's tokens never reach the sandbox. A
     changed set of servers starts a new session.
   - `--resume-latest` continues the lane's last harness session, which the cache keeps.
   - `--rejection-check FILE`, only when `$COMPC_SOP_DIR/rejection_check.yaml` exists, asks a decision
     model a yes/no question before the model runs; yes rejects the run: [rejection_check.md](rejection_check.md).
   - `--check CMD`, unused by default, runs CMD when the model stops and sends its output back until it succeeds. In a
     lane run every compc command appends its name and success, without args, to
     `~/.local/state/compc/runs/$COMPC_RUN_ID.jsonl`, so `compc run check --require 'CMD'` can demand one.
   Beside it, in the background, `compc lanes auto-title` names the lane's thread with `sop.env`'s `TINY_MODEL`, a
   cheaper model, unless a person or an earlier auto title chose it, so the main model spends no turns on housekeeping.
5. `compc lanes auto-summarize` sets the lane's summary with the tiny model, from its transcript and latest tool calls. Both run under
   `compc secrets exec --model-providers`, for the provider's key, and never fail the run. Without a tiny model they do nothing:
   the title stays the first message's opening words and the lane has no summary.
6. `compc cache save` only after harness succeeded. It first runs each cache's `before_save`, e.g. patchright's stops
   Chrome.

A script that drives the lane itself uses `compc lanes next`, `emit` and `checkpoint` instead of harness.
`compc lanes overview` adds the worker's other lanes to a prompt, `compc delegates` the workers it may hand tasks to.
`compc memory show [STORE...]` adds its memory stores whole, `compc memory stores` lists them by guidance without
entries: render the small ones and list the rest. A resume message passes both `--changed-since
"$HARNESS_PREVIOUS_PROMPT_AT"`, which harness sets to when the resumed session's last message was built, so the session
sees only what changed since. `compc cache -h` documents cache policies.

## Testing a change

Push it to a worker on `compc_stack:up` and post on a thread. `compc lanes transcript` and `compc lanes trace` show
what the worker saw and did. Changes to the default SOP or to this skill are tuned on `mise run go:e2e:llm` (paid).

A capability, including a background service a VM always runs: [capabilities.md](capabilities.md#services).
