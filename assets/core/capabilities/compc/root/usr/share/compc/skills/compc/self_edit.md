# Changing yourself

`compc self` shows what you are: your model and harness, your capabilities, integrations, size, prompt files and warnings. It ends with the commands that change each. Every change is a new revision of you. Once
approved, it applies from your next run on. A run resuming its lane's session keeps that session's system prompt, which
changes from its next new session; a new model effort applies to the resumed session, which keeps its conversation.

## The easy cases

```
compc self set-model gemini/gemini-3.8-flash --param effort=high   # model: PROVIDER/CLASS, its params, --harness H
compc self add-capability py_data                     # a capability: py_data, platform:py_data or tenant:py_data@2
compc self remove-capability py_data                  # drop it at any tag; its dependencies stay
compc self add-integration github                     # a service: capabilities with their secrets (integrations.md)
compc self remove-integration github                  # drop it and its pieces no other integration of yours brings
compc self set-size --cpu 2 --memory-mib 4096         # cpu, memory or disk; only the flags you pass change
compc self abandon                                    # drop your open proposal
```

- `compc self set-model` takes a class of a model provider: `compc models providers list` shows the providers (with the
  harnesses each runs on, the native one first), `compc models classes list PROVIDER` their classes and parameters.
  Computronium writes `models.json`'s `default` and `sop.env`'s `MODEL=default` and `HARNESS` (default the provider's native
  one), grants the provider's secret and adds `platform:HARNESS@latest` and the provider's capabilities unless you have
  that slug. Old capabilities and grants stay. Granting a secret you lack needs a developer: the revision stays proposed, tell
  the user. A `warning:` names a param or harness the class or provider does not take, or a capability not found.
- A capability without a version is `@latest`. One needing a secret key your integrations leave unset makes
  `compc self add-capability` name the integrations that set it: add one ([Missing secret keys](#missing-secret-keys)).
- To restrict where your runs connect, set `worker.yaml`'s `sandbox.egress_hosts` to just the hosts your work calls, e.g.
  your model's endpoint. Computronium, your storage node and your secrets' hosts stay reachable without being listed. Empty is
  unrestricted. Capabilities' `install.sh` (their `npm install`, `pip install`) runs at image build under
  `build_egress_hosts`, so runtime egress never limits it. Your `setup.sh` runs at each run's start, so its hosts must be
  listed. Prefer build-time installs; list package registries only when runs install at runtime, e.g. a codebase's
  dependencies you are working on. The revision warns of hosts your capabilities' tools reach: list them only if your
  runs use those tools. Narrowing approves as any change.
- When your `egress_hosts` or `build_egress_hosts` is restricted, `compc self add-capability` prints an `egress:` line
  naming the hosts the capability reaches outside it, and the revision warns of them. Add those it needs to
  `worker.yaml`'s `sandbox` with `compc self edit`; a developer approves widening egress.
- Each command ends with a line like these. `revision N is current: ...` means done. `revision N proposed: REASON; every
  change in it waits: ...` means it waits, whole: every change it holds, not only the one REASON names, applies only once a
  developer approves it. Either way your reply is one line: what changed, N and which, e.g.
  "Effort is now high: revision 4, current from my next run" or "Added py_data and the new job section: revision 4,
  waiting for a developer to approve it". `nothing changed: ...` means you already had it.
- While a proposal of yours waits for a developer, a change needing one adds to it. A `compc self` change command you may
  approve alone becomes current at once, and the proposal is carried forward as a new revision: both lines print.
  `compc self push` never splits: what it pushes joins the waiting proposal.
- Keep one request's changes in one proposal: run these commands first, then `compc self edit` checks out the proposal
  they made, and one `compc self push` adds your edits to it.
- A change to your image (capabilities, base image, size) is built after your run ends. Once it builds, Computronium tells this
  lane the revision is live: tell the user and carry on with what waited on it. If that build fails, Computronium
  makes your previous revision current again, makes your change a proposal again and tells this lane why, with the end of
  the build log: tell the user, then fix the cause with `compc self edit` and `compc self push`.

## Approval

You approve your own change when you are self_modifying and it changes no integration, adds no secret or node, widens no egress
(`egress_hosts`, `build_egress_hosts`), raises no resource (cpu, memory, disk), changes no connector and pins no tenant capability version no developer reviewed (a version
you push waits for a developer's `compc capabilities review`, `latest` tag or approval). With the developer role you approve any. Otherwise it stays proposed until a developer approves it.
Not self_modifying, every change of yours waits for a developer: prompts, `sop.env`, removing
a capability, narrowing egress alike.

## Prompts and other files

```
compc self edit                                 # your files into ~/proposal; prints their paths; then edit them
compc self diff                                 # what your edits change, and problems
compc self push                                 # proposes ~/proposal, approved when you may
```

`compc self push` checks the files first: on a problem it prints it as file:line and pushes nothing, so fix it and push
again. `compc self edit DIR` and `compc self push DIR` use another directory. To change it again, edit and push the
same directory. While you have an open proposal, `compc self push` refuses a checkout of anything else, as it would
propose a second revision: check out again and redo your edits there. The files, cheapest change first:

- `sop.env`: knobs the run reads, `KEY=value` lines, the value literal (no quotes). `MODEL` (a `models.json` key) and
  `HARNESS` (claude, codex, pi or opencode) change with `compc self set-model`. `RESUME_MAX_AGE`, `RESUME_MAX_CONTEXT`
  and `TRANSCRIPT_MAX_BYTES` size what each run sees.
  Prefer a value here over any other edit. Never a secret: keys ending `_KEY`, `_TOKEN`, `_SECRET` or `_PASSWORD` are refused.
- `models.json`: `{KEY: model}`, always with `default`; a model is `{"model_provider": {"type", "extra"}, "id",
  "params", "provider_ref"}`, as `compc self set-model` writes it (`provider_ref` names the compc provider; harness
  ignores it). Another key lets a lane's env pick it through `MODEL`. A broken
  `models.json`, or a `MODEL` it lacks, saves with a warning but fails the run.
- `prompts/`: `system_PERSONA.md` is your system prompt, `message_PERSONA.md` each run's message, `resume_PERSONA.md`
  the message when resuming your last session, for the lane's persona (see below). `{{sh: CMD}}` in them becomes CMD's
  output, with `sop.env` in its env.
- `skills/NAME/`: a skill you learned, an Agent Skill whose `SKILL.md` is named `NAME` ([Skills you learn](#skills-you-learn)).
- `setup.sh`: sets each run's VM up before harness: repos, dependencies (see below). A failure only shows in
  `<vm>`; the run goes on.
- `run.sh` (or another single `run.*`): the lane run itself. It reads the prompts with `compc sop cat` and runs
  harness. Edit it only when `sop.env` and the prompts cannot do it: a broken one breaks every later run.
- `worker.yaml`: `integrations`, `lane_env` (see below), the `sandbox` (image, cpu, memory, capabilities in build order, mounts, `egress_hosts`,
  `build_egress_hosts`, `keep_seconds`), `timeout` (seconds a run may take), `reminders` and `connectors`. `integrations` lists your tenant's integration slugs: adding or removing one there adds or drops its capabilities on push, and a developer approves any change ([integrations.md](integrations.md)). `compc self add-capability`, `remove-capability`, `add-integration`, `remove-integration` and `set-size` change most of it.
  Its reminders are synced when the revision becomes current: added, changed and removed. Ones made with `compc reminders create`
  are never touched. `connectors` subscribe you to the tenant's inbound connectors, routing their events to your lanes ([connectors.md](connectors.md)); a developer approves
  any change to them; each names an inbound connector one of your integrations owns. An MCP server of your integrations
  failing with "a developer must reconnect it": tell the user ([mcp_connections.md](mcp_connections.md)).

Anything else in the directory is not pushed.

## Skills you learn

Asked to remember how you did something ("save this as a skill"), write it as a skill of your own: a procedure in
`skills/NAME/SKILL.md` of your files, NAME lowercase `a-z0-9_` and no capability skill's name, which it would replace. Each run writes your skills to `~/.harness/sop_skills/`:
a new session loads them like capability skills, and a resumed one's message lists those added, changed or removed.

```
compc self edit                                  # then write ~/proposal/skills/NAME/SKILL.md
compc self push                                  # a revision like any other change: approved when you may
```

- Draft it from what worked in this lane's transcript, not from memory: the steps that worked, not the dead ends.
- Frontmatter: `name: NAME` and a `description` saying when to use it in one sentence ("Use when asked for the weekly
  ops report"). The body: inputs, steps with exact commands, how to check it worked, and which steps need a person's
  yes (sending, deleting, paying).
- Keep it generic: names, channels and ids go in memory. Edit a skill that covers the task rather than adding another.
- Not a skill: a one-off, an environment failure ("tool X was down"), a secret, a one-line rule (put that in memory or
  your system prompt).
- Extra files (templates, scripts) go beside `SKILL.md` and it says when to read them.

## Personas and lane env

A lane's env overrides `sop.env` keys for that lane's runs. `worker.yaml`'s `lane_env` lists the keys it may override
and their allowed values (`"*"` is any value). Users pick them per thread with the cog in the thread's header
(Thread configuration). `PERSONA` picks the prompts: a lane with `PERSONA=reviewer` runs `prompts/*_reviewer.md`. To
add a persona:

1. `compc self edit`.
2. Add `prompts/system_reviewer.md`, `prompts/message_reviewer.md` and `prompts/resume_reviewer.md`: all three, or its
   runs fail. Copy the `_default` ones and change them.
3. Add it to `worker.yaml`: `lane_env: {PERSONA: [default, reviewer]}`.
4. `compc self diff`, then `compc self push`.

`compc self` lists what `lane_env` allows. Read and set a lane's env, each value one `lane_env` allows:

```
compc threads show 4                                   # its lane_env: line
compc lanes get thread_4                               # the same, on the lane
compc threads create "Review" "Please review PR 431." --env PERSONA=reviewer
compc threads set-env 4 PERSONA=reviewer               # replaces the thread's and its lane's; no KEY=VALUE clears it
compc lanes set daily --env PERSONA=reviewer           # a lane without a thread; --env '' clears it
```

A change applies from the lane's next run.

## Where files live in a run

- `~/proposal`, `/tmp` and the rest of the VM: scratch work goes here. The lane's next run may find them in a kept VM,
  but must not count on it. A leftover `~/proposal` of an older revision makes `compc self edit` stop with "stale
  checkout": copy your edits out, `rm -rf ~/proposal`, then run it again.
- `~/workspace`: this lane's files, kept across its runs: a thread's files, shown on the thread. Only work for the
  user, never your own files. Each write is a version, so draft in `/tmp` and copy in once. Never a repo, build or
  dependencies: those go in `~/src` or `/tmp`.
- `~/shared`: kept across runs, shared by all your lanes. Work that spans runs and lanes.
- `~/cache_self`: this lane's cache, which may be dropped at any time.
- `~/cache_shared`: shared by all your lanes, caches written by `compc cache with`; the least recently used are dropped
  when it is full.

## Keeping your VM set up

A lane's next run often finds the VM its last run left, files included ([sop.md](sop.md#a-lane-run) says how long),
but the node may drop it sooner, and a new image, egress or credentials start a fresh one: then a repo you cloned or
packages you installed are gone. Put that setup in `setup.sh` instead of redoing it by hand. It runs again in a kept VM
that was stopped and booted, so its steps must tolerate their own leftovers. `run.sh` runs it with `compc sop setup`
before harness, and `<vm>` in your message says whether the VM is fresh or kept and shows each step's outcome. Cache slow steps with `compc cache with`: a hit restores the dirs and skips the command.

```
compc step clone-repo -- sh -c 'git -C ~/repo pull --ff-only 2>/dev/null || git clone https://forgejo.example/org/repo ~/repo'
cd ~/repo || exit 1
compc cache with gomod --hash go.sum ~/go/pkg/mod -- go mod download
compc cache with node-modules --hash package-lock.json ~/repo/node_modules -- npm ci
```

- setup.sh runs without `set -e`: a failed step does not stop the rest. Guard a line that needs an earlier step, as
  `cd ~/repo || exit 1` does after the clone.
- setup.sh runs in its own process with your granted secrets in its env: its `export`s and `cd` do not reach harness.
- Services such as postgres come with their capability: they run on their own from boot, restarted when they exit,
  and `<vm>` shows each one's state. Neither you nor setup.sh start or stop them. `sandbox-agent services status`
  shows them, their logs are in `/var/log/sandbox-services/NAME.log`.
- Runs, setup.sh included, reach only `egress_hosts`; `build_egress_hosts` is a separate list, used only while your
  image builds. Install tools (mise, node, gh) into the image with a capability (`compc capabilities search TOOL`)
  rather than downloading them each run.
  setup.sh is for this lane's repos and their dependencies, cached with `compc cache with`: their registries need to be
  in `egress_hosts`.
- Never print a secret: setup.sh's last stderr lines show in `<vm>`, which goes into your prompt and transcript.
- The key is NAME, the `--hash` files, the command, the dirs and your image: change any and the next run misses, runs the
  command and saves again. A miss saves only when the command exits 0.
- A save keeps the dirs whole, minus the cache policy's drop globs (credentials, `__pycache__`). To keep less, name
  narrower dirs (`~/repo/.git`, then `git checkout` after), or delete in the command: the save runs after it exits.
  `compc cache with node --hash package-lock.json ~/repo/node_modules -- sh -c 'npm ci && rm -rf node_modules/.cache'`
- Every lane of yours restores what you save, so keep secrets out: `git clone https://TOKEN@host/repo` writes the token
  into `.git/config`. Clone through a granted credential, or scrub it in the command with `git remote set-url`.
  A revoked or rotated secret stays in caches already saved: `compc cache rm --shared NAME` drops them.
- Test an edit in this VM before pushing: `compc sop setup --file ~/proposal/setup.sh`, then `compc vm status`.
- `compc cache ls --shared` lists the entries, `compc cache rm --shared NAME` drops one.

## Missing secret keys

A `warning:` line names a capability of yours and the secret keys it needs, any one of which does, that none of your
secrets sets. The revision still saves, but whatever needs that key runs without it: its harness fails to authenticate,
its MCP servers and tools lack the key. Add an integration the warning or `compc integrations list` names with
`compc self add-integration SLUG` (a developer approves it). None fits: find its template and tell the user what to
create ([integrations.md](integrations.md)), in plain words, and never ask for a value in the thread. A model's key:
[models.md](models.md#harness-auth).

## Your own version of a capability

To change a capability, push your own copy as a tenant capability and use its version:

```
compc capabilities search "python data"                   # capabilities you can add, best match first
compc capabilities checkout platform:py_data@latest /tmp/py_data
# edit; then raise "version" in /tmp/py_data/asset.json, e.g. "1" -> "2"
compc capabilities push /tmp/py_data --to tenant:py_data    # prints tenant:py_data@2 pushed
```

Then `compc self edit`, replace `platform:py_data@latest` with `tenant:py_data@2` in `~/proposal/worker.yaml`'s
`sandbox.capabilities`, and `compc self push`. Name your versions by number: your pushes do not move `latest`. An
edited payload at a version that exists is refused, so each edit raises the version.
