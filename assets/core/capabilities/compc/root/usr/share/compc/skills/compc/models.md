# Model providers and model classes

A model provider is where models come from: a type, its extra and the secret it owns, holding its credential. Its model
classes are the models it serves, each with the parameters a model of it takes (e.g. `effort=low,medium,high`). Both
live in your tenant or the platform. Every member and worker lists them. Developers, workers included, change their
tenant's and platform admins the platform's.

```
compc models providers list                 # both scopes' providers: type, secret, harnesses, warnings
compc models classes list gemini            # a provider's classes; platform:SLUG for a platform provider's
```

## Add a provider

```
compc models providers create gemini --type google --host generativelanguage.googleapis.com --set GEMINI_API_KEY=- < key.txt
compc models providers create platform:llama --type openai-compatible --base-url https://llama.example/v1 \
  --api-key-env LLAMA_API_KEY --set LLAMA_API_KEY=- < key.txt
compc models providers edit gemini --set GEMINI_API_KEY=- < key.txt   # --set, --public, --host or --kind replace its secret whole
compc secrets set gemini GEMINI_API_KEY < key.txt                     # rotate one value, keeping the rest
compc models providers edit platform:llama --capability platform:llama_gateway@latest   # replaces the list; '' empties it
compc models providers delete gemini                                  # with its classes and secret
```

`--set KEY=-` (stdin) or `KEY=@FILE` and `--public KEY=VALUE` (e.g. a base URL) fill its secret, a credential with
`--host`, else env ([integrations.md](integrations.md#secrets)). `--extra JSON` sets the whole extra, e.g.
`{"base_url": "...", "api_key_env": "...", "compat": {...}, "headers": {...}, "context_window": N, "max_tokens": N}` with
pi's compat object for a server it needs it for, headers sent on every request (a `"$NAME"` value reads the secret's key
NAME, e.g. Vertex AI's `{"x-goog-api-key": "$VERTEX_API_KEY"}`), and the model's limits (default pi's 128000 and 16384). `--capability REF@VERSION`
(repeatable) names a capability a worker picking one of its models gets added, e.g. a gateway's hosts and CA.

A tenant provider's base_url must be a public host: loopback, private and link-local ones are for platform providers only.
A provider's key never goes anywhere new: base_url never changes (delete the provider and create it again), and its
secret's hosts and `*_BASE_URL` keys change only by replacing the secret on the provider (`edit --set`), key included.

| type | keys it reads | native harness |
| --- | --- | --- |
| anthropic | `ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN` or `CLAUDE_CODE_OAUTH_TOKEN`; public `ANTHROPIC_BASE_URL` for a gateway | claude |
| openai | `CODEX_API_KEY` (codex) or `OPENAI_API_KEY` (pi, opencode); public `OPENAI_BASE_URL` | codex |
| google | `GEMINI_API_KEY` (pi, opencode, agy) | pi |
| openai-compatible | the extra's `api_key_env`, default `OPENAI_API_KEY`, plus any `$NAME` its headers name | pi |

Create and edit print warnings when the secret's set keys lack what the native harness reads, or carry two credentials
it picks between silently. They are advice: the provider is saved anyway. Its harnesses, in
`providers list` and the model form, are those that read one of the set keys, so not pi or opencode with just a
subscription token, or all of its type when none does.

## Fill its classes

```
compc models providers discover gemini       # asks the provider with its secret's keys, prints every class
compc models classes create platform:llama qwen3-coder --param effort=low,high   # by hand, when it lists none
compc models classes delete platform:llama qwen3-coder
```

Discover replaces the classes it found before and keeps those added by hand, which win over a discovered one of the
same id. It fails with the reason: no key in the secret, the provider refusing it (unauthorized), a credential that
cannot list models (a Codex access token), or the provider's own error. A `--param` is `NAME=CHOICE,CHOICE...` or
`NAME=MIN..MAX`.

## Pick one for a worker

A worker's model is a class of a provider with its parameters chosen and the harness that runs it (one of the
provider's), in its SOP's `models.json` under a key. A worker may have several: `sop.env`'s `MODEL` names the default,
and a lane's env `MODEL` picks another.

```
compc self set-model gemini/gemini-3.8-flash --param effort=high -m "Cheaper for routine tasks"   # yourself; --worker SLUG another worker
compc self set-model anthropic/claude-opus-5-5 --key deep --no-default -m "A deep model for hard lanes"   # another model, the default kept
compc workers create triage ... --model platform:local/Qwen3.8-27B --harness pi
compc workers create triage ... --model anthropic/claude-opus-5-5,effort=high --model gemini/gemini-3.8-flash,key=fast
```

`compc models providers list` shows each provider's harnesses, the native one first when it can sign in; `compc models classes list
PROVIDER` its classes and parameters. `--param NAME=VALUE` is one of the class's parameters: a choice, or a number
within its range. Computronium writes the model into `models.json` with its harness (`--harness`, default the provider's
native one) and `provider_ref` (the provider's REF; harness ignores it), under `--key` (default the class and its
effort, e.g. `gemini-3-8-flash-high`), replacing the model of that key, and makes it `sop.env`'s `MODEL` unless
`--no-default`. Create's `--model`s replace the default SOP's models instead; the first is the default unless
`--default-model KEY`, and `PROVIDER/CLASS,NAME=VALUE,harness=H,key=K` gives a model's options inline. Changing a model's
effort with `set-model` adds a new key beside the old: `compc self remove-model KEY` drops the old one.
`compc self default-model KEY` picks another default. With
two or more models, a lane's env picks one through `MODEL`. It grants the provider's secret and adds
`platform:HARNESS@latest` and the provider's capabilities unless a capability of that slug is there. Old capabilities
and grants stay. Granting a secret the worker lacks needs a developer: the revision stays proposed. A `warning:` names a
param or harness the class or provider does not take (harness tries it anyway; create makes the worker anyway) or a
capability not found. An unknown provider or class is an error.

## Decision models

A class's kind is `llm` (default) or `decision`: a System One model that answers with probabilities over options the
caller gives and writes no text, so it never drives a lane. A google provider's discover lists `gemini-decision-1`;
add others by hand, e.g. H2O Lightning behind an openai-compatible provider:

```
compc models classes create platform:lightning h2o-lightning --kind decision
compc self set-model platform:gemini/gemini-decision-1 -m "Rejection check"   # added beside your models; the default stays
```

A worker may hold several, each with no harness, and none is ever `sop.env`'s or a lane's `MODEL`. A caller names one
by its models.json key and calls it, e.g. the harness rejection check ([rejection_check.md](rejection_check.md)): google is the Gemini Decisions API with
`GEMINI_API_KEY`, openai-compatible is `{base_url}/systemone` with its `api_key_env`. The key is the provider's secret,
swapped in on the same host.

## The tiny model

sop.env's `TINY_MODEL` names a models.json key as the tiny model: a small, cheap model that sets a lane's summary after
each run and titles new threads. Empty, neither happens.

```
compc self set-model anthropic/claude-haiku-4-5 --key tiny --no-default -m "A tiny model" && compc self tiny-model tiny -m "Title threads"
compc self tiny-model --unset -m "No summaries"                # --worker SLUG for another worker
compc tenants config worker-defaults set --tiny-model anthropic/claude-haiku-4-5,effort=low   # developers: what new workers get
```

`compc self` marks it `(tiny)`, and `remove-model` refuses it as it does the default. `compc workers create` adds the
tenant's tiny model under its key, as `set-model --no-default` would, and sets `TINY_MODEL`; one it cannot pick (its
provider gone) or whose key the worker has for another model is skipped with a warning. `--tiny-model KEY` (the API's
`tiny_model`, a key of the models, "" for none) sets it on create-worker, replacing the tenant's, and on fork-revision;
models that drop its key without one empty it with a warning. The web UI's model list (worker create page, starting
with the tenant's model and tiny model; Configuration's Edit models) picks it with Make tiny or No tiny model.

## Harness auth

harness checks nothing: each harness CLI reads its auth and endpoint from the run's env, and a wrong or missing one
fails the turn with that CLI's auth error. The provider's secret reaches the env once a revision picking it is
approved: secret keys (placeholders in a credential, the node swapping in the value on HTTPS to its hosts) and
public keys (endpoints, switches) as real values. Keys that sign requests (AWS access keys, a service account) need an
env secret, without hosts. With `egress_hosts` set, add the gateway, Bedrock or Vertex host unless the secret's hosts
cover it.

Put exactly one credential in a provider: with two the CLI picks silently, and an API key bills instead of a
subscription. claude prefers Bedrock or Vertex, then `ANTHROPIC_AUTH_TOKEN`, then `ANTHROPIC_API_KEY`, then
`CLAUDE_CODE_OAUTH_TOKEN`; codex prefers `CODEX_API_KEY` over `CODEX_ACCESS_TOKEN`.

An anthropic provider, for claude:

| Way | Secret keys | Public keys | `--host` |
|---|---|---|---|
| Claude subscription | `CLAUDE_CODE_OAUTH_TOKEN` | | `api.anthropic.com` |
| Anthropic API key | `ANTHROPIC_API_KEY` | | `api.anthropic.com` |
| Gateway | `ANTHROPIC_AUTH_TOKEN` (`Authorization: Bearer`) or `ANTHROPIC_API_KEY` (`x-api-key`) | `ANTHROPIC_BASE_URL` | the gateway's host |
| Amazon Bedrock | `AWS_BEARER_TOKEN_BEDROCK` | `CLAUDE_CODE_USE_BEDROCK=1`, `AWS_REGION` | `bedrock-runtime.REGION.amazonaws.com` |
| Bedrock, access keys | `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` | `CLAUDE_CODE_USE_BEDROCK=1`, `AWS_REGION` | none |
| Google Vertex AI | a service account JSON key | `CLAUDE_CODE_USE_VERTEX=1`, `CLOUD_ML_REGION`, `ANTHROPIC_VERTEX_PROJECT_ID` | none |

- Subscription (Pro, Max, Ultra, Team or Enterprise seat): `claude setup-token` on a machine with a browser prints a
  token lasting a year.
- API key: platform.claude.com/keys/api-keys, scoped to the workspace that should pay.
- Bedrock: enable the Claude models in the console's Model access in `AWS_REGION`, then a Bedrock API key or an IAM
  user's keys allowed `bedrock:InvokeModel*`. Vertex: enable them in Model Garden, then a service account with
  `roles/aiplatform.user`; the worker's `setup.sh` writes its key to the file `GOOGLE_APPLICATION_CREDENTIALS` names.
  Model ids differ on both.

An openai provider, for codex:

| Way | Secret key | Public key | `--host` |
|---|---|---|---|
| ChatGPT Business or Enterprise | `CODEX_ACCESS_TOKEN` | | `chatgpt.com` and `api.openai.com` (two `--host`) |
| OpenAI API key | `CODEX_API_KEY` (codex ignores `OPENAI_API_KEY`) | | `api.openai.com` |
| Gateway | `CODEX_API_KEY` | `OPENAI_BASE_URL` | the gateway's host |

- Access token: a workspace owner enables access tokens (ChatGPT, Workspace settings, Permissions & roles), then the
  admin console's Access tokens, scope Codex, up to 90 days. Discover adds the Codex models your plan offers. A personal
  ChatGPT login does not work: it refreshes itself.
- API key: platform.openai.com/api-keys, in the project that should pay.

pi and opencode read the provider's key (`ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `GEMINI_API_KEY`, an openai-compatible
one's `api_key_env` and header keys); agy reads only a google one's `GEMINI_API_KEY`, never a Google account login. dsh (DeepSeek Harness) runs only openai-compatible models, such as DeepSeek's API or Vertex's, never as `--lean` or the tiny model. A Gemini key comes from https://aistudio.google.com/apikey, on a billed project for real work.

A worker whose model fails to authenticate: `compc secrets exec --model-providers -- claude -p 'Reply with OK'` (or `codex
exec`) prints OK or the auth error. It cannot fix the key: tell the user what to provide, from this page, and that a
developer replaces the provider's secret in Computronium (Develop, Models, the provider's ⋯ menu). Never ask for a value
in the thread.
