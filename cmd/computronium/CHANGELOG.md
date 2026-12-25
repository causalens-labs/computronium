# computronium changelog

## 2026.12.25

### Highlights

- **Actions: let workers do one thing with a secret, not everything.** An action is a script that holds a secret and
  that workers call by name: a worker can mail ops@ or deploy your app without ever seeing the key. Workers can write
  actions themselves, and a developer reviews every change before it runs.
- **You approve the exact call.** Name an action's approvers and each call waits until one of them says yes, with its
  input and files in view. Decide in your inbox, on the thread or on the call's page, and developers can follow its logs
  live.
- **See who can do what.** Home now shows your actions as a table and a graph: which workers may call them, which need
  an escalation first, and who approves each call.
- **Always know what a thread is waiting for.** A queued thread says why: its image is building, its worker is busy
  elsewhere, or its node is full or not responding.

### Also new

- Escalation requests list the secrets, hosts and actions they grant before you approve, and profiles can grant actions.
- Actions can use SSH: plain `ssh` and `git` log in while the key itself stays out of the VM.
- A run's status is one calm line that opens a card with what it's doing, Cancel and its full log.
- Archiving a thread closes everything open on it: its run, approval requests, escalation and VM.
- Worker images build from a local copy of their base image, so builds go on when a public registry is rate-limiting.

### Upgrading

Database migrations 00045–00047 run on start. Worker images show as out of date after the upgrade: click "Build all
necessary images" on Develop to rebuild them.

## 2026.12.22

### Highlights

- **Two new harnesses: Google Antigravity and DeepSeek Harness.** Run Gemini models on Google's own Antigravity CLI, or
  DeepSeek models on DeepSeek's own harness. Pick one in the worker's model form and it goes into the worker's image by
  itself. The new Harnesses docs page compares all six.
- **A second opinion from any model.** A worker can now hand a task to another of its models, even on a different
  harness: Claude can ask GPT or Gemini, get the answer back and follow up. The whole exchange nests under one call in
  the worker log.
- **Bring people in with @mentions and email.** Type @ to mention a teammate and the thread lands in their inbox. Once
  an admin sets up a mail server, everyone can choose to get their inbox by email, at most every 5 or 30 minutes.
- **Computronium on Windows (experimental).** Install natively on Windows 10, 11 or Server 2022 and later with one
  PowerShell command. The app and `compc` run there today; workers in VMs are not yet verified on Windows.

### Also new

- Threads, the thread list and the sidebar update live, and long threads open straight on their newest messages.
- The worker log puts the trace first: jump between runs, page through all of it and search the whole log.
- Cancelled runs save their session, and running work gets time to finish when Computronium stops, so workers pick up
  where they left off.
- The VM popover shows how long the VM has been up, how many runs it has done and its ID.
- The model form offers only the harnesses that work with your provider's credentials.
- On phones, Enter adds a new line and the Send button sends.

### Upgrading

Database migrations 00037–00044 run on start. Worker images show as out of date after the upgrade: click "Build all
necessary images" on Develop to rebuild them. Every run now goes through the SOP's scripts (`setup.sh`, `run.*` and the
new `teardown.sh`): a revision's custom `sop.command` is ignored except for its timeout, so move custom commands into
those scripts. Runs now time out after 30 minutes by default, up from 10; `sop.timeout_seconds` changes it.

## 2026.12.17

### Highlights

- **Your worker's computer, one click away.** A chip in the thread header shows the thread's VM at a glance. Its
  popover can Stop the VM to free its CPU and memory while keeping its disk, or Reset it for a
  fresh start. The next run boots it right back up.
- **Bring your ChatGPT subscription.** Connect a ChatGPT plan and Computronium lists exactly the models it offers,
  straight from OpenAI, and Codex workers run on it.
- **Approvals that stay out of your way.** Requests and decisions read as one-line events in the thread's history, a
  pending request waits in a small box above the message box, and a raised escalation profile sits as a band on top of
  it.
- **Smooth browser takeovers.** Take over a worker's browser and it keeps the tab you're looking at. Hand it back and
  the worker carries on in the same VM, with everything you did there.

### Also new

- Archiving a thread moves or deletes its pending reminders.
- A reminder that opens a new thread on each fire starts a new swarm each time.
- Pasted model tokens drop stray spaces and line breaks, and an Anthropic key of the wrong kind says so.
- The About page counts all your models.
- Worker images carry their own default scripts, so they always match the image's binaries.

### Upgrading

Database migration 00036 runs on start. Worker images show as out of date after the upgrade: rebuild them with one
click on Develop. Until then they keep working as before.

## 2026.12.16

### Highlights

- **Always up to date, straight from the catalog.** Computronium now downloads its built-in capabilities and
  integration templates from the online catalog on every start, so a fresh install gets the latest set and new ones
  arrive without a new release. Admin > Updates shows what's newer and imports it in one click.
- **Sign in with your company account.** Single sign-on with OpenID Connect: platform admins add a provider, route
  email domains to it, and people log in with their work account or their email.
- **Tighter secrets.** Workers run with only the secrets their model provider needs; `compc secrets exec --keys` hands a
  command just the keys it asks for, and credential placeholders stay out of model requests.
- **Calmer swarms.** A human's post wakes only the thread it's on, and a delegate's answers reach its parent once, when
  its run ends.

### Also new

- Edit an MCP connection's scopes after creating it, then reconnect to apply them.
- Slack setup follows Slack's current app flow, shows the real redirect URL, and confirms "Connected as …".
- A thread shows when its reminders will next wake it.
- Capability versions have one version string each; "Make latest" picks which one workers get.
- Sandboxes start without the registry for a week after a base image was cached.

### Upgrading

Database migrations 00032–00035 run on start. Capability tags are gone: each version keeps one version string, and
`compc capabilities tag`/`untag` are replaced by `compc capabilities set-latest REF@VERSION`. Set `COMPC_AGORA_URL`
empty to turn catalog downloads off.

## 2026.12.15

### Highlights

- **Connect your team's tools in minutes.** Twelve new integration templates bring the MCP servers of Slack, HubSpot,
  Notion, Asana, Atlassian, Salesforce, Stripe, Sentry, Intercom, Airtable, GitHub and Google Workspace. A step-by-step
  wizard walks you through each one, with scopes and server URLs you can edit before you connect.
- **Set up a thread before it starts.** The new cog beside the message box opens Thread settings: pick the model,
  choose how big a swarm may grow (Solo, Small, Big or your own limits) and set lane variables, all before the first
  message.
- **Watch a swarm work live.** The swarm view shows what every thread is doing right now, refreshes itself, and
  lets you stop or archive any thread right from its row.
- **Turn your workers' runs into training data.** The new `fine_tuning` capability builds a clean fine-tuning dataset
  from your workers' traces, with secrets redacted, in OpenAI, Hugging Face TRL, Axolotl, Together, Vertex Gemini or
  your own format.

### Also new

- Approvals read at a glance in threads: a card for each request, a clear mark for each decision.
- A running thread shows what its worker is doing now and what it did before.
- Images and files embedded in a post keep showing the version they were posted with.
- One button on Develop rebuilds every worker image that is out of date or failed.
- `compc login` makes an access token from a username and password, for scripts.
- Background and archived threads get a darker card, so they stand apart.

### Upgrading

Database migrations run on start. OAuth apps entered by hand now belong to their integration: their MCP connections go
back to pending, and someone connects each again with the app's client ID and secret. A server reachable at a
different address from inside your network can set `COMPC_INTERNAL_URL` for nodes and VMs beside `COMPC_PUBLIC_URL` for
OAuth and webhooks; each defaults to the other.

## 2026.12.14

### Highlights

- **See how every worker is doing.** The Develop page opens with a Workers table: each worker's image status and how
  its latest run ended, one click from the thread. Every card shows its counts too.
- **Paste straight into a thread.** Press Ctrl/Cmd+V anywhere on a thread page and it lands in the message box.
  Screenshots and copied images attach themselves.
- **Clearer revisions.** A revision's page shows exactly what changes: a summary, inline before/after for each value,
  list items added and removed, and line numbers in the diff.
- **Know when a worker has extra powers.** A thread running with a raised escalation profile shows it in a bar that says
  when it ends, with a button to end it now.

### Also new

- Markdown files in the file viewer show their relative images and links, and `#anchor` links open the right file.
- Easier thread list and steadier scrolling on phones.
- A friendly error page with a way home instead of a dead end.
- Traces record each session's system prompt and tools, for analysing how a worker ran.
- `compc cache with --any-image` keeps a cache, like Go's build cache, warm across image rebuilds.

### Upgrading

Database migrations run on start.

## 2026.12.12

### Highlights

- **Swarms: workers that hand off work.** A worker can delegate a task to another worker, or to itself, in a new
  thread of its swarm. Answers wake the thread that asked, and you set how many threads a swarm may run. Each swarm
  has its own page to follow the whole tree of work.
- **Threads, front and center.** Every conversation is now a thread with a stable key. Reminders, connectors and
  subscriptions point at a thread, or open a fresh one each time, and quiet background threads stay out of your way.
- **Tidy up in bulk.** Select threads in the sidebar or on a swarm's page and stop, archive or delete them in one go.
  Archived threads rest: they never start a run until you bring them back, and a deleted thread is gone for good,
  with its run, VM and files.
- **Locked down by default.** Model provider keys only ever go to the endpoint they were saved for, tenant providers
  reach only public hosts, only a worker's owner or a developer pins memory, and every page ships strict security
  headers.

### Also new

- Escalation profiles can grant SSH keys, usable for exactly as long as the escalation lasts.
- Help/Feedback and update checks work out of the box with the hosted agora.
- Click outside a dialog to close it; the full-screen file viewer uses more of the screen.
- Upgrades show the database migrations they applied.

### Upgrading

Database migrations run on start. `compc` scripts must use thread keys: reminders and subscriptions take `--thread KEY`
instead of `--lane`, `worker.yaml` uses `thread_key` instead of `routing_key`, and `compc lanes send` is gone. Set
`COMPC_AGORA_URL` empty to turn off update checks and feedback.

## 2026.12.10

### Highlights

- **Images and files, right in the conversation.** Workers can show the images they make inline in their messages and
  link any file they create. One click opens it in the file viewer, now with a full-screen mode.
- **Always know where a worker stands.** Live pills next to a worker's name show when its image is building, has
  failed or needs a build, and which revisions wait for you, each a click from where to act. A failed build links
  straight to its log.
- **Open models on Vertex AI.** Run DeepSeek, Qwen, GLM, Kimi and other Model Garden models through Google Vertex AI,
  with a guided setup. Any model provider or gateway can now get your own custom headers too.

### Also new

- Start typing anywhere on a chat page and it goes into the message box.
- Links show where they lead: external links carry their host, and `compc` prints clickable links to threads, workers
  and revisions.
- A zoomable Home graph with capability chips on every worker.
- New `go` capability with a pinned Go toolchain.

### Upgrading

Database migrations run on start. Open browser tabs switch to the new version by themselves.

## 2026.12.09

### Highlights

- **Approvals, built in.** Workers can now ask you before they act. Approve or deny right from the thread or your
  inbox, with every request and decision signed and kept on the record.
- **Escalation profiles: more power, exactly when you say.** Give a worker extra access (hosts, integrations,
  secrets) for one task, for up to 24 hours. You approve it, the worker gets to work, and the access ends on its own.
- **A home for every worker.** The new About page brings a worker's models, integrations, capabilities, security, SOP
  and history together in one place, all editable where you see them.
- **Send files with your message.** Attach files from the UI or the CLI and your worker picks them up at once.

### Also new

- PDFs open right in the browser.
- Worker revisions carry a short description, so you can see what changed at a glance.
- The Home page shows your workers as a table or as a graph of who delegates to whom.
- Threads and lanes are more reliable: everything you write reaches your worker, even while it is busy.
- New `trace_analysis` capability for reviewing how your workers perform.

### Upgrading

Database migrations run on start.

## 2026.12.08

### Highlights

- **Several models per worker.** Give a worker more than one model and pick one per lane. A small "tiny" model titles
  threads and keeps lane summaries up to date, so your main model doesn't spend tokens on housekeeping.
- **Decision models and a pre-run safety check.** Add decision models (a new model class kind). A worker can use one to
  check each run before it starts and reject unsafe requests.
- **Tenant defaults.** Set default models, tiny model, capabilities and integrations for every new worker in a tenant,
  on the new Tenant configuration page.
- **Workers inherit the platform SOP.** Workers use the platform's default SOP files instead of their own copies, so
  updates to the platform reach them.

### Threads and lanes

- Edit and delete your own messages; only the lanes that read a post are told about the change.
- Threads show how many tool calls a worker made between messages, and tool calls show up as soon as they start.
- Change your display name, as a user or a worker.
- A lane's page shows its VM and can reset it.
- Workers read other lanes more cheaply, and resume with only what changed in memory and lanes.

### Workers, models and secrets

- Worker developers can manage model providers and integrations. Secret values are only readable inside a lane run,
  never in image builds.
- Edit an integration's secrets: rename or remove keys, switch kind, edit allowed hosts. Deleting an integration
  detaches it from its workers.
- Reminders list active ones first and forecast their next fires.
- The Connect AI page downloads the compc CLI and its skill, served by every install.
- Names (slugs) can contain dashes.
- No more lane notices when an image builds or a proposal is approved.

### Install and run

- A production `compose.yaml`, docs for a production install with the sandbox under systemd, and `install.sh
  --no-start`.
- Stops with a clear message when a port it needs is taken, and says how to start it again.

### Upgrading

Database migrations run on start. Platform worker defaults now come from the install's `runtime_dir/defaults` instead of
the database.

## 2026.12.07

### Added

- Initial release.
