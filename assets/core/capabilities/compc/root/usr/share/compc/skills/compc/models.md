# Model providers and model classes

A model provider is where models come from: a type, its extra and the secret it owns, holding its credential. Its model
classes are the models it serves, each with the parameters a model of it takes (e.g. `effort=low,medium,high`). Both
live in your tenant or the platform. Every member and worker lists them. Only human developers change their tenant's
and platform admins the platform's: discover sends the secret's key to the provider's endpoint.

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
`--host`, else env. `--extra
JSON` sets the whole extra, e.g.
`{"base_url": "...", "api_key_env": "...", "compat": {...}, "context_window": N, "max_tokens": N}` with pi's compat
object for a server it needs it for, and the model's limits (default pi's 128000 and 16384). `--capability REF@TAG`
(repeatable) names a capability a worker picking one of its models gets added, e.g. a gateway's hosts and CA.

| type | keys it reads | native harness |
| --- | --- | --- |
| anthropic | `ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN` or `CLAUDE_CODE_OAUTH_TOKEN`; public `ANTHROPIC_BASE_URL` for a gateway | claude |
| openai | `CODEX_API_KEY` (codex) or `OPENAI_API_KEY` (pi, opencode); public `OPENAI_BASE_URL` | codex |
| google | `GEMINI_API_KEY` | pi |
| openai-compatible | the extra's `api_key_env`, default `OPENAI_API_KEY` | pi |

Create and edit print warnings when the secret's set keys lack what the native harness reads, or carry two credentials
it picks between silently. They are advice: the provider is saved anyway.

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

A worker's model is a class of a provider with its parameters chosen, in its SOP's `models.json` under `default`, run
by `sop.env`'s `HARNESS` (one of the provider's harnesses).

```
compc self set-model gemini/gemini-3.8-flash --param effort=high          # yourself; --worker SLUG another worker
compc workers create triage ... --model platform:local/Qwen3.8-27B --harness pi
```

`--param NAME=VALUE` is one of the class's parameters: a choice, or a number within its range. Computronium writes the model
(with `provider_ref`, the provider's REF), grants the provider's secret and adds `platform:HARNESS@latest` and the
provider's capabilities unless a capability of that slug is there. Old capabilities and grants stay. A param or harness the
class or provider does not take is a warning: harness tries it anyway. An unknown provider or class is an error.

## Harness auth

harness checks nothing: each harness CLI reads its auth and endpoint from the run's env, and a wrong or missing one
fails the turn with that CLI's auth error. The provider's secret reaches the env once a revision picking it is
approved: secret keys (placeholders in a credential, the node swapping in the value on HTTPS to its hosts) and public
keys (endpoints, switches) as real values. Keys that sign requests (AWS access keys, a service account) need an env
secret, without hosts. With `egress_hosts` set, add the gateway, Bedrock or Vertex host unless the secret's hosts cover it.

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

- Subscription (Pro, Max, Ultra, Team or Enterprise seat): `claude setup-token` on a machine with a browser prints a token
  lasting a year.
- API key: platform.claude.com/keys/api-keys, scoped to the workspace that should pay.
- Bedrock: enable the Claude models in the console's Model access in `AWS_REGION`, then a Bedrock API key or an IAM
  user's keys allowed `bedrock:InvokeModel*`. Vertex: enable them in Model Garden, then a service account with
  `roles/aiplatform.user`; the worker's `setup.sh` writes its key to the file `GOOGLE_APPLICATION_CREDENTIALS` names.
  Model ids differ on both.

An openai provider, for codex:

| Way | Secret key | Public key | `--host` |
|---|---|---|---|
| ChatGPT Business or Enterprise | `CODEX_ACCESS_TOKEN` | | `chatgpt.com` |
| OpenAI API key | `CODEX_API_KEY` (codex ignores `OPENAI_API_KEY`) | | `api.openai.com` |
| Gateway | `CODEX_API_KEY` | `OPENAI_BASE_URL` | the gateway's host |

- Access token: a workspace owner enables access tokens (ChatGPT, Workspace settings, Permissions & roles), then the
  admin console's Access tokens, scope Codex, up to 90 days. It lists no models: create classes by hand. A personal
  ChatGPT login does not work: it refreshes itself.
- API key: platform.openai.com/api-keys, in the project that should pay.

pi and opencode read the provider's key (`ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `GEMINI_API_KEY`, an openai-compatible
one's `api_key_env`). A Gemini key comes from https://aistudio.google.com/apikey, on a billed project for real work.

A worker whose model fails to authenticate: `compc secrets exec --granted -- claude -p 'Reply with OK'` (or `codex exec`)
prints OK or the auth error. It cannot fix the key: tell the user what to provide, from this page, and that a developer
replaces the provider's secret in Computronium (Develop, Models, the provider's ⋯ menu). Never ask for a value in the
thread.
