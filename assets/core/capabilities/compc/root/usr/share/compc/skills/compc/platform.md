# Running Computronium

For platform admins and developers, not for a lane run. Every command's `--help` has its flags and who may run it.
The CLI reads `COMPC_URL` and `COMPC_TOKEN` (a personal access token, `cpt_...`). Personal tokens are made in the web UI,
which compc_service serves at `/`.

## Claim a fresh Computronium

A fresh Computronium has no principals. The first `POST /api/setup` creates a tenant and its `platform_admin`, and returns a
never-expiring token once. Later calls are 409. Run it right after deploying, before anyone else can reach it.

```sh
COMPC_TOKEN=$(curl -s "$COMPC_URL/api/setup" -H 'Content-Type: application/json' -d '{"tenant": {"slug": "ops",
  "name": "Ops"}, "user": {"username": "root", "name": "Root", "password": "change me please"}}' | jq -r .token)
compc whoami    # root (ops, platform_admin)
```

## Nodes, blob store, capabilities, templates, defaults

In this order, as platform admin:

```sh
compc nodes register box --kind infra --url http://127.0.0.1:8040 < sandbox_admin_token.txt
compc nodes register store --kind storage --url http://127.0.0.1:8050 < satchelfs_admin_token.txt
compc nodes connect box ops && compc nodes connect store ops
compc platform config set-blob-store --node store --group compc-blobs   # pushes are refused until set
compc capabilities push --platform assets/*/capabilities/*              # every brick of the repo's assets/
compc integrations templates push --platform assets/*/integrations/*.json
compc platform config get                                               # worker defaults, loaded from COMPC_RUNTIME_DIR
```

- Worker defaults name capabilities by ref and resolve at worker create, so they may load before the push.
- A deploy never changes defaults a platform already has. `compc platform config reset-worker-defaults` takes the
  runtime dir's again. `set-worker-defaults --sop-dir DIR` overrides them.

## Tenants and users

A platform admin creates tenants and their first admin; a tenant's admins then manage its users up to their own role.
Passwords come from stdin.

```sh
compc tenants create acme --name "Acme"
compc users create alice --tenant acme --name "Alice" --role admin < alice_password.txt
compc users update alice --tenant acme --disabled   # also --name, --role, --disabled=false
compc users set-password alice --tenant acme < new_password.txt   # ends her sessions, keeps her tokens
```

## Secrets

An integration ([integrations.md](integrations.md)) or a model provider owns every secret, which declares its keys,
kind and hosts at creation; only its values change after (`compc secrets set`). Every member and worker sees every
secret's keys and public values (`compc secrets search KEY`). Kinds:

- `env`, the default: developers read its secret values, and a worker those its approved revision grants.
- `credential`, with hosts: granted workers get placeholders, sent as the values only to those hosts, and its public
  keys as real values.
- `ssh_key`: one unencrypted `SSH_PRIVATE_KEY` (`ssh-keygen -p -N ''` removes a passphrase). Nobody reads it back;
  Computronium derives `SSH_PUBLIC_KEY` and `SSH_FINGERPRINT`, and signs with it for a granted worker's lane runs
  through `SSH_AUTH_SOCK`. A human developer creates it in a custom integration, rotates it with
  `compc secrets set deploy-key SSH_PRIVATE_KEY < id_ed25519_new`, and registers `compc secrets get deploy-key
  SSH_PUBLIC_KEY` with the git host. Git over SSH also needs that host (e.g. `github.com`) in the worker's egress hosts.

Never pass a secret value as an argument; `set --public KEY VALUE` takes a value that is not secret, such as a base URL.

## Model providers

Platform model providers (`compc models providers create platform:SLUG`) offer models to every tenant, each with its
own secret. Add one per provider the platform pays for, then `compc models providers discover platform:SLUG`. Their
types, keys and classes: `/usr/share/compc/skills/compc/models.md`.

## Nodes without workers

`compc images`, `compc commands`, `compc groups`, `compc buckets` and `compc files` reach a tenant's nodes directly
through Computronium, mostly to debug. A worker's own image and groups show there too, labelled. Deleting them by hand is
refused.
