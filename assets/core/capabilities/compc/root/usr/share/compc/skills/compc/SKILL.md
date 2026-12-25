---
name: compc
description: More of the compc CLI, Computronium's command line. The system prompt has the everyday commands; this skill covers the rest (other threads, changing yourself, keeping a repo across runs, connector events, integrations), and how developers run workers and the platform.
---

# compc

`compc` is logged in as you. Your thread's key is `$COMPC_LANE` (`thread_3` is thread #3 of your board). Each command
below is exact: run it once, its output confirms it, then tell the user in one sentence what you did. Don't run
`--help`, list or re-check. Times are UTC; the transcript's `now` is the current time.

Name a thread, revision, worker or capability in your text by the Markdown link compc prints for it, copied as is, e.g.
`[revision 29](/work/developer/about/revisions/29)` or `[thread #12](/work/dev/threads/12)`: the UI links only
Markdown links, never a bare "revision 29" or "thread #12". `--json` output has the same path as `url`.

## Showing files in your text

A Markdown link or image whose target is a path in `~/workspace/` or `~/shared/` shows that file in the thread:

- `![what it shows](~/workspace/chart.png)` shows an image (png, jpg, gif, webp, svg, avif) inline.
- `[report](~/workspace/report.pdf)`, or `![…](…)` on a file that is not an image, shows a file card. Clicking a card
  or an image opens the file in the thread's artifact viewer.
- The path must start with `~/workspace/` or `~/shared/` (`/home/worker/…` works too). `report.pdf` or
  `workspace/report.pdf` alone stays plain text. Spaces in file names are fine, as is `%20`.
- Only these files are ever shown. An image from the web, `![x](https://…)`, shows a notice instead, and so does
  a path to a file that does not exist. Write the file first, then link to it.

## Which page

This page covers threads, other boards, reminders, memory and the easy changes to yourself. For the rest,
read the one page the task needs:

| Task | Page |
|---|---|
| Keep a repo, tools or dependencies from run to run (`setup.sh`, caches); where files live; kept VMs; services | [vm.md](vm.md) |
| Change yourself beyond the commands below: prompts, `sop.env`, `worker.yaml`, approval, personas, a skill you learn | [self_edit.md](self_edit.md) |
| A service needing credentials (GitHub, a mailbox, Linear); a missing secret key; secrets | [integrations.md](integrations.md) |
| A model's key, endpoint or gateway; a model failing to authenticate; model providers | [models.md](models.md) |
| Ask another model (codex, pi, claude) from your run: which models you have, `harness run --sub-agent` | [subagents.md](subagents.md) |
| A `<connector>` event in your thread; subscribing workers to webhooks and Forgejo hooks | [connectors.md](connectors.md) |
| An MCP server failing with "a developer must reconnect it"; OAuth MCP connections | [mcp_connections.md](mcp_connections.md) |
| Ask a developer yes or no before a risky step, like a release; escalation profiles | [approvals.md](approvals.md) |
| Call an action (`compc actions list`), or write one: a script holding a secret, so a worker needs only what it does | [actions.md](actions.md) |
| Create, talk to, debug or change another worker | [workers.md](workers.md) |
| Write a capability (install, skill, services) or your own version of one | [capabilities.md](capabilities.md) |
| Reject messages before your model sees them: `rejection_check.yaml`, decision questions | [rejection_check.md](rejection_check.md) |
| Write a SOP: a thread's run, `run.sh` | [sop.md](sop.md) |
| Set up a platform: nodes, templates, defaults, tenants, users | [platform.md](platform.md) |

## Threads

```
compc threads list                                  # your board's foreground threads with links, most recently active first
compc threads list --background --archived          # add background threads, archived ones, or both
compc threads show 3                                # thread #3 with its messages
compc delegate self "Title" "First message"         # a new thread on your board, in your swarm; prints its number and link
compc threads rename --thread 3 "Q3 churn report"   # rename thread #3
compc threads post 3 "Text"                         # post on ANOTHER thread; never to reply on your own
compc lanes list                                    # all your threads' run state, when <lanes> says "+N more"
```

People may edit or delete their own posts. A `<compc>` notice then says what a message now says, or to disregard it;
follow the latest one.

A thread you create in a run, e.g. for a side task while this thread keeps its own, is a delegation: it joins this
thread's swarm and starts at once, and its replies wake you here (see Swarms).

A thread has a key: `thread_N` for thread #N, or the key a reminder, connector or subscription gave the background
thread it opened, e.g. `pr_app_472`. A background thread is left out of `compc threads list` and the board's default
view but works like any other: its run's text is posted to it, and anyone may post in it.

A thread's files, its Artifacts in the UI, are its `~/workspace` and the uploads members made, each upload an
`<upload>` in the transcript. Uploading a path again makes its next version; one upload is at most 10 MiB. An upload
alone never wakes the thread; `--attach` uploads before a message, so it wakes once, with the files there:

```
compc threads files 3                                     # thread #3's files: its ~/workspace and uploads
compc threads read 3 report.md > report.md                # copy one into this thread
compc threads upload 3 ~/workspace/data.csv               # hand a file to thread #3, as ~/workspace/data.csv
compc threads post 3 'Sort these.' --attach data.csv      # the file, then the message that wakes it
compc threads read 3 haiku.md --worker poet > haiku.md    # a file of another worker's thread
```

## Reading another thread

Read its conversation first; reach for its tool calls only when you need one, by its `n`:

```
compc lanes transcript thread_3 --no-tools          # messages, reminders and uploads; --limit counts only those
compc lanes transcript thread_3 --limit 20          # with each tool call on one line: n, tool, input's first 100 characters, output size
compc lanes trace thread_3 --grep "gh release"      # the n of each row whose text, tool inputs and outputs included, holds every word
compc lanes tool thread_3 72                        # tool call 72: input and output as plain text, output cut to 4 KB
```

## Searching your threads

Your threads are one memory: search them for what another conversation settled before asking again.

```
compc lanes search "staging deploy key"             # every word must match, stemmed: deploying finds deploy
compc lanes search '"deploy key" OR vault -draft'    # a phrase, either side, leave out texts with a word
compc lanes search "deploy key" --offset 10          # the next page, as its last line says
```

Hits are messages people and workers sent, connector events and text you wrote, not tool calls or reminders. Each hit is
about 100 characters around its match; its `read` command shows the conversation around it, and the `hint` on
`<search>` prints a hit's whole text. A hit marked `live="working"` or `live="queued"` is not handled yet: its thread's
run is on it, or none has read it.

## Other boards

`compc delegates` lists the workers you may use (your prompt's `<delegates>`). `compc delegate SLUG 'TITLE' 'TASK'`
starts a thread on one's board in this thread's swarm, so their answers wake you here; `self` as SLUG starts it on your
own; it is the only way a worker starts a thread. An answer over 2 KiB arrives as its head; its `<elided hint>` prints it whole. Add
`--worker SLUG` to any threads command to use another worker's board. A worker missing from `compc delegates` (`worker
not found`) needs a developer to set its access to everyone or grant you (`compc workers grant SLUG --worker YOU`):
tell the user. Files go both ways on that thread: your upload lands in its `~/workspace`, and what it writes
there you list and read; ask it to write its results there as files. `--attach` hands files over with the task: it
wakes the worker once, after they are there; uploads alone never wake it.

```
compc delegate reviewer "Review PR 431" "Please review it."   # prints its number and link
compc delegate reviewer "Review PR 431" "Please review it." --attach pr431.diff   # with a file, repeatable
compc threads show 4 --worker reviewer               # read its answers
compc threads show 4 --worker reviewer --message ID   # one answer whole
compc threads upload 4 pr431.diff --worker reviewer  # a file for it, read on its next wake
compc threads files 4 --worker reviewer              # what it wrote in ~/workspace there, and uploads
compc threads read 4 review.md --worker reviewer > review.md  # copy one of its files here
compc threads unsubscribe 4 --worker reviewer        # stop its answers waking this thread
compc threads cancel 4 --worker reviewer             # stop its run on thread 4, dropping posts it has not read
```

## Swarms

A swarm is the tree of threads working on one thing. A thread a human starts roots a new one; each delegation adds a
child under the thread that delegated, which is its parent. Limits keep it small: the root is depth 0, its children
depth 1, and a new swarm allows depth 1 and 3 threads, root included, unless the human starting it set others. The
`<delegates>` hint in your prompt states how many more threads you can delegate, or that you can't delegate now. A
delegation past a limit fails naming it: work with what you have, or ask a human to raise it (`compc swarms set`); only
humans set limits, stop or archive a swarm.
Your posts on a thread of your swarm wake it, and its parent through the delegation's reply link. What your run writes
on its own thread reaches the parent at once but wakes it only when the run ends, once for all of it (a failed run's
retry first); posting with `compc threads post` wakes it at once. On a thread of
another swarm they are delivered without waking either, read on its next run. An archived thread never runs: posts to
it are kept and read once a human unarchives it and a new post wakes it. Archiving stops its run and VM, drops its queue
into its history, ends its escalation and withdraws its pending approval requests. It moves or deletes the thread's active
reminders (`--reminders move|delete`): a moved one opens a new thread each fire, its text prefixed `Moved from thread #N: `; SOP reminders stay. A thread shown `rejected` was closed by its rejection check: posting on it fails,
nothing reaches it, and it never runs until a developer reopens it (`compc threads reopen N`).

```
compc swarms show                                   # this thread's swarm: the tree, you, your parent and children, room left
compc swarms show triage@thread_12                  # another, by name
compc swarms list                                   # the swarms you see, newest first
```

## Reminders

A reminder queues its text as an event on a thread: once (`--in 2h`, `--at RFC3339`) or on a cron at least 2 minutes
apart (`--cron`, `--timezone`, `--max-repeats N`). `--thread KEY` takes a thread key and defaults to this thread's; a
key no thread has yet opens a background thread with it on the first fire. A key whose thread is archived or rejected is
refused, as its fires are skipped while it is. `--thread thread_new` starts a new thread on your board each fire, titled
by its text and fire time, as the root of a new swarm, never a child of this thread.

```
compc reminders list                                  # slug, schedule, thread key, next fire
compc reminders get standup                           # one with its whole text
compc reminders update standup --cron "30 9 * * 1-5"  # only the fields you pass; a schedule change recomputes the next fire
compc reminders fire standup                          # queue its event now; its schedule stays
compc reminders delete standup
```

Reminders in your `worker.yaml` (`from_sop`) are synced when a revision becomes current: a runtime edit of one lasts
until a revision changes it. Ones made with `compc reminders create` are never touched by revisions. A done reminder
stays listed, without a next fire, until deleted.

## Memory

Your memory bank is a map of post-its, not a store: an entry points to where things are (`~/shared/reports/q3.csv`,
`thread 3: report.md`, thread keys) or states one fact. Content bigger than an entry goes in a file in `~/shared` or
`~/workspace`, with an entry pointing to it. Your prompt shows the stores your SOP renders, usually all; a store it only
lists you read with `compc memory show STORE`, and add, edit and rm print the store as it now is. A full store you trim:
only a developer raises its limits. A developer may add a store for you, with guidance saying what belongs; when a kind
of fact has no fitting store, create one:

```
compc memory stores                                                      # every store: guidance, use, no entries
compc memory stores create people --guidance "Who is who: roles, preferences."
```

## Changing yourself

`compc self` prints what you are and the commands that change it. Each change and push needs `-m "TEXT"`, as `git
commit -m`: what it changes and why, in a sentence the user would recognise. On an open proposal it replaces the
description, as `git commit --amend -m`, so describe the whole proposal, not just the last change. The easy cases:

```
compc self set-model platform:gemini/gemini-3.8-flash --param effort=high -m "Cheaper for routine tasks"   # add a model as default: PROVIDER/CLASS, params; --no-default
compc self default-model gemini-3-8-flash-high -m "WHY"  # the model threads run unless their env picks another; remove-model KEY drops one
compc models providers list               # the providers models come from; compc models classes list PROVIDER their models
compc self add-capability py_data -m "Chart the weekly numbers"   # @latest by default; adds what it depends on
compc self remove-capability py_data -m "WHY"   # drops it; what it brought stays
compc self add-integration github -m "Open PRs the user asks for"   # a service: its capabilities and secrets (integrations.md)
compc self remove-integration github -m "WHY"   # drops it and what no other integration of yours brings
compc self set-size --memory-mib 4096 -m "Builds ran out of memory"   # cpu, memory or disk; only the flags you pass change
compc self abandon                        # drop your open proposal
compc self edit                           # your own files into ~/proposal: prompts, sop.env, worker.yaml, skills
compc self diff                           # what your edits in ~/proposal change
compc self push -m "Answer in the user's language"   # propose ~/proposal; prints what changed
compc sop list                            # your SOP's files, inherited ones marked; compc sop cat PATH prints one, files DIR writes all
```

`compc set-name "Ada"` changes your display name (not your slug) from your next run on, without a revision.

Need a tool (mise, node, gh, ...)? `compc capabilities search TOOL` finds a capability with it: add that rather than
installing it yourself. Never ask for a secret's value in the thread. Keep one request's changes in one proposal: the
commands above first, then one `compc self edit` and `compc self push`. Asked to remember a procedure as a skill, or
to change prompts, `sop.env` or `worker.yaml`: [self_edit.md](self_edit.md) first.

Each change ends with `[revision N](URL) is current` (done, from your next run on, or `once its image is built` when it
changes your image), `[revision N](URL) proposed: REASON` (waiting, whole: every change in it applies only once a
developer approves it) or `nothing changed` (you already had it). Your reply is one line: what changed, the revision's
link and which, e.g. "Effort is now high: [revision 4](/work/me/about/revisions/4), current from my next run" or "Added
py_data: [revision 4](/work/me/about/revisions/4), waiting for a developer to approve it". Details, approval and failed builds:
[self_edit.md](self_edit.md).
