# Running workers

For developers creating, talking to, debugging and changing workers. Every command's `--help` has its flags. `--worker`
defaults to the caller when it is a worker, a lane argument to `$COMPC_LANE`.

## Create one

Needs an infra and a storage node connected to the tenant, and worker defaults set ([platform.md](platform.md)).

```sh
compc workers create triage --name Triage --cpu 2 --memory-mib 4096 --disk-gib 20 --slots 2 --model gemini/gemini-3.8-flash
compc workers get triage     # groups ready, image unbuilt -> queued -> building -> ready (or failed)
```

- The platform's default capabilities come first, then each `--capability REF@TAG`. A `--capability` with a default's
  `scope:slug` (e.g. `platform:python@2`) replaces it. Each one's missing dependencies are added right before it.
- `--model PROVIDER/CLASS` (`--param NAME=VALUE`, `--harness H`) sets the SOP's `models.json` `default` and `sop.env`
  `HARNESS`, grants the provider's secret and adds the provider's capabilities. Without it the worker runs the default
  SOP's model. Create adds `sop.env`'s `platform:HARNESS@latest` unless a capability of that slug is there. A param or
  harness the class or provider does not take prints a `warning:`; the worker is created anyway.
- Computronium's loop builds the image in the background. Lanes run only once it is `ready`.
- Approving a revision builds again only when an image input changes: node, base image, capability refs or
  `build_egress_hosts`. A build names the versions refs' tags point at when it starts, so a moved tag needs
  `compc workers rebuild-image`; it refuses a tenant version no developer reviewed (`compc capabilities review`).
  A cpu, memory, disk or slots change alone resizes the image on its node without a build, once running lane runs end;
  kept VMs keep their old size until replaced. Secrets, SOP files (`setup.sh`, prompts), mounts and `egress_hosts`
  reach each lane run at its start, so changing them never rebuilds.
- A failed build is not retried by itself. `compc workers rebuild-image triage` (Rebuild image on the worker or About
  page; a human member who may use the worker or a developer may run it, a member worker may not) builds again from the current revision with the same inputs, e.g. after a fix outside the revision, a moved base
  image tag, a Computronium deploy, or a secret an `install.sh` reads. Running lane runs keep their image, and new ones
  start on the last built image until the new one is built. Moving or deleting a tag the image's refs name, or a
  Computronium deploy that changes the runtime, marks it out of date; `compc workers get triage` shows why, and only a
  rebuild clears it.
- `compc workers clone triage --slug triage2` (the worker page's Clone worker) copies a worker's current revision
  (same pins), flags and memory, not its threads or lanes. The clone builds its own image.

## Egress and credentials

`worker.yaml`'s `sandbox.egress_hosts` (`--egress-host`) limits where lane runs connect: hostnames, `*.suffix` (its
subdomains only), IPs or CIDRs. Empty is unrestricted. Computronium and the worker's storage node stay reachable.
`sandbox.build_egress_hosts` (`--build-egress-host`) does the same for image builds, e.g. `archive.ubuntu.com` for apt;
Computronium stays reachable. A change rebuilds the image. Lane runs, `setup.sh` included, use only `egress_hosts`: install
tools (mise, node, gh) at build time (a capability's `install.sh`, `compc capabilities search TOOL` finds one), not in
each run.

A capability's manifest hints at the hosts it reaches, which `compc capabilities get REF@TAG` shows. When a list is
restricted, `compc workers create` and `compc self add-capability` print the hosts it leaves out, and a revision warns
of each host its capabilities reach outside its lists (with its secrets' hosts). Nothing is added for you.

Secrets come from integrations ([integrations.md](integrations.md)): approving a revision grants every secret its
`integrations` own, and its model provider's. A secret's kind is fixed at create. A worker never reads a
`credential`'s secret values: each set secret key reaches a lane run as an env var holding a placeholder, which the
infra node swaps for the value in request headers of HTTPS calls to its hosts, and those hosts join a restricted
`egress_hosts`. Its public keys (`compc secrets set --public`) stay real values, which `compc secrets exec --granted`
adds. An `env` secret is read with `compc secrets get`. An `ssh_key` signs for lane runs through `SSH_AUTH_SOCK`, and
its private key never enters the VM. New values apply at once to every worker granted the secret, without a revision
or a rebuild.

```sh
compc workers create coder --cpu 2 --memory-mib 4096 --disk-gib 20 --slots 1 \
  --egress-host '*.pypi.org' --integration github
```

## Kept VMs

After a run, the infra node keeps the lane's VM idle for `sandbox.keep_seconds` ([sop.md](sop.md#a-lane-run) has the
default and maximum), and the lane's next run reuses it with the files it left. Idle VMs yield to other work on the
node, which may stop or remove them sooner. `0` never keeps. It does not rebuild the image. A worker disabled and
enabled again may resume on its kept VMs: for a fresh start, approve `keep_seconds: 0` or a rebuild meanwhile.

## Talk to it

Each thread of its board wakes the worker's lane `thread_N`, and its replies post back there.

```sh
compc threads create "Sort issue 12" "Please sort it." --worker triage   # prints 1
compc threads show 1 --worker triage
compc inbox                                   # threads a worker answered since you last posted
compc lanes send daily --worker triage --text "Post the standup."   # a lane without a thread: no reply posted
```

## See what it does

```sh
compc lanes list --worker triage                       # status and summary per lane
compc lanes transcript thread_1 --worker triage        # the lane as the worker's prompt reads it
compc lanes search "deploy key" --worker triage        # its lanes' messages, connector events and text, best first
compc lanes trace thread_1 --worker triage --last 20   # every row, compc's run elements included
compc lanes runs thread_1 --worker triage              # each run's kind (sop or hold), status and exit code
compc lanes cancel thread_1 --worker triage            # end the live run and drop the queue; a hold run ends alone
```

A failed run requeues its events and retries after 2, 10, 50, then 250 minutes. The fifth failure gives up and drops
the queue. Approving a revision, a new post on the lane's thread or the lane page's Retry now retries a backing-off lane
at once. A run's stderr tail is on its `run_ended` element in the trace; a worker image the node refuses (e.g. over its
capacity) shows on `compc workers get` as the image's error, and its lanes wait.

## Change it

The easy way, for a developer, human or worker: `compc self` with `--worker SLUG` shows that worker and changes it one
command at a time, approved at once. It builds on your own open proposal on that worker, if any.

```sh
compc self --worker triage                              # its model, capabilities, integrations, size, files
compc self set-model gemini/gemini-3.8-pro --worker triage
compc self add-capability py_data --worker triage
compc self edit --worker triage                         # its files into ~/proposal-triage; then compc self push ~/proposal-triage
```

A revision is the worker's whole config and SOP. Change it as files ([self_edit.md](self_edit.md) describes them),
then approve:

```sh
compc workers checkout triage /tmp/triage
compc workers status /tmp/triage
compc workers push /tmp/triage                         # proposes revision N
compc revisions diff N --worker triage
compc revisions approve N --worker triage              # approving an older revision rolls back
```

Approval is refused while the sandbox's cpu, memory or disk times its slots exceeds its infra node's capacity; the
proposal's warnings say so.

The worker's own fields (name, description, role, `self_modifying`, `access`) change with `compc workers update`.
`access` says who besides developers and the worker itself may use it: `humans` (every human member, the default),
`everyone` (workers too) or `grants` (nobody else). Grants add users and workers in every mode:
`compc workers grant|revoke SLUG --user NAME --worker SLUG`, listed by `compc workers grants SLUG`.
Writing a SOP: [sop.md](sop.md). A capability: [capabilities.md](capabilities.md).

## Reminders

`worker.yaml`'s `reminders` are the SOP's, synced when a revision becomes current. `compc reminders create|update|delete`
adds runtime ones, which revisions never touch. A runtime edit of a SOP reminder lasts until a revision changes it.
A reminder fires on its lane (`routing_key`, `--lane`); `thread_new` starts a new thread on the worker's board each
fire, titled by its text and fire time, whose lane answers there.

## Connectors

`worker.yaml`'s `connectors` subscribe the worker to the tenant's inbound connectors, e.g. a signed webhook or
Forgejo's PR events, with rules that route them to its lanes. Inbound connectors, writing rules, Forgejo's
facts and finding why a delivery went nowhere: [connectors.md](connectors.md).

## Integrations

`worker.yaml`'s `integrations` names the tenant's integrations the worker uses: their capabilities, secrets, MCP
connections and inbound connectors. Any change to the list needs a developer's approval. Creating one and adding it:
[integrations.md](integrations.md). Connecting MCP connections: [mcp_connections.md](mcp_connections.md).

## Memory

A worker's memory bank holds stores of short numbered entries its runs see in their prompt (`compc memory show`), live
across its lanes. The worker, any human member who may use it and developers add, correct or delete entries; only a human pins one, and a
pinned one no worker changes. Give a worker a store with guidance saying what belongs, so it knows when to write and read
it. A worker trims a full store; only a developer raises its limits.

```sh
compc memory show --worker triage
compc memory add notes "Reports go to #finance, never by email." --pin --worker triage
compc memory stores create glossary --guidance "Team jargon and what it means." --worker triage   # developers
compc memory stores update notes --max-chars 2000 --worker triage   # developers
```
