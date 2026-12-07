# Changing yourself

`compc self` shows what you are: your models with their harnesses, your capabilities, integrations, size, prompt
files and warnings. It ends with the commands that change each. Every change is a new revision of you. Once approved,
it applies from your next run on. A run resuming its lane's session keeps that session's system prompt, which changes
from its next new session; a new model effort applies to the resumed session, which keeps its conversation.

## The easy cases

The commands, the one-line reply and "one request, one proposal" are in
[SKILL.md](SKILL.md#changing-yourself). More on them:

- `compc self set-model` takes PROVIDER/CLASS (and `--harness H`, `--key K`, `--no-default`): what it writes, grants
  and warns: [models.md](models.md#pick-one-for-a-worker). A grant you lack keeps the revision
  proposed: tell the user. A new effort adds a new key: `compc self remove-model KEY` drops the old one.
- A capability is `py_data`, `platform:py_data` or `tenant:py_data@2`; without a version it is `@latest`. One needing
  an unset secret key: [integrations.md](integrations.md#missing-secret-keys). To change
  a capability, push your own version of it: [capabilities.md](capabilities.md#iterate).
- To restrict where your runs connect: `sandbox.egress_hosts` with `compc self edit`, as
  [workers.md](workers.md#egress-and-credentials) says.
- While a proposal of yours waits for a developer, a change needing one adds to it. A `compc self` change command you
  may approve alone becomes current at once, and the proposal is carried forward as a new revision: both lines print.
  `compc self push` never splits: what it pushes joins the waiting proposal.
- A change to your image (capabilities, base image, size) is built after your run ends. Once it builds, Computronium
  tells this lane the revision is live: tell the user and carry on with what waited on it. If that build fails,
  Computronium makes your previous revision current again, makes your change a proposal again and tells this lane why,
  with the end of the build log: tell the user, then fix the cause with `compc self edit` and `compc self push`.

## Approval

You approve your own change when you are self_modifying and it changes no integration, adds no secret or node, widens no
egress (`egress_hosts`, `build_egress_hosts`), raises no resource (cpu, memory, disk, slots, `keep_seconds`), changes no
connector and pins no tenant capability version no developer reviewed (a version you push waits for a developer's
`compc capabilities review`, `latest` tag or approval). With the developer role you approve any. Otherwise it stays
proposed until a developer approves it. Not self_modifying, every change of yours waits for a developer: prompts,
`sop.env`, removing a capability, narrowing egress alike.

## Prompts and other files

```
compc self edit                                 # your files into ~/proposal; prints their paths; then edit them
compc self diff                                 # what your edits change, and problems
compc self push                                 # proposes ~/proposal, approved when you may
```

`compc self push` checks the files first: on a problem it prints it as file:line and pushes nothing, so fix it and push
again. `compc self edit DIR` and `compc self push DIR` use another directory. To change it again, edit and push the
same directory. While you have an open proposal, `compc self push` refuses a checkout of anything else, as it would
propose a second revision: check out again and redo your edits there. A leftover `~/proposal` of an older revision
makes `compc self edit` stop with "stale checkout": copy your edits out, `rm -rf ~/proposal`, then run it again. The
files, cheapest change first:

- `sop.env`: knobs the run reads, `KEY=value` lines, the value literal (no quotes). `MODEL` (the default model's
  `models.json` key) changes with `compc self set-model` and `default-model`. `RESUME_MAX_AGE`, `RESUME_MAX_CONTEXT`
  and `TRANSCRIPT_MAX_BYTES` size what each run sees. Prefer a value here over any other edit. Never a secret: keys
  ending `_KEY`, `_TOKEN`, `_SECRET` or `_PASSWORD` are refused.
- `models.json`: `{KEY: model}`; a model is `{"model_provider": {"type", "extra"}, "id", "params", "provider_ref",
  "harness"}`, as `compc self set-model` writes it (`provider_ref` names the compc provider; harness ignores it). With
  two or more, a lane's env picks one through `MODEL`. A broken `models.json`, or a `MODEL` it lacks, saves with a
  warning but fails the run.
- `prompts/`: `system_PERSONA.md` is your system prompt, `message_PERSONA.md` each run's message, `resume_PERSONA.md`
  the message when resuming your last session, for the lane's persona ([Personas and lane env](#personas-and-lane-env)).
  `{{sh: CMD}}` in them becomes CMD's output, with `sop.env` in its env.
- `skills/NAME/`: a skill you learned, an Agent Skill whose `SKILL.md` is named `NAME`
  ([Skills you learn](#skills-you-learn)).
- `setup.sh`: sets each run's VM up before harness: repos, dependencies ([vm.md](vm.md#setupsh)). A failure only
  shows in `<vm>`; the run goes on.
- `run.sh` (or another single `run.*`): the lane run itself ([sop.md](sop.md#the-run-script)). It reads the prompts
  with `compc sop cat` and runs harness. Edit it only when `sop.env` and the prompts cannot do it: a broken one breaks
  every later run.
- `worker.yaml`: `compc self add-capability`, `remove-capability`, `add-integration`, `remove-integration` and
  `set-size` change most of it.
  - `integrations`: your tenant's integration slugs; adding or removing one adds or drops its capabilities on push
    ([integrations.md](integrations.md)).
  - `lane_env`: [Personas and lane env](#personas-and-lane-env).
  - `sandbox`: image, cpu, memory, capabilities in build order, mounts, `egress_hosts`, `build_egress_hosts`,
    `keep_seconds` ([vm.md](vm.md#kept-vms)).
  - `timeout`: seconds a run may take.
  - `reminders`: synced when the revision becomes current ([SKILL.md](SKILL.md#reminders)).
  - `connectors`: subscribe you to inbound connectors your integrations own, routing their events to your lanes
    ([connectors.md](connectors.md)).

Anything else in the directory is not pushed.

## Skills you learn

Asked to remember how you did something ("save this as a skill"), write it as a skill of your own: a procedure in
`skills/NAME/SKILL.md` of your files, NAME lowercase `a-z0-9_-` starting with a letter or digit, and no capability
skill's name, which it would replace. Each run writes your skills to `~/.harness/sop_skills/`: a new session loads them
like capability skills, and a resumed one's message lists those added, changed or removed.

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

`MODEL` needs no `lane_env` entry: with two or more models, a lane's env may set it to any `models.json` key. A run whose
lane names a key since removed runs the default and warns in its log.

`compc self` lists what `lane_env` allows. Read and set a lane's env, each value one `lane_env` allows:

```
compc threads show 4                                   # its lane_env: line
compc lanes get thread_4                               # the same, on the lane
compc threads create "Review" "Please review PR 431." --env PERSONA=reviewer
compc threads set-env 4 PERSONA=reviewer               # replaces the thread's and its lane's; no KEY=VALUE clears it
compc lanes set daily --env PERSONA=reviewer           # a lane without a thread; --env '' clears it
```

A change applies from the lane's next run.
