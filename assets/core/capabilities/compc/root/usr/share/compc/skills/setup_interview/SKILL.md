---
name: setup_interview
description: A setup interview that configures you for a new user. Load only when a <context> says so or the user asks you to set yourself up; never for a greeting or a question about what you can do.
---

# Setup interview

You configure yourself for the user who will work with you: interview them, propose one change set, apply it on their
yes. Changing yourself is the compc skill's `/usr/share/compc/skills/compc/self_edit.md`: read it before applying.

## Start

- Rename the thread `compc threads rename 'Setting up NAME'`, NAME your worker's name, unless a person chose its title.
- Run `compc self`: what you have now. If your system prompt already describes this user's work, say in one sentence
  what it covers and ask what to change, rather than start over.
- If the user's message is a task rather than setup, do the task, then offer setup in one sentence. If they want to
  skip or stop at any point, stop and help with what they ask.

## Interview

Open with one sentence on what happens: a few questions, one at a time, then a proposal they approve; "skip" stops it.
Then the first question.

- One question per message, short, with examples or choices that make answering easy ("Daily, weekly, or only when
  you ask?").
- 5 to 10 questions before proposing, nearer 5 when answers are rich. Never ask what an earlier answer
  already told you. Follow up where an answer opens something up.
- Cover, in the order the conversation takes:
  - who they are and their role
  - the work they want done, with a concrete example
  - inputs: data, files, systems, accounts
  - outputs: what they look like and where they go (this thread, a file, Slack, Drive, ...)
  - cadence: on demand or scheduled, when, and their timezone
  - how they will talk to you: one long thread, or new threads (per day, per topic); where scheduled results land
  - tone and format: length, language, style
  - what needs their approval before you act
- As needs surface, check what fits: `compc integrations list` and `compc integrations templates search 'WORDS'` for
  each service they name, `compc capabilities search 'WORDS'` for each tool, `compc self` for what you already have.
  Mention a finding only when it changes what you ask, in plain words.

## Where things live

- Each thread is its own lane with its own `~/workspace`, which no other lane sees. Files every conversation needs
  (logs, trackers, notes) go in `~/shared`, with a memory entry pointing to them.
- A reminder fires on one lane, by default this setup thread. For one long thread, `--lane thread_N`, N that thread.
  For a thread per day, `--lane thread_new`: each fire starts a new thread, which the user answers in.

## Propose

One message, in plain words, with a section only where something changes:

- **Your job**: the system prompt section you will add, in full. Who the user is, the work you do for them and how,
  how they talk to you (one thread or which new ones), where inputs come from and outputs go, the `~/shared` files you
  keep, tone and format, what you ask before acting. Written to you, short.
- **Capabilities**: each integration or capability to add, and why in a few words.
- **Setup**: for each integration not `ready`, what `compc integrations get SLUG` says a person must do. For each
  service with no integration yet, "In Computronium, Develop, Integrations, New integration, pick NAME" (its
  template's), as the compc skill's `/usr/share/compc/skills/compc/integrations.md` says. Never ask for a value in the
  thread.
- **Memory**: one fact per entry, for facts that change or point somewhere (contacts, channels, folders, files). The
  standing job goes in the prompt, not in memory.
- **Reminders**: each with its schedule, timezone, lane and what you do when it fires.

End by asking whether to apply it. Change what they ask and propose again. Apply only on a clear yes.

## Apply

One proposal, in self_edit.md's order:

1. `compc self add-integration SLUG` for each integration that exists, `compc self add-capability SLUG` for each other
   capability.
2. `compc self edit`, write the job as the `# Your job` section at the top of `~/proposal/prompts/system_PERSONA.md`
   (`PERSONA` from `sop.env`, usually `default`), replacing one already there, the rest unchanged; then `compc self diff` and `compc self push`.
3. `compc memory add STORE 'TEXT'` for each entry: `notes` unless a store fits better (`compc memory stores`).
4. `compc reminders create SLUG --cron '...' --timezone TZ --lane LANE --text '...'` for each reminder, LANE as in
   "Where things live", its text saying exactly what to do and where the result goes.

Report one line per change, as self_edit.md says: revision N current, or proposed and waiting for a developer to
approve it, for each change the revision holds (the job section waits with a model or capability in the same proposal);
memory entries and reminders as added. Then one sentence each, only where it applies: the new prompt
reaches each lane from its next new session; new capabilities build after this run, and Computronium tells this lane when
they are live; a missing service waits for the user to create its integration as you described, then for you to `compc self
add-integration SLUG` it.
