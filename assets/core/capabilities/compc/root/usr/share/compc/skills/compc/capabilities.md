# Writing a capability

A capability is one thing a worker's image gets: a tool's install, its skill, its MCP servers, a background service,
contexts a user attaches to a message. Models are not capabilities: model providers serve them ([models.md](models.md)).
`compc capabilities --help` documents refs, versions, `latest` and who may push. The platform's own make good examples:
`compc capabilities checkout SLUG@latest` unpacks one.

## Layout

```
<slug>/
  asset.json       {"name", "description", "version"[, "min_compc_version"]}: what search shows; not packed
  capability.json  the manifest: skills, mcp_servers, dependencies, contexts, secrets, egress_hosts
                   (`compc capabilities get REF` shows one)
  install.sh       optional, run as root at image build after every payload is unpacked, in ref order
  root/            optional, unpacked over /
```

- **install.sh**: POSIX sh, `set -eu`, Ubuntu 24.04 (apt) unless it says otherwise. Pin what it installs and make
  `version` that package's version (`pi@1.6.0`), `1` when nothing is pinned. End with a check that fails the build
  when the install did not take (run the tool once, as `worker` with `runuser -u worker --`, under `timeout` if it can
  hang).
- **dependencies**: advice only (`platform:node@latest`): `compc workers create` and `compc self add-capability` add
  missing ones, a build never adds them, so an install checks what it needs and fails naming the capability to add
  first.
- **skill**: `root/usr/share/<slug>/skills/<name>/SKILL.md`, listed in `skills` with that dir as `path`.
- **cache**: `root/etc/comp/cache.d/<slug>.json` adds compc caches (`compc cache -h`), e.g. patchright's Chrome logins.
- **env**: `root/etc/profile.d/<slug>.sh` reaches login shells only, not the harness. Env a run needs goes in a
  service's `export`, an MCP server's `env`, or a wrapper script on `PATH`.
- **mcp_servers**: each `{"name", "command", "env"}` is a stdio MCP server harness gives the run's claude, codex, pi,
  opencode, agy or dsh session, `command` as argv. Its env has its `env` and each of the capability's `secrets` keys the run's env
  sets, and under claude, pi, opencode or agy the rest of the run's env too (in a lane run, the model providers' keys and credential placeholders; a server whose keys that env lacks reads them itself, through `harness run --mcp-secrets-command`); dsh passes that rest without names holding KEY, TOKEN, SECRET or PASSWORD. `{"name", "url",
  "headers"}` is a remote one (a GitHub PAT, a Linear key, a gateway's key): a header value is a literal without `$`,
  `{` or `}`, `${KEY}`, or `Bearer ${KEY}` for `Authorization`, `KEY` one of its `secrets`, passed by name only. Put the
  key in a credential whose `--host` is the server's host, list that host in the manifest's `egress_hosts`, and use
  `https` on the default port: the sandbox holds a placeholder.

## Secrets

`secrets` names the keys the capability needs, in groups any one key of which does:

```json
"secrets": [["ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN"]]
```

It is a hint, never checked at run time: a revision whose integrations' secrets set none of a group warns, naming the
integrations that would, and its MCP servers get those keys (codex servers no other secret). What a person provides
and how to get it is an integration template's job, not the capability's: write one next to it in the brick's
`integrations/<slug>.json` ([integrations.md](integrations.md#templates)).

## Egress hints

`egress_hosts` lists the hosts the capability's tools reach in lane runs, `build_egress_hosts` those its `install.sh`
reaches: hostnames, `*.suffix`, IPs or CIDRs. `[]` means none, absent means unknown, and `"*"` means its tools also
reach hosts the task or user picks (a browser, a mail client). List every host runs reach, API and auth hosts
included; leave `build_egress_hosts` unset unless you know them. How a worker's own lists use these hints:
[workers.md](workers.md#egress-and-credentials).

## Contexts

`contexts` are what a user picks in the thread composer's "Add files or contexts" dialog. Each one's `injection` goes before
their message, as `<context capability="platform:r_did" slug="diff-in-diff">INJECTION</context>`.

```json
"contexts": [{"slug": "diff-in-diff", "category": "analysis",
  "description": "Measure a rollout's effect by comparing before and after against a comparison group",
  "injection": "Load the r_did skill and follow it for this analysis, with did, fixest and HonestDiD in R."}]
```

- **slug**: `^[a-z0-9][a-z0-9._-]{0,63}$`, unique in the manifest; at most 20 contexts.
- **category**: `setup`, `platform` (compc), `analysis` (languages, packages, methods), `integrations`
  (outside services: Slack, Drive, GitHub, Google Cloud) or `tools` (CLIs and local services: git, databases, browsers).
- **description**, at most 200 characters: what the user reads in the picker. Plain words for a non-developer: the task
  it helps with, not the tool's internals.
- **injection**, at most 2000 characters: what the worker reads. Short and imperative. With a skill, name it to load
  ("Load the r_did skill and follow it"); without one, say what is installed and where, and to use it. Add where
  results go when that matters. Without a needed secret: "add the integration for it (`compc integrations list`), else
  tell the user to create one from the TEMPLATE template".
- **first_thread**: `true` pre-selects it on a worker's first thread, as compc's `setup-interview`.
- One context per capability, more only for distinct tasks (compc: setup, self-edit, schedule, memory). Infrastructure
  nobody asks for by name (harnesses, node, display) has none.

## Services

A process that should always run in the VM (a database, a display, a browser) is a service, never something a run or
its `setup.sh` starts. `root/etc/sandbox/services.d/<name>.json` declares it:

```json
{"user": "postgres", "command": ["/usr/local/lib/postgres/service"],
 "ready": ["pg_isready", "-q", "-h", "127.0.0.1"], "runtime_dir": "postgresql",
 "export": {"DATABASE_URL": "postgresql://worker@127.0.0.1:5432/worker"}}
```

`sandbox-agent services --help` has the full spec. It runs from boot as its user, in the foreground (exec the daemon or
forward SIGTERM), restarted when it exits, and outlives runs in a kept VM. Runs never wait for it; `export` reaches
every run's env and `<vm>` shows its state. `runtime_dir` makes `/run/<dir>`, which a boot wipes, owned by
`user` before every start: put sockets there. The image build starts every service and fails unless `ready` passes, so
`ready` must prove it works. Log: `/var/log/sandbox-services/<name>.log`. The platform's postgres is the example.

## Iterate

To change a capability, push your own copy as a tenant capability and use its version:

```sh
compc capabilities search "postgres"                           # capabilities you can add, best match first
compc capabilities checkout platform:postgres@latest /tmp/pg   # or start a new dir
# edit; then raise "version" in /tmp/pg/asset.json, e.g. "1" -> "2"
compc capabilities push /tmp/pg --to tenant:pg                 # prints tenant:pg@N pushed
```

Then name the pushed version in a revision's `sandbox.capabilities`: `compc self edit`, replace
`platform:postgres@latest` with `tenant:pg@N` in `~/proposal/worker.yaml`, and `compc self push -m TEXT`; or `compc self
add-capability tenant:pg@N -m TEXT`. Name your versions by number: your pushes do not move `latest`. An edited payload at a
version that exists is refused, so each edit raises `asset.json`'s version.

A ref names its version (or `latest`'s) when the image builds. A member's version waits for a developer's review
(`compc capabilities review tenant:pg@N`) before a worker approves its own revision naming it, and a build refuses it
until then. The image rebuilds when refs change (a moved `latest` or a replaced version alone needs `compc workers rebuild-image`), and a failed
build's log shows the failing install or service check.
