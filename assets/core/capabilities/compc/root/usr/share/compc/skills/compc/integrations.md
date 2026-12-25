# Integrations

An integration is one service a worker can use (GitHub: `platform:gh` and a `GH_TOKEN` secret): capabilities plus the
secrets, MCP connections and inbound connectors it owns. Those pieces exist only inside an integration or, for a
model's key, a model provider ([models.md](models.md)). After creation only its secrets change: their keys, values,
kind (env or credential) and hosts. Deleting it deletes its pieces and gives each worker naming it in its current
revision a new current revision without it. Every member and worker lists them with their status: `ready`, or
`needs_setup` with what a person still has to do.

## A worker adding a service

```
compc integrations list                      # SLUG, STATUS, its pieces
compc self add-integration github -m "Open PRs the user asks for"   # its capabilities with their dependencies; approval grants its pieces
compc integrations get github                # unless ready: its problems
compc self remove-integration github -m "The user moved to GitLab"   # drops it and the capabilities no other integration of yours brings
```

1. One in `compc integrations list` fits: add it. Granting its pieces needs a developer, so the revision stays
   proposed: tell the user. `needs_setup`: relay what `compc integrations get SLUG` says.
2. None fits: `compc integrations templates search WORDS` finds the template for the service, `compc integrations
   templates get REF` shows what it creates and its wizard pages. Tell the user, in plain words: "In Computronium, Develop,
   Integrations, New integration, pick NAME". No template: "New integration, Custom", naming the keys and hosts the
   capability needs.
3. With the developer role you may prepare it yourself, secrets left to a person:
   `compc integrations create SLUG --template REF`. Set only public values you know (`--public KEY=VALUE`, e.g. a
   region); secret keys are created unset. To change what the template sets (scopes, hosts, default values,
   description), print its body, edit it, create from the edit: `compc integrations create SLUG --template REF
   --dry-run > body.json`, then `compc integrations create SLUG --file body.json`. Unset keys show as `null`.
4. Hand over the rest: tell the user to open Computronium, Develop, Integrations, SLUG, paste the value of each unset
   key you name, and press Connect on each MCP connection (the first Connect asks for the OAuth app's client ID and
   secret). Wait for them; `compc integrations get SLUG` shows `ready` once done.
5. Then `compc self add-integration SLUG -m "WHY"`.

Never ask for a secret value in the thread or take one to set with `--set` or `compc secrets set`: a person pastes it
in Computronium. Those commands are for values you already hold in a file, e.g. a key you generated.

`worker.yaml`'s `integrations` lists your tenant's integration slugs. The save that adds one adds its capabilities the
config lacks (at any version), after the dependencies they lack. The save that removes one drops them unless another
listed integration brings them; dependencies stay. Approval grants the secrets and MCP connections of every listed
integration, so any change to the list needs a developer. A proposal naming a deleted integration cannot be approved.

## Missing secret keys

A capability needing a secret key your integrations leave unset makes `compc self add-capability` name the
integrations that set it. A revision's `warning:` line names a capability of yours and the secret keys it needs, any
one of which does, that none of your secrets sets. The revision still saves, but whatever needs that key runs without
it: its harness fails to authenticate, its MCP servers and tools lack the key. Add an integration the warning or
`compc integrations list` names, else find its template and tell the user what to create, as in
[A worker adding a service](#a-worker-adding-a-service). A model's key: [models.md](models.md#harness-auth).

## Secrets

An integration or a model provider owns every secret, created with its keys, kind and hosts. Developers, workers
included, change them after: `compc secrets set`, `unset`, `rename`, `remove`, `kind` (env and credential switch) and
`hosts`, though never a model provider's kind. Every member and worker sees every secret's keys and
public values (`compc secrets search KEY`). Approving a worker's revision grants it every secret its `integrations`
own, and its model provider's. Changes, new values included, reach granted workers' next lane runs at once, without a
revision or a rebuild. Kinds:

- `env`, the default: only a lane run of a worker its approved revision grants reads its secret values, with
  `compc secrets get` or `exec`. Nobody else does, developers included.
- `credential`, with hosts: nobody reads its secret values. Each set secret key reaches a lane run as an env
  var holding a placeholder, which the infra node swaps for the value in request headers of HTTPS calls to its hosts.
  Its public keys (`compc secrets set --public`) stay real values, which `compc secrets exec` adds (`--granted`, or `--keys KEY`).
- `ssh_key`: one unencrypted `SSH_PRIVATE_KEY` (`ssh-keygen -p -N ''` removes a passphrase). Nobody reads it back;
  Computronium derives `SSH_PUBLIC_KEY` and `SSH_FINGERPRINT`, and signs with it for a granted worker's lane runs
  and an action VM's calls through `SSH_AUTH_SOCK` (`ssh-add -l` lists them): the private key never enters the VM. A developer
  creates it in a custom integration, rotates it with `compc secrets set deploy-key SSH_PRIVATE_KEY < id_ed25519_new`, and
  registers `compc secrets get deploy-key SSH_PUBLIC_KEY` with the git host. Git over SSH also needs that host (e.g.
  `github.com`) in the worker's egress hosts ([workers.md](workers.md#egress-and-credentials)).

Never pass a secret value as an argument; `set --public KEY VALUE` takes a value that is not secret, such as a base URL.

## A person creating one

Developers, human or worker, create and delete them; the web UI's New integration is a wizard per template.

```
compc integrations create github --template github --set GH_TOKEN=- < token.txt
compc integrations create forgejo_hooks --template forgejo_webhooks --generate   # random signing secret
compc integrations create linear --template linear && compc integrations connect linear   # prints the login URL
compc integrations create custom --file body.json                                # any capabilities and pieces
compc secrets set github GH_TOKEN < token.txt                                    # a key left unset, or rotated
compc secrets rename github GH_TOKEN GITHUB_TOKEN                                # also remove, kind, hosts: compc secrets -h
compc integrations delete github
```

## Templates

A template is what an integration of a kind creates and the wizard pages telling a person where to get each value. The
platform's come from the Computronium update server (**Admin › Updates**); developers push their tenant's.
`compc integrations templates get REF` prints one.

```
compc integrations templates list
compc integrations templates get github      # JSON: name, description, capabilities, secrets, mcp_connections, inbound_connectors, version, pages
compc integrations templates push my_api.json
```

A template has `"version": 2` and `pages`: each page `{"title", "elements"}` is one wizard screen. An element is
`{"markdown": ...}`, an input `{"input": KEY, "label", "help", "pattern", "optional", "generate", "default",
"multiline"}` for a key one of its secrets declares, or `{"mcp": INDEX, "presets": [{"label", "scopes"}]}` showing an MCP
connection's scopes and server URL; one on no page shows under the review's Advanced. `default` prefills the wizard and
is what `create` sets when the key is not given, e.g. a region or a mail server; it must match `pattern`. `multiline`
shows a text area for a file's content, e.g. a JSON key, stored as typed. Keep each page short: the vendor's exact
console path, the least scopes the work needs, and the pitfalls (org approval, expiry, billing).
`assets/integrations/integrations/github.json` and `slack.json` (scope presets) are the examples. Old version 1 files
with `steps` are upgraded to pages on push.
