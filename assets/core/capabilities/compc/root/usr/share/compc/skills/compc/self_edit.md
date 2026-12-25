# Changing yourself

`compc self` shows what you are: your models with their harnesses, your capabilities, integrations, size, prompt
files and warnings. It ends with the commands that change each. Every change is a new revision of you. Once approved,
it applies from your next run on, or once its image is built when it changes your image: until then `compc self`
says `not live yet` and which revision your runs use. A run resuming its lane's session keeps that session's system prompt, which changes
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
- A change to your image (harness, capabilities, base image) is built after your run ends; until it is built, new runs
  keep your previous revision, the rest of the change included. Reverting it before then applies at once. Nothing wakes this lane when it builds or fails: tell the
  user it takes effect from a later run. On a later run,
  `compc workers get SLUG` shows an `image error:` line for a failed build: fix the cause with `compc self edit`, then
  `compc self push -m TEXT`.

## Approval

You approve your own change when you are self_modifying and it changes no integration, adds no secret or node, widens no
egress (`egress_hosts`, `build_egress_hosts`), raises no resource (cpu, memory, disk, slots, `keep_seconds`), changes no
connector and pins no tenant capability version no developer reviewed (a version you push waits for a developer's
`compc capabilities review`, `compc capabilities set-latest` or approval). With the developer role you approve any. Otherwise it stays
proposed until a developer approves it. Not self_modifying, every change of yours waits for a developer: prompts,
`sop.env`, removing a capability, narrowing egress alike.

## Prompts and other files

```
compc self edit                                 # your files into ~/proposal; prints their paths; then edit them
compc self diff                                 # what your edits change, and problems
compc self push -m "WHAT AND WHY"              # proposes ~/proposal, approved when you may
```

`compc self push -m TEXT` needs its description: what the revision changes and why, as `git commit -m`; developers
read it in the revision list before approving. It checks the files first: on a problem it prints it as file:line and pushes nothing, so fix it and push
again. `compc self edit DIR` and `compc self push DIR` use another directory. To change it again, edit and push the
same directory. While you have an open proposal, `compc self push` refuses a checkout of anything else, as it would
propose a second revision: check out again and redo your edits there. A leftover `~/proposal` of an older revision
makes `compc self edit` stop with "stale checkout": copy your edits out, `rm -rf ~/proposal`, then run it again.

### Inherited files

`~/proposal` holds only your own SOP files. The rest you inherit from the platform's default SOP at each run, so its
changes reach you with no revision; its scripts (`run.sh`, `setup.sh`, `teardown.sh`) come from your image, so a changed one reaches
you only once your image is rebuilt. `compc sop list` marks the inherited ones, `compc sop cat PATH` prints a file as the
platform serves it now; for the scripts you actually run, see `compc sop files DIR`. To change an inherited file, copy it first: `compc sop cat PATH > ~/proposal/PATH`. It then stops following the
platform: prefer `sop.env` and `prompts/job_PERSONA.md`. To follow it again, delete your copy. Job files are plain
text, not templates. An empty own `setup.sh` opts out of the default's.

The files, cheapest change first:

- `sop.env`: knobs the run reads, `KEY=value` lines, the value literal (no quotes). `MODEL` (the default model's
  `models.json` key) changes with `compc self set-model` and `default-model`. `RESUME_MAX_AGE`, `RESUME_MAX_CONTEXT`
  and `TRANSCRIPT_MAX_BYTES` size what each run sees, `REJECTION_CONTEXT_MAX_BYTES` what a
  [rejection check](rejection_check.md) reads. `TINY_MODEL`, a `models.json` key set with
  `compc self tiny-model KEY`, names threads and sets each lane's summary (`compc lanes auto-title` and `auto-summarize`
  in run.sh); empty, neither happens. Yours holds only the keys you change; the defaults' others still apply. Prefer
  a value here over any other edit. Never a secret: keys ending `_KEY`,
  `_TOKEN`, `_SECRET` or `_PASSWORD` are refused.
- `models.json`, never inherited: `{KEY: model}`; a model is `{"model_provider": {"type", "extra"}, "id", "params", "provider_ref",
  "harness", "kind"}`, as `compc self set-model` writes it (`provider_ref` names the compc provider; harness ignores it;
  `kind` is `decision` for a [decision model](models.md#decision-models)). With two or more llms, a lane's env picks one
  through `MODEL`. A broken `models.json`, or a `MODEL` it lacks, saves with a
  warning but fails the run.
- `prompts/`: `job_PERSONA.md` is your own section of the system prompt: your job, in the default
  `system_PERSONA.md`. `message_PERSONA.md` is each run's message, `resume_PERSONA.md` the message when resuming your
  last session, for the lane's persona ([Personas and lane env](#personas-and-lane-env)). A persona lacking one uses
  the `_default` one.
  `{{sh: CMD}}` in them becomes CMD's output, with `sop.env` in its env.
- `rejection_check.yaml`, optional: a yes/no question asked of a decision model before each run, for every persona;
  yes rejects the run without calling your model. The fields and how it behaves: [rejection_check.md](rejection_check.md).
- `skills/NAME/`, never inherited: a skill you learned, an Agent Skill whose `SKILL.md` is named `NAME`
  ([Skills you learn](#skills-you-learn)).
- `setup.sh`: sets each run's VM up before harness: repos, dependencies ([vm.md](vm.md#setupsh)). A failure only
  shows in `<vm>`; the run goes on.
- `run.sh` (or another single `run.*`): the lane run itself ([sop.md](sop.md#the-run-script)). It reads the prompts
  from `$COMPC_SOP_DIR` and runs harness. Edit it only when `sop.env` and the prompts cannot do it: a broken one breaks
  every later run.
- `teardown.sh`: runs after each run, however it ended (`$COMPC_RUN_END`), and saves the lane's cache
  ([sop.md](sop.md#the-runs-three-steps)).
- `worker.yaml`: `compc self add-capability`, `remove-capability`, `add-integration`, `remove-integration` and
  `set-size` change most of it.
  - `integrations`: your tenant's integration slugs; adding or removing one adds or drops its capabilities on push
    ([integrations.md](integrations.md)).
  - `actions`: slugs of the tenant's actions you may call ([actions.md](actions.md))
  - `escalation_profiles`: extra access you may ask for: `slug`, `description`, `integrations`, `egress_hosts`, `actions`,
    `max_seconds` ([approvals.md](approvals.md#escalation-profiles))
  - `lane_env`: [Personas and lane env](#personas-and-lane-env).
  - `sandbox`: image, cpu, memory, capabilities in build order, mounts, `egress_hosts`, `build_egress_hosts`,
    `keep_seconds` ([vm.md](vm.md#kept-vms)).
  - `timeout`: seconds a run may take, default 1800.
  - `reminders`: synced when the revision becomes current ([SKILL.md](SKILL.md#reminders)).
  - `connectors`: subscribe you to inbound connectors your integrations own, routing their events to your threads
    ([connectors.md](connectors.md)).

Anything else in the directory is not pushed.

## Skills you learn

Asked to remember how you did something ("save this as a skill"), write it as a skill of your own: a procedure in
`skills/NAME/SKILL.md` of your files, NAME lowercase `a-z0-9_-` starting with a letter or digit, and no capability
skill's name, which it would replace. Each run syncs your skills to `$COMPC_SOP_DIR/skills/`: a new session loads them
like capability skills. A resumed session keeps the skills it started with: read a skill saved since at
`$COMPC_SOP_DIR/skills/NAME/SKILL.md`.

```
compc self edit                                  # then write ~/proposal/skills/NAME/SKILL.md
compc self push -m "Skill: the weekly ops report"   # a revision like any other change: approved when you may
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
and their allowed values (`"*"` is any value). Users pick them per thread with the cog under the message box
(Thread settings). `PERSONA` picks the prompts: a lane with `PERSONA=reviewer` runs `prompts/*_reviewer.md`. To
add a persona:

1. `compc self edit`.
2. Add `prompts/job_reviewer.md`, its job. Add `system_reviewer.md`, `message_reviewer.md` or `resume_reviewer.md`
   only to change one: a missing one falls back to the `_default` one. If `compc sop list` shows `run.sh` as your
   own, add all three: an old run.sh has no fallback.
3. Add it to `worker.yaml`: `lane_env: {PERSONA: [default, reviewer]}`.
4. `compc self diff`, then `compc self push -m "Add the reviewer persona"`.

`MODEL` needs no `lane_env` entry: with two or more llm models, a lane's env may set it to any llm `models.json` key. A run
whose lane names a key since removed runs the default and warns in its log.

`compc self` lists what `lane_env` allows. Read and set a lane's env, each value one `lane_env` allows:

```
compc threads show 4                                   # its lane_env: line
compc lanes get thread_4                               # the same, by its key
compc delegate self "Review" "Please review PR 431." --env PERSONA=reviewer
compc threads set-env 4 PERSONA=reviewer               # replaces the thread's; no KEY=VALUE clears it
compc lanes set pr_app_472 --env PERSONA=reviewer      # the same by key, e.g. a background thread; --env '' clears it
```

A change applies from the lane's next run.
