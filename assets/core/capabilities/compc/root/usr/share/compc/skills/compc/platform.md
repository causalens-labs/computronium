# Running Computronium

For platform admins and developers, not for a lane run. Every command's `--help` has its flags and who may run it.
The CLI reads `COMPC_URL` and `COMPC_TOKEN` (a personal access token, `cpt_...`). Personal tokens are made in the web
UI, which compc_service serves at `/`, or with `compc login USERNAME`: it prompts for the password in a terminal, or reads
it from stdin (`compc login admin < password_file > token_file`), and prints a new token.

## Claim a fresh Computronium

A fresh Computronium has no principals. The first `POST /api/setup` creates a tenant and its `platform_admin`, and
returns a never-expiring token once. Later calls are 409. Run it right after deploying, before anyone else can reach it.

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
- They come only from the deploy: each compc replica reads the runtime dir's `defaults/` at start and holds them in
  memory (base image overridable by `COMPC_DEFAULT_BASE_IMAGE`), so a change is a deploy of another
  `runtime_dir/defaults`; during blue/green each replica serves its own release's. `compc platform config worker-defaults get` shows them. Every worker inherits
  the default SOP at each run ([sop.md](sop.md)), so a change to it needs no revision.
- A tenant's developers and admins set their own, with the same commands under `compc tenants config worker-defaults`
  (model, tiny model, capabilities, integrations, size), see [workers.md](workers.md). Each fills only a field the
  creator leaves out; the tenant's capabilities go after these.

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

Secrets, their kinds and the commands that change them: [integrations.md](integrations.md#secrets).

## Model providers

Platform model providers (`compc models providers create platform:SLUG`) offer models to every tenant, each with its
own secret. Add one per provider the platform pays for, then `compc models providers discover platform:SLUG`. Their
types, keys and classes: [models.md](models.md).

## Nodes without workers

`compc images`, `compc commands`, `compc groups`, `compc buckets` and `compc files` reach a tenant's nodes directly
through Computronium, mostly to debug. A worker's own image and groups show there too, labelled. Deleting them by hand
is refused.
