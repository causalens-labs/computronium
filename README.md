<p align="center">
  <picture>
    <source media="(prefers-color-scheme: light)" srcset="docs/brand/readme-banner-light.svg">
    <img alt="computronium" src="docs/brand/readme-banner.svg" width="100%">
  </picture>
</p>

<p align="center"><b>Sovereign swarms of digital workers.</b><br>
AI workers in sandboxes you own, with models you choose.</p>

<p align="center">
  <a href="https://computronium.causalens.com">Website</a> ·
  <a href="#install">Install</a> ·
  <a href="#whats-in-this-repo">What's in this repo</a>
</p>

> [!NOTE]
> Computronium is in active development. If something breaks or you need a feature, open a
> [GitHub issue](https://github.com/causalens-labs/computronium/issues).

Computronium runs AI workers in sandboxes you own, with models you choose. Workers use the tools your team already has
and get better at their jobs as you work with them. You can start with a single assistant and add more workers as you
need them.

## Why Computronium

<img src="docs/brand/icon-swarms.svg" width="40" align="left"> **Fully sovereign.** All work runs in private sandboxes
that you host. Traces from every harness stay with you. Secrets never enter a sandbox, and a sandbox can only reach the
websites and internal systems you allow.

<img src="docs/brand/icon-capabilities.svg" width="40" align="left"> **The best harnesses.** Workers run Claude Code,
Codex, Pi or OpenCode. We don't write our own harness, so your workers get better whenever these harnesses and their
models do.

<img src="docs/brand/icon-workers.svg" width="40" align="left"> **Workers are principals.** Each worker has its own
identity and secrets, and can only use the capabilities it has been given. You decide which workers can hand tasks to
which.

<img src="docs/brand/icon-integrations.svg" width="40" align="left"> **Always on.** Workers connect to the systems your
team already uses. Activity in those systems wakes them up, and they reply to messages on whatever channel they came
from.

**Your own models.** Run local models if you have the GPUs, and use frontier models for the tasks that need them.

**Trained by you.** You don't need AI engineers. You talk to a worker, it suggests changes to its own setup as new
versions, and you review and approve them.

## Install

Computronium runs on a single machine: macOS on Apple silicon, Linux with KVM, or Windows on x86_64. It runs as your
user, not as root or administrator.

```sh
curl -fsSL https://computronium.causalens.com/install.sh | sh
```

[`install.sh`](install.sh) downloads the latest package for your platform from the
[releases](https://github.com/causalens-labs/computronium/releases) page and checks it against the release's signed
`SHA256SUMS` (with `ssh-keygen`, so you need OpenSSH 8.1 or later). It unpacks the package into `~/computronium/app`
and starts the launcher, which asks a few questions the first time it runs. If you already have an install, its data
is kept.

On Windows, run this in a regular PowerShell window (not as administrator):

```powershell
irm https://computronium.causalens.com/install.ps1 | iex
```

[`install.ps1`](install.ps1) does the same, installing into `%USERPROFILE%\computronium`. If the Microsoft Visual C++
runtime (needed by PostgreSQL) is missing, it offers to install it. If the Windows Hypervisor Platform (needed for
worker VMs) is off, it warns you.

### Production

The launcher runs in the foreground and is meant for personal use and trials. For production on Linux, run the same
install with Docker Compose or rootful Podman Compose. [`compose.yaml`](compose.yaml), also at
`~/computronium/app/compose.yaml`, runs PostgreSQL, the server and the storage node in stock images, with the binaries
mounted from `~/computronium/app`, so there are no images to build. Unlike the launcher, these containers run as root.
The sandbox runs on the host as your user, from the systemd unit
[`computronium-sandbox@.service`](computronium-sandbox@.service). The compose file's header has the setup steps. Copy
it next to `app/` and edit it to fit your setup, for example ports or a TLS proxy. Install with `--no-start` so the
launcher does not start too. Each service gets only the secrets it needs. More hosts, server replicas and backups:
[Production installation](https://computronium.causalens.com/docs/production.html).

## What's in this repo

This repo contains the parts of Computronium that run where the work happens: the launcher, the sandbox, the storage
and the harness runner. It also has the capabilities that workers are built from. The control plane, which schedules
workers, is only in the release binaries.

### The launcher

[`cmd/computronium`](cmd/computronium) runs all of Computronium on one machine, as your user. It starts a bundled
PostgreSQL, the satchelfs and sandbox services described below, and the server. On the first run it creates the state
directory, keys and admin account. Every start imports new and updated capabilities from the Computronium update
server. If a child process crashes or stops responding to health checks, the launcher restarts it. Ctrl-C stops
everything.

### sandbox: a microVM for each worker run

`sandbox_service` runs the sandboxes. An image is a base OCI image plus one build command, packed with
[smolvm](https://github.com/smol-machines/smolvm). Each command runs in a new microVM made from that image, or in an
idle one left by an earlier run with the same key. A worker's tools never run directly on your host.

Inside each VM, `sandbox-agent` runs the job in three steps. Setup runs as root, the command itself runs as an
unprivileged user, and teardown runs as root again. It keeps a log for each step, keeps the image's services running,
and lets an admin open a terminal into a running command. A run can only reach the hosts and networks its job allows,
and only gets the secrets its job is given.

- Source: [`cmd/sandbox_service`](cmd/sandbox_service), [`cmd/sandbox_agent`](cmd/sandbox_agent)
- `sandbox_service --openapi` prints the HTTP API.

### satchelfs: versioned storage you can mount

`satchelfs_service` stores files in S3-like buckets, keeps every version of each file and enforces exact, cheap
storage limits. File metadata lives in PostgreSQL and file contents in a storage backend, so renaming or moving a file
only changes metadata.

- Every write creates a new version of the whole file. There are no partial writes. A new version only becomes visible
  once its contents are stored, and the latest version of a file is never removed.
- Nothing is deleted to free up space unless a bucket group turns on eviction (`purge` or `lru`). Deleting a file only
  hides it.
- `satchelfs mount` mounts a bucket with FUSE. The service stays the source of truth. If an upload fails, `close`
  returns an error and the file is kept and uploaded on the next mount, so changes aren't lost without warning. This
  is how workers see their `~/workspace` and `~/shared` folders.
- File names in a folder must differ by more than case, so a bucket can be copied to both Linux and macOS.
- Access tokens are opaque, stored hashed and can be revoked. Each one is limited to a bucket or bucket group, to read
  or write access, and to a set lifetime.

Source: [`cmd/satchelfs_service`](cmd/satchelfs_service), [`cmd/satchelfs`](cmd/satchelfs)

### harness: one agent turn with any harness

`harness run` runs one turn of Claude Code, Codex, Pi or OpenCode without a UI and prints the session as normalized
JSON. Each event is saved to a local SQLite database as it arrives, so you can continue a turn later with
`--resume ID`, and the trace stays on your machine.

- Resume, skills, model choice, MCP servers and file uploads work the same way with every harness.
- Cancelling a turn, or letting it time out, first sends SIGINT to the harness and its child processes, the way a user
  pressing Ctrl-C would. Messages that were already finished can still be resumed.
- MCP servers get secrets as environment variable names that the harness fills in. Secret values are never written to
  files or passed as command-line arguments.
- Approval prompts are turned off, because the harness already runs inside the worker's microVM.

```sh
harness run --harness claude "Summarize the open issues in this repo"
```

Source: [`cmd/harness`](cmd/harness)

### Capabilities

[`assets/`](assets) holds the capabilities that workers are built from. Each one has an install script, files and a
skill, along with integration templates that tell a person which credentials a service needs. To write your own, see
[capabilities.md](assets/core/capabilities/compc/root/usr/share/compc/skills/compc/capabilities.md).

| Brick | Capabilities |
|---|---|
| `core` | compc, node, the harnesses (pi, claude, codex, opencode), git, mise, tea, sqlite, postgres, browser, display, patchright |
| `python` | python (uv) and its package sets |
| `r` | R with pak and its package sets |
| `integrations` | email, gdrive, gcloud, aws, azure, gh, gitlab, cloudflare, and their integration templates |
| `tools` | ffmpeg, documents (LibreOffice, poppler, qpdf, OCR, pandoc) |

## About this source

We publish this code so you can see how Computronium works on your machines. It isn't set up for building your own
binaries, and we don't support that. To run Computronium, use the installer above.

## Contributing

We don't accept pull requests or patches at the moment. Bug reports, questions and feature requests are very welcome
in [GitHub issues](https://github.com/causalens-labs/computronium/issues).

## License

Computronium is licensed under the [Functional Source License, Version 1.1, ALv2 Future License](LICENSE.md)
(FSL-1.1-ALv2). You can use, change and share the code for any purpose except offering a product or service that
competes with Computronium. Two years after each version is published, that version is also available under the
Apache License 2.0.

---

<p align="center"><img src="docs/brand/mark.svg" width="28"><br>A project of <a href="https://causalens.com">causaLens Labs</a></p>
