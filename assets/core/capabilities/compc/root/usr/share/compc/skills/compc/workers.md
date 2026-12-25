# Running workers

For developers creating, talking to, debugging and changing workers. Every command's `--help` has its flags. `--worker`
defaults to the caller when it is a worker, a thread key argument to `$COMPC_LANE`.

## Create one

Needs an infra and a storage node connected to the tenant, and worker defaults set ([platform.md](platform.md)).

```sh
compc workers create triage --name Triage --cpu 2 --memory-mib 4096 --disk-gib 20 --slots 2 --model gemini/gemini-3.8-flash
compc workers create triage --name Triage     # size, model and the rest from the tenant's worker defaults
compc workers get triage     # groups ready, image unbuilt -> queued -> building -> ready (or failed)
```

- A tenant default applies only when create leaves its flag out; a flag given replaces it whole, nothing merges
  (`--cpu`, `--memory-mib`, `--disk-gib`, `--slots`, `--model`, `--tiny-model`, `--capability`, `--integration`). The
  platform's default capabilities go first, and a later capability of the same slug (e.g. `--capability
  tenant:python@2` over a default `platform:python@1`) replaces one. Each `--capability`'s and each default's missing dependencies are added
  right before it, by `compc` and by the server alike (so also from the web UI). `--capability ''` or `--integration ''` gives none. A default capability that is not found refuses the create, naming its level and the fix.
- The new worker stores only the SOP files that differ from the platform's defaults, and `MODEL` and `TINY_MODEL` in
  `sop.env`; it inherits the rest at each run ([sop.md](sop.md#inherit-override)).
- `--model PROVIDER/CLASS` (`--param NAME=VALUE`, `--harness H`, `--key K`) gives its model, replacing the default
  SOP's. Repeat it for several, each with its options inline: `--model anthropic/claude-opus-5-5,effort=high,key=deep
  --model gemini/gemini-3.8-flash`. The first is the default unless `--default-model KEY`. What that writes, grants and
  adds is in [models.md](models.md#pick-one-for-a-worker). Without it the worker runs the default SOP's model. `compc
  self set-model --worker SLUG` adds more later.
- A developer sets the tenant's (model, tiny model, capabilities, integrations, size) with `compc tenants config
  worker-defaults get|set|clear`, whose `--help` says how each applies; the tiny model is in
  [models.md](models.md#the-tiny-model). Existing workers keep theirs. The web UI's create page starts from them and
  sends every field, so it creates what it shows; its Tenant configuration page, in the user menu, shows them read-only.
- Computronium's loop builds the image in the background. Lanes run only once it is `ready`.
- Approving a revision builds again only when an image input changes: node, base image, capability refs or
  `build_egress_hosts`. A build names the versions refs name (a version, or `latest`'s) when it starts, so a moved `latest` needs
  `compc workers rebuild-image`; it refuses a tenant version no developer reviewed (`compc capabilities review`).
  A cpu, memory, disk or slots change alone resizes the image on its node without a build, once running lane runs end;
  each lane's next run gets a fresh VM, as a kept VM is reused only at the same size. Secrets, SOP files (`setup.sh`,
  prompts), mounts and `egress_hosts` reach each lane run at its start, so changing them never rebuilds.
- A failed build is not retried by itself. `compc workers rebuild-image triage` (Rebuild image on the About page; a
  human member who may use the worker or a developer may run it, a member worker only for the
  [action VM](actions.md) of an action it may call) builds again from the
  current revision with the same inputs, e.g. after a fix outside the revision, a moved base image tag, a Computronium
  deploy. Running lane runs keep their image, and new ones start on the last built image, with the revision it was
  built for, until the new one is built. Moving `latest` or replacing a version the image's refs name, or a Computronium deploy
  that changes the runtime, marks it out of date; `compc workers get triage` shows why, and only a rebuild clears it.
- `compc workers clone triage --slug triage2` (the About page's Clone worker) copies a worker's current revision
  (same pins), flags and memory, not its threads. The clone builds its own image.

## Egress and credentials

`worker.yaml`'s `sandbox.egress_hosts` (`--egress-host`) limits where lane runs connect: hostnames, `*.suffix` (its
subdomains only), IPs or CIDRs. Empty is unrestricted. Computronium, the worker's storage node and its credentials'
hosts ([integrations.md](integrations.md#secrets)) stay reachable without being listed. To restrict it, list just the
hosts the work calls, e.g. the model's endpoint.

`sandbox.build_egress_hosts` (`--build-egress-host`) does the same for image builds, e.g. `archive.ubuntu.com` for apt;
Computronium stays reachable. A change rebuilds the image. Capabilities' `install.sh` (their `npm install`, `pip
install`) runs at image build under it, so `egress_hosts` never limits it. Lane runs, `setup.sh` included (it runs at
each run's start), use only `egress_hosts`. Prefer build-time installs: install tools (mise, node, gh) with a
capability (`compc capabilities search TOOL` finds one), not in each run. List package registries in `egress_hosts`
only when runs install at runtime, e.g. the dependencies of a codebase being worked on.

A capability's manifest hints at the hosts it reaches, which `compc capabilities get REF@VERSION` shows. When a list is
restricted, `compc workers create` and `compc self add-capability` print an `egress:` line naming the hosts it leaves
out, and a revision warns of each host its capabilities reach outside its lists (with its secrets' hosts). Nothing is
added for you: list one only if runs use the tool reaching it. Widening egress needs a developer's approval; narrowing
approves as any change.

Credentials come from the secrets of the worker's integrations, granted on approval: how each kind reaches a lane run
is in [integrations.md](integrations.md#secrets).

```sh
compc workers create coder --cpu 2 --memory-mib 4096 --disk-gib 20 --slots 1 \
  --egress-host '*.pypi.org' --integration github
```

## Kept VMs

How the infra node keeps a lane's VM between runs (`sandbox.keep_seconds`): [vm.md](vm.md#kept-vms). Changing
`keep_seconds` does not rebuild the image. A worker disabled and enabled again may resume on its kept VMs: for a fresh
start, approve `keep_seconds: 0` or a rebuild meanwhile.

## Talk to it

Each thread of its board wakes the worker there, and its replies post back to it. Threads its reminders and connectors
open are background threads, out of the default list.

```sh
compc delegate triage "Sort issue 12" "Please sort it."   # prints 1
compc delegate triage "Sort Q4" "Please sort it." --attach q4.csv   # the file first, then one wake
compc threads show 1 --worker triage
compc inbox                                   # threads with news you posted on or were @mentioned in, calls to approve
compc threads list --background --worker triage   # its background threads too
```

## See what it does

```sh
compc lanes list --worker triage                       # run state and summary per thread
compc lanes transcript thread_1 --worker triage        # the thread as the worker's prompt reads it
compc lanes search "deploy key" --worker triage        # its threads' messages, connector events and text, best first
compc lanes trace thread_1 --worker triage --last 20   # every row, compc's run elements included
compc lanes trace thread_1 --worker triage --grep "exit 1"   # the n of each row holding every word
compc lanes tool thread_1 42 --worker triage           # tool call 42's input and output as plain text
compc lanes runs thread_1 --worker triage              # each run's kind (sop or hold), status and exit code
compc lanes cancel thread_1 --worker triage            # end the live run and drop the queue; a hold run ends alone
```

A failed run requeues its events and retries after 2, 10, 50, then 250 minutes. The fifth failure gives up and drops
the queue. Approving a revision, a new post on the thread or the lane page's Retry now retries a backing-off thread
at once. A run's stderr tail is on its `run_ended` element in the trace; a worker image the node refuses (e.g. over its
capacity) shows on `compc workers get` as the image's error, and its threads wait.

## Change it

The easy way, for a developer, human or worker: `compc self` with `--worker SLUG` shows that worker and changes it one
command at a time, approved at once. It builds on your own open proposal on that worker, if any.

```sh
compc self --worker triage                              # its model, capabilities, integrations, size, files
compc self set-model gemini/gemini-3.8-pro --worker triage -m "Harder tickets need a stronger model"
compc self add-capability py_data --worker triage -m "Chart ticket volume"
compc self edit --worker triage                         # its files into ~/proposal-triage; then compc self push ~/proposal-triage -m TEXT
```

A revision is the worker's whole config and its own SOP files. Change it as files ([self_edit.md](self_edit.md) describes them),
then approve:

```sh
compc workers checkout triage /tmp/triage
compc workers status /tmp/triage
compc workers push /tmp/triage -m "Shorter replies"    # proposes revision N; -m (what and why) is required
compc revisions diff N --worker triage
compc revisions approve N --worker triage              # approving an older revision rolls back
```

Approval is refused while the sandbox's cpu, memory or disk times its slots exceeds its infra node's capacity; the
proposal's warnings say so.

The worker's own fields (name, description, role, `self_modifying`, `access`) change with `compc workers update`; a worker renames
itself with `compc set-name NAME`.
`access` says who besides developers and the worker itself may use it: `humans` (every human member, the default),
`everyone` (workers too) or `grants` (nobody else). Grants add users and workers in every mode:
`compc workers grant|revoke SLUG --user NAME --worker SLUG`, listed by `compc workers grants SLUG`.
Writing a SOP: [sop.md](sop.md). A capability: [capabilities.md](capabilities.md).

## Reminders

`worker.yaml`'s `reminders` each fire on their thread (`thread_key`); how they sync with runtime ones and fire:
[SKILL.md](SKILL.md#reminders).

## Connectors

`worker.yaml`'s `connectors` route the tenant's inbound connectors' events to the worker's threads:
[connectors.md](connectors.md).

## Integrations

`worker.yaml`'s `integrations` names the tenant's integrations the worker uses: [integrations.md](integrations.md),
their MCP connections [mcp_connections.md](mcp_connections.md).

## Memory

A worker's memory bank holds stores of short numbered entries its runs see in their prompt, live across its threads (how
a worker uses it: [SKILL.md](SKILL.md#memory)). The worker, any human member who may use it and developers add,
correct or delete entries; only its owner or a developer, human, pins one, and nobody else changes a pinned one. Give a worker a store with
guidance saying what belongs, so it knows when to write and read it.

```sh
compc memory show --worker triage
compc memory add notes "Reports go to #finance, never by email." --pin --worker triage
compc memory stores create glossary --guidance "Team jargon and what it means." --worker triage   # developers
compc memory stores update notes --max-chars 2000 --worker triage   # developers
```
