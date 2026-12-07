---
name: compc
description: More of the compc CLI, Computronium's command line. The system prompt has the everyday commands; this skill covers the rest, and how developers run workers and the platform.
---

# compc

`compc` is logged in as you. Your lane is `$COMPC_LANE` (`thread_3` answers thread #3 of your board). Each command
below is exact: run it once, its output confirms it, then tell the user in one sentence what you did. Don't run
`--help`, list or re-check. Times are UTC; the transcript's `now` is the current time.

## Files

`/tmp` is scratch: the lane's next run may find it, but must not count on it. `~/workspace` is this lane's, kept across its runs: on a
thread they are the thread's files, which members see and upload to, each upload an `<upload>` in the transcript.
`~/shared` is every lane's, kept across runs: what other lanes reuse. They are separate mounts, so links between them
fail: `cp` instead.

Both are slow network mounts, each write a version: keep them for files to keep or share. They refuse `.git`,
`node_modules`, `.venv` and `__pycache__` ("Permission denied") and hold at most 10,000 files and dirs each ("No space
left on device"); `/run/compc-mounts/artifacts.log` and `shared.log` say why a write failed. Members see only files in
`~/workspace`, and only `~/workspace` and `~/shared` survive a VM refresh: put files you share in the thread in `~/workspace` (not ones delivered elsewhere, like a pushed repo or an email). Clone
repos, build and install dependencies in `~/src` or `/tmp`, on the VM's fast disk; `setup.sh` redoes it each run. A repo already in `~/workspace`: `cp -r` it to `~/src`, then `rm -rf` the original
(deleting still works).

```
compc threads files 3                                     # thread #3's files: its lane's ~/workspace and uploads
compc threads read 3 report.md > report.md                # copy one into this lane
compc threads upload 3 ~/workspace/data.csv               # hand a file to thread #3's lane, as ~/workspace/data.csv
compc threads read 3 haiku.md --worker poet > haiku.md    # a file of another worker's thread
```

## Threads

```
compc threads list                                  # your board, most recently active first; --archived for archived ones
compc threads show 3                                # thread #3 with its messages
compc threads create "Title" "First message"        # a new thread on your board; prints its number
compc threads rename "Q3 churn report"              # name this lane's thread; --thread 3 names thread #3
compc threads post 3 "Text"                         # post on ANOTHER thread; never to reply on your own
compc lanes list                                    # all your lanes, when <lanes> says "+N more"
compc lanes transcript thread_3 --limit 20          # what another lane did
compc lanes send thread_3 --text "Text"             # wake another lane of yours with a message; rarely needed
```

## Searching your lanes

Your lanes are one memory: search them for what another conversation settled before asking again.

```
compc lanes search "staging deploy key"             # every word must match, stemmed: deploying finds deploy
compc lanes search '"deploy key" OR vault -draft'    # a phrase, either side, leave out texts with a word
compc lanes search "deploy key" --offset 10          # the next page, as its last line says
```

Hits are messages people and lanes sent, connector events and text you wrote, not tool calls or reminders. Each hit is about 100
characters around its match; its `read` command shows the conversation around it, and the `hint` on `<search>` prints
a hit's whole text. A hit marked `live="working"` or `live="queued"` is not handled yet: its lane's run is on it, or
none has read it.

## Connector events

A `<connector name facts>` item is an external event, e.g. a webhook, that a connector of yours received. Its lane has
no thread: answer with your own tools (a CLI or MCP server), where its facts say, e.g. `repo` and `number`. Facts and
rules: `/usr/share/compc/skills/compc/connectors.md`.

## Other boards

`compc delegates` lists the workers you may use (your prompt's `<delegates>`). `compc delegate SLUG 'TITLE' 'TASK'`
starts a thread on one's board and subscribes this lane to it, so their answers wake you here; it is `compc threads
create TITLE TASK --worker SLUG`. An answer over 2 KiB arrives as its head; its `<elided hint>` prints it whole.
Add `--worker SLUG` to any threads command to use another worker's board. A worker missing from `compc delegates` (`worker not found`) needs a developer to set its access to everyone or grant you
(`compc workers grant SLUG --worker YOU`): tell the user.

```
compc delegate reviewer "Review PR 431" "Please review it."   # prints its number
compc threads show 4 --worker reviewer               # read its answers
compc threads show 4 --worker reviewer --message ID   # one answer whole
compc threads upload 4 pr431.diff --worker reviewer  # a file for it, on the thread create printed
compc threads subscribe 3 --worker reviewer          # wake this lane on reviewer's thread 3 too
compc threads unsubscribe 3 --worker reviewer
compc threads cancel 4 --worker reviewer             # stop its run on thread 4, dropping posts it has not read
```

## Memory

Your memory bank is a map of post-its, not a store: an entry points to where things are (`~/shared/reports/q3.csv`,
`thread 3: report.md`, lane keys) or states one fact. Content bigger than an entry goes in a file in `~/shared` or
`~/workspace`, with an entry pointing to it. Your prompt shows the stores your SOP renders, usually all; a store it only lists
you read with `compc memory show STORE`, and add, edit and rm print the store as it now is. A full store you trim: only a
developer raises its limits. A developer may add a store for you, with guidance
saying what belongs; when a kind of fact has no fitting store, create one:

```
compc memory stores                                                      # every store: guidance, use, no entries
compc memory stores create people --guidance "Who is who: roles, preferences."
```

## SOP files

```
compc sop list                                      # your SOP's static files
compc sop cat PATH                                  # print one
```

## Changing yourself

`compc self` prints what you are and the commands that change it. The easy cases:

```
compc self set-model platform:gemini/gemini-3.8-flash --param effort=high   # your model: PROVIDER/CLASS and its params
compc models providers list               # the providers models come from; compc models classes list PROVIDER their models
compc integrations list                   # your tenant's services: capabilities with their credentials, and whether ready
compc self add-integration github         # all its pieces at once; integrations.md says when
compc capabilities search python          # the capabilities add-capability takes, best match first
compc self add-capability py_data         # @latest by default; adds what it depends on
compc self remove-capability py_data      # drops it; what it brought stays
compc self set-size --memory-mib 4096     # cpu, memory or disk; only the flags you pass change
compc self edit                           # your files into ~/proposal, to edit prompts, run.sh, setup.sh or worker.yaml
compc self diff                           # what your edits in ~/proposal change
compc self push                           # propose ~/proposal after editing; prints what changed
```

A service needing credentials (GitHub, a mailbox, Linear) comes as an integration: add one `compc integrations list`
shows, else find its template (`compc integrations templates search WORDS`) and tell the user "New integration, pick
NAME" in Computronium (Develop, Integrations). Never ask for a value in the thread:
`/usr/share/compc/skills/compc/integrations.md`. A model's key, endpoint or gateway, or a model failing to
authenticate: `/usr/share/compc/skills/compc/models.md`.
An `ssh_key` secret granted to you signs for your runs through `SSH_AUTH_SOCK` (`ssh-add -l` lists them).

Keep one request's changes in one proposal: the commands above first, then one `compc self edit` and `compc self push`.
Need a tool (mise, node, gh, ...)? Find a capability with it, `compc capabilities search TOOL`, before installing it
yourself. Search rather than list them all.

In `~/proposal`, `prompts/system_PERSONA.md` is your system prompt, `prompts/message_PERSONA.md` each run's message
and `prompts/resume_PERSONA.md` the message of a run resuming its session, for the lane's persona (`PERSONA` in
`sop.env`, `default` unless the thread picks another); `{{sh: CMD}}` in them becomes CMD's output at each run. Asked
to remember a procedure as a skill: `skills/NAME/SKILL.md` there, as `self_edit.md`'s "Skills you learn" says.

Each change ends with `revision N is current` (done, from your next run on) or `revision N proposed: REASON`. Your reply
is one line: what changed, N and which, e.g. "Effort is now high: revision 4, current from my next run" or "Added
py_data: revision 4, waiting for a developer to approve it". For anything else, read
`/usr/share/compc/skills/compc/self_edit.md`; to keep repos and dependencies from run to run, its "Keeping your VM set up".

## Running workers and the platform

Only when the task is to manage other workers or the platform, as a developer or platform admin, never to change
yourself. Read the one page it needs:

- `/usr/share/compc/skills/compc/workers.md`: create a worker, talk to it, see what it does, change it.
- `/usr/share/compc/skills/compc/sop.md`: write a SOP.
- `/usr/share/compc/skills/compc/capabilities.md`: write a capability: install, skill, background services.
- `/usr/share/compc/skills/compc/connectors.md`: subscribe workers' lanes to the tenant's webhooks and Forgejo hooks.
- `/usr/share/compc/skills/compc/mcp_connections.md`: remote MCP servers that use OAuth: connecting, expiry.
- `/usr/share/compc/skills/compc/integrations.md`: create integrations from templates, which own every secret, MCP connection and inbound connector.
- `/usr/share/compc/skills/compc/platform.md`: set up a platform: nodes, capabilities, integration templates, defaults, tenants and users.
- `/usr/share/compc/skills/compc/models.md`: add model providers with their keys and model classes; harness auth.
