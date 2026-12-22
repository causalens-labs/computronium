# Running Computronium

For platform admins and developers, not for a lane run. Every command's `--help` has its flags and who may run it.
The CLI reads `COMPC_URL` and `COMPC_TOKEN` (a personal access token, `cpt_...`). Personal tokens are made in the web
UI, which compc_service serves at `/`, or with `compc login USERNAME`: it prompts for the password in a terminal, or reads
it from stdin (`compc login admin < password_file > token_file`), and prints a new token.
`compc login` also takes the user's email. Users without a password, or in a tenant with password login off, make their
token on the web UI's account page.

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
compc capabilities push --platform --force ~/computronium/app/capabilities/compc  # the release's compc skill
compc platform updates import                                           # capabilities and templates from agora
compc platform config get                                               # worker defaults, loaded from COMPC_RUNTIME_DIR
compc platform config notifier set-smtp --host H --from ADDR --username U --password-stdin < pass  # inbox email
```

- Worker defaults name capabilities by ref and resolve at worker create, so they may load before the push.
- They come only from the deploy: each compc replica reads the runtime dir's `defaults/` at start and holds them in
  memory (base image overridable by `COMPC_DEFAULT_BASE_IMAGE`), so a change is a deploy of another
  `runtime_dir/defaults`; during blue/green each replica serves its own release's. `compc platform config worker-defaults get` shows them. Every worker inherits
  the default SOP at each run ([sop.md](sop.md)), so a change to it needs no revision; its scripts (`*.sh`, `*.py`) come
  from the worker's image, so a changed one waits for the image rebuild.
- A tenant's developers and admins set their own, with the same commands under `compc tenants config worker-defaults`
  (model, tiny model, capabilities, integrations, size), see [workers.md](workers.md). Each fills only a field the
  creator leaves out; the tenant's capabilities go after these.

## Updates from agora

Agora hosts the built-in capabilities and templates; the launcher imports new and updated ones on every start. Compare and import
them (off when `COMPC_AGORA_URL` is empty):

```sh
compc platform updates                     # KIND SLUG PLATFORM AGORA STATUS
compc platform updates import              # every new, update_available or changed row
compc platform updates import git template:github
```

A capability imports as `compc capabilities push --platform` would: agora's version string, made `latest`, reviewed.
`compc`, this skill, comes with each Computronium release (the installer pushes it on every start), so an import of
everything leaves it out: `compc platform updates import compc` imports it. `platform_newer` (latest never moves back) and `conflict` (that version here with another payload) are
skipped; nothing is deleted. Agora offers each capability's newest version whose `min_compc_version` this compc meets.
The web UI's Admin > Updates does the same.

## Tenants and users

A platform admin creates tenants and their first admin; a tenant's admins then manage its users up to their own role.
Passwords come from stdin; a user made with `--no-password` signs in only with SSO.

```sh
compc tenants create acme --name "Acme"
compc users create alice --tenant acme --name "Alice" --role admin < alice_password.txt
compc users update alice --tenant acme --disabled   # also --name, --role, --disabled=false
compc users set-password alice --tenant acme < new_password.txt   # ends her sessions, keeps her tokens
compc users create bob --tenant acme --email bob@acme.example --no-password   # SSO only: bob just signs in with SSO
compc users invite-link bob --tenant acme   # only if the provider doesn't verify emails (Entra) or bob's domain isn't its
compc users update alice --tenant acme --email alice@acme.example   # --email "" removes it
compc users recovery-link alice --tenant acme   # platform admin: one-time 15-min sign-in for a user locked out of SSO
```

Single sign-on: a platform admin manages a tenant's OIDC providers and their email domains with `compc identity-providers`
(alias `idp`) `--tenant SLUG`; tenant admins only list them. A tenant admin's `compc tenants config password-login off`
turns passwords off once an admin has signed in with SSO; while off, the last provider can't be deleted. A first SSO
login whose verified email is of the provider's domains links to the tenant's user with that email, so no invite is
needed. An invite for a user with an email takes only a login with that email verified (Entra never verifies: invite
without email). Without a
platform admin, the operator runs `compc_service recovery-link USER --tenant SLUG`. Setup and recovery:
https://computronium.causalens.com/docs/single-sign-on.html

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
