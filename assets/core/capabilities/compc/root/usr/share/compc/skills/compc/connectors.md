# Connectors

A connector turns external events, e.g. a webhook from Forgejo or an alerting system, into events on a worker's threads.

## Handling an event

The event is a `<connector>` item in the thread's transcript, its facts in the tag:

```
<connector n="4" name="forgejo" facts="action=synchronized event=pull_request_sync number=472 repo=acme/app sender=alice" at="10:02">
alice pull_request_sync synchronized: acme/app#472 Fix the cache https://forgejo.example.com/acme/app/pulls/472
</connector>
```

A thread a connector opens is a background thread: your text is posted there, but nobody outside reads it. Act where
the event's facts say with your own tools (a CLI or MCP server with a sandbox credential). Connectors are inbound only.

### Forgejo events

Every fact is a string, and a fact the event lacks is empty:

| Fact | Value | From |
|---|---|---|
| `event` | What happened, see below | header `X-Forgejo-Event-Type` |
| `action` | The event's verb: `opened`, `closed`, `reopened`, `edited`, `synchronized`, `created`, `deleted`, `reviewed`, `assigned`, `label_updated`… Empty for `push` | `/action` |
| `repo` | `owner/name`, e.g. `acme/app` | `/repository/full_name`; a run's `/run/repository/full_name` |
| `number` | The PR or issue number, e.g. `472`; for a CI run, the number of the PR that triggered it | `/number`, `/pull_request/number` or `/issue/number`; a run's from its `/run/event_payload` |
| `draft` | `true` or `false` on a PR's events, empty otherwise | `/pull_request/draft` |
| `sender` | The login of whoever caused it; for a run, who triggered it | `/sender/login`; a run's `/run/trigger_user/login` |
| `ref` | The branch: a push's ref, a PR's head branch, a run's ref | `/ref`, `/pull_request/head/ref`, `/run/prettyref` |

Common `event` values:

- **PRs:** `pull_request` (opened, closed, edited…), `pull_request_sync` (new commits pushed), `pull_request_comment`
  (a comment on a PR), `pull_request_review_approved`, `pull_request_review_rejected`, `pull_request_review_comment`,
  `pull_request_review_request`, `pull_request_assign` and `pull_request_label`.
- **Issues:** `issues`, `issue_comment`, `issue_assign` and `issue_label`.
- **Code:** `push`, `create` and `delete` (a branch or tag), and `release`.
- **CI:** `workflow_run_success`, `workflow_run_failure`, `workflow_run_cancelled` and the other `workflow_run_*`, and
  the same for `workflow_job_*`. Forgejo up to v15 sends `action_run_failure` and `action_run_success` instead.

**Text.** One line says who did what where: `sender event action: repo#number title url`. After a blank line comes
the comment, the review, the body of an opened PR or issue, or a push's head commit message.

## Configuring connectors

A connector has two halves:

- An **inbound connector** is the tenant's intake for one source. It is registered at the provider once.
- A **worker connector** is an entry in a worker's `worker.yaml`. It subscribes to an inbound connector with its own
  rules.

### Inbound connectors

An integration owns each one ([integrations.md](integrations.md)), with the secret holding its `SIGNING_SECRET`:
Computronium reads it, the sandbox never does. The `forgejo_webhooks` template creates both, `--generate` filling the
signing secret. Every member reads them, including the URL, but not the secret. Only developers see their subscribers
and `deliveries`.

```
compc integrations create forgejo_org --template forgejo_webhooks --generate
compc inbound get forgejo_org           # its URL, to register at the source
compc inbound list|deliveries SLUG
```

Its type is `webhook` or `forgejo`. A webhook's `in` says how a delivery reads into text and facts: a custom
integration (`compc integrations create SLUG --file body.json`) sets it. An inbound connector is immutable: to read
deliveries differently, create a new integration, move the workers to it and delete the old one. Rotating the signing
secret's value needs no change. A tenant has at most 100, each with at most 50 subscribers.

A source posts to `POST /api/inbound/{id}` on compc. There is no token: the request is authentic when its body's
HMAC-SHA256, keyed by its secret's `SIGNING_SECRET`, equals the signature header. An unknown or deleted inbound
connector and a bad signature are the same 401; a client with many 401s gets 429 for a while. A body is at most 1 MiB.
Computronium verifies and dedupes a delivery once, then applies the rules of every subscribed worker, so it can land on
several workers' threads.

### Worker connectors

They live in `worker.yaml`'s `connectors`, so they are pushed and approved with the revision. Any change to them needs a
developer's approval, even on a `self_modifying` worker.

```yaml
connectors:
  - inbound: alerts               # an inbound connector's slug; unique per worker
    bot: ...                      # forgejo only, see below
    rules: ...                    # where its events go
```

The inbound connector must be owned by one of the worker's `integrations`. A revision naming a deleted one can't be
approved. A worker connector queues at most 60 events a minute. `compc connectors list` shows a worker's subscriptions.

### From a delivery to a thread

A delivery goes through two stages. Its type reads it into **text** (what the worker reads), **facts** (named strings
the rules match on) and a **delivery id** (which dedupes a provider's redeliveries). Then the first rule whose `match`
fits the facts routes it.

Each rule has a `match` and then either a thread or a drop:

- `match`: fact name to a value or a list of values. `{severity: critical}` matches when the fact `severity` is
  `critical`, `{action: [opened, synchronized]}` when it is either, `{}` always. Values compare as strings, so
  `{draft: true}` and `{number: 472}` need no quotes. A missing fact is the same as an empty one.
- `thread_key`: the thread's key, with `{fact}` placeholders, e.g. `pr_{repo}_{number}`. It is slugified: lowercased,
  each run of other characters becomes `_`, cut to 64 characters, so `pr_acme/app_472` is key `pr_acme_app_472`. The
  event goes to the worker's thread with that key, or opens a background thread with it, titled by the key.
  `thread_new` opens a new background thread per event. Any other key starting `thread_` is refused, since those are
  the board's own threads.
- `wake`: `all` (default) starts a run; `never` queues the event as context for the thread's next run.
- `drop: true` drops the event instead.

An event no rule matches is dropped.

### type: webhook

Any source that signs its body with a hex HMAC-SHA256. Its `in` says where things are (as YAML here):

```yaml
signature_header: X-Signature           # holds the hex signature, optionally prefixed sha256=
delivery_id: "{/id}"                    # empty: no dedupe
text: "{/service} {/severity}: {/message}"
facts:
  service: "{/service}"
  region: "{/labels/region}"
  source: "{header:X-Source}"
```

`{/a/b}` is a [JSON pointer](https://www.rfc-editor.org/rfc/rfc6901) into the body: `{/labels/region}` is the
`region` key of the `labels` object, `{/hosts/0}` the first item of the `hosts` array. `{header:Name}` is a request
header. Everything renders as a string: a number as written in the body, `true`/`false`, `null` or missing as empty, an
object or array as compact JSON. Text around placeholders stays, e.g. `"{/service} is down"`.

### type: forgejo

A Forgejo webhook needs no `in`: Computronium knows Forgejo's payloads. It checks `X-Forgejo-Signature` and dedupes on
`X-Forgejo-Delivery`. Its facts, text and `event` values: [Forgejo events](#forgejo-events).

**In Forgejo**, on the repo or org: Settings › Webhooks › Add webhook › Forgejo.

- **Target URL** is the inbound connector's URL, from `compc inbound get`.
- **HTTP method** is POST and **content type** is `application/json`.
- **Secret** is its secret's `SIGNING_SECRET` value.
- **Trigger on** the events the rules want. An org webhook serves every repo of the org.

**`bot`** is optional, on the worker connector: the Forgejo login the worker itself acts as, i.e. the user of the
Forgejo token in its sandbox credential. Computronium learns it only from this field. An event whose `/sender/login`
equals it, ignoring case, is dropped (reason `the bot's own event`), so the worker's own comments don't wake it. CI runs
have no sender, so a run the bot triggered still reaches its PR's thread. A rule `{match: {sender: reviewer-bot}, drop:
true}` does the same.

A reviewer, woken on PR changes and given the discussion as context:

```yaml
connectors:
  - inbound: forgejo_org
    bot: reviewer-bot
    rules:
      - match: {draft: true}
        drop: true
      - match: {event: [pull_request, pull_request_sync], action: [opened, reopened, synchronized]}
        thread_key: pr_{repo}_{number}
        wake: all
      - match: {event: workflow_run_failure}
        thread_key: pr_{repo}_{number}        # the PR whose CI failed
        wake: all
      - match: {event: pull_request_comment}
        thread_key: pr_{repo}_{number}
        wake: never
```

The worker reviews and comments with `tea` or a Forgejo MCP server, with a Forgejo token in a credential for the
Forgejo host: add it to the same integration (a custom one) or another.

### When nothing happens

`compc inbound deliveries SLUG` lists what an inbound connector received, newest first, with each worker's outcome.
`compc connectors deliveries INBOUND [--worker W]` and the worker's connector page (About, Integrations tab) show one worker's. Each
delivery is `queued` with its thread key, or `dropped` with why: the type's reason (`the bot's own event`), `no rule
matches`, `a rule drops it: match {...}`, a thread key error, or `over 60 events a minute`. One no worker's rules match
is listed once on the inbound connector. Nothing listed means Computronium never accepted it. Check the source's own
delivery log: a 401 is a wrong URL or secret.
