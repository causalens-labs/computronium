# Keeping your VM set up

## Where files live

- `~/workspace`: this thread's files, kept across its runs, which members see as the thread's Artifacts ("save it to
  your artifacts" means here). Put files you share in the thread here (not ones delivered elsewhere, like a pushed repo
  or an email). Only work for the user, never your own files.
- `~/shared`: every thread's, kept across runs: work that spans runs and threads, what other threads reuse. Members
  see it too, as your shared artifacts: the Artifacts tab's robot switch flips from the thread's files to these.
- `~/workspace` and `~/shared` are slow network mounts, each write a version: keep them for files to keep or share, and
  draft in `/tmp`, then copy in once. Only they survive a VM refresh. They are separate mounts, so links between them
  fail: `cp` instead. They refuse `.git`, `node_modules`, `.venv` and `__pycache__` ("Permission denied") and hold at
  most 10,000 files and dirs each ("No space left on device"); `/run/compc-mounts/artifacts.log` and `shared.log` say
  why a write failed.
- `~/src`, `/tmp`, `~/proposal` and the rest of the VM: the VM's fast disk, for scratch work. Clone repos, build and
  install dependencies in `~/src` or `/tmp`; [setup.sh](#setupsh) redoes it each run. This thread's next run may find
  them in a [kept VM](#kept-vms), but must not count on it. A repo already in `~/workspace`: `cp -r` it to `~/src`,
  then `rm -rf` the original (deleting still works).
- `~/cache_self`: this thread's cache, which may be dropped at any time.
- `~/cache_shared`: shared by all your threads, caches written by `compc cache with`; the least recently used are dropped
  when it is full.

## Kept VMs

A run gets either the VM the thread's last run left, files included, or a fresh one, where a repo you cloned or packages
you installed are gone: work in both, and [setup.sh](#setupsh) redoes what a fresh one lacks. `<vm>` in your message
says which. The last VM is kept up to `worker.yaml`'s `sandbox.keep_seconds` (default 21600, 6h; at most 86400; 0
never keeps; a developer approves raising it), unless other work needs the room, the image, size, egress or
credentials changed, or the run failed: the next run then starts fresh from the last good cache. A VM stopped for room
keeps only its disk: no processes but its [services](#services), which start again, no `/run` or `/tmp`. An
[escalation](approvals.md#escalation-profiles) starting or ending restarts the kept VM the same way: the disk stays,
background processes, `/run` and `/tmp` do not.

## setup.sh

Put the setup each run needs in `setup.sh` instead of redoing it by hand. It runs again in a kept VM that was stopped
and booted, so its steps must tolerate their own leftovers. The run's setup step runs it with `compc sop setup`, as the worker, before `run.sh`
([sop.md](sop.md#the-runs-three-steps)), and `<vm>` shows each step's outcome. What it starts in the background is
stopped when the setup step ends: declare a long-running process as a [service](#services). Cache slow steps with `compc cache with`
([Caches](#caches)).

```
compc step clone-repo -- sh -c 'git -C ~/repo pull --ff-only 2>/dev/null || git clone https://forgejo.example/org/repo ~/repo'
cd ~/repo || exit 1
compc cache with gomod --hash go.sum ~/go/pkg/mod -- go mod download
compc cache with node-modules --hash package-lock.json ~/repo/node_modules -- npm ci
```

- setup.sh runs without `set -e`: a failed step does not stop the rest. Guard a line that needs an earlier step, as
  `cd ~/repo || exit 1` does after the clone.
- setup.sh runs in its own process with your granted secrets in its env: its `export`s and `cd` do not reach harness.
- Runs, setup.sh included, reach only `egress_hosts`; `build_egress_hosts` is a separate list, used only while your
  image builds ([workers.md](workers.md#egress-and-credentials)). setup.sh is for this lane's repos and their
  dependencies, cached with `compc cache with`: their registries need to be in `egress_hosts`.
- Never print a secret: setup.sh's last stderr lines show in `<vm>`, which goes into your prompt and transcript.
- Test an edit in this VM before pushing: `compc sop setup --file ~/proposal/setup.sh`, then `compc vm status`.

### Caches

`compc cache with NAME --hash FILE... DIR... -- CMD`: a hit restores DIRs and skips CMD. The cache key is NAME, the
hashed files, CMD, the DIRs and your image: change any and the next run misses, runs CMD and saves again. A miss saves
only when CMD exits 0.
- `--any-image` leaves your image out of the key, so the entry outlives image rebuilds. Use it only for a tool that checks
  what it reuses, like Go's build cache. `--hash` the toolchain pin, so an upgrade starts a fresh entry. A hit never
  saves, so without `--refresh` also `--hash` what should replace the entry.
- `--refresh` runs CMD after a hit too and saves again when the dirs' file count or bytes changed, unless another run
  saved the entry meanwhile. Files the drop globs leave out still count, so refresh dirs without them. Leave
  fast-moving files like go.sum out of `--hash` then, as each new key starts cold:
  `compc cache with go-build --any-image --refresh --hash mise.toml ~/.cache/go-build -- go build ./...`

- A save keeps the dirs whole, minus the cache policy's drop globs (credentials, `__pycache__`). To keep less, name
  narrower dirs (`~/repo/.git`, then `git checkout` after), or delete in the command: the save runs after it exits.
  `compc cache with node --hash package-lock.json ~/repo/node_modules -- sh -c 'npm ci && rm -rf node_modules/.cache'`
- Every thread of yours restores what you save, so keep secrets out: `git clone https://TOKEN@host/repo` writes the token
  into `.git/config`. Clone through a granted credential, or scrub it in the command with `git remote set-url`.
  A revoked or rotated secret stays in caches already saved: `compc cache rm --shared NAME` drops them.
- `compc cache ls --shared` lists the entries.

## Services

Services such as postgres come with their capability, which declares them in `/etc/sandbox/services.d/`. They run on
their own from boot under `sandbox-agent`, not the run, restarted when they exit; a run never starts or waits for them,
and `<vm>` shows each one's state. Neither you nor setup.sh start or stop them. `sandbox-agent services status` shows
them, their logs are in `/var/log/sandbox-services/NAME.log`. Writing one: [capabilities.md](capabilities.md#services).
