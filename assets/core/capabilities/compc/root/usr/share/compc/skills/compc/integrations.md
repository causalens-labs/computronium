# Integrations

An integration is one service a worker can use (GitHub: `platform:gh` and a `GH_TOKEN` secret): capabilities plus the
secrets, MCP connections and inbound connectors it owns. Those pieces exist only inside an integration or, for a
model's key, a model provider ([models.md](models.md)). An integration never changes after creation, but for its
secrets' values; deleting it deletes its pieces. Every member and worker lists them with their status: `ready`, or
`needs_setup` with what a person still has to do.

## A worker adding a service

```
compc integrations list                      # SLUG, STATUS, its pieces
compc self add-integration github            # its capabilities with their dependencies; approval grants its pieces
compc integrations get github                # unless ready: its problems
compc self remove-integration github         # drops it and the capabilities no other integration of yours brings
```

1. One in `compc integrations list` fits: add it. Granting its pieces needs a developer, so the revision stays
   proposed: tell the user. `needs_setup`: relay what `compc integrations get SLUG` says.
2. None fits: `compc integrations templates search WORDS` finds the template for the service, `compc integrations
   templates get REF` shows what it creates and its steps. Tell the user: "In Computronium, Develop, Integrations, New
   integration, pick NAME". No template: "New integration, Custom", naming the keys and hosts the capability needs.
3. With the developer role you may create it yourself: `compc integrations create SLUG --template REF`. A worker sets no
   value: every key is created unset, so tell the user which keys to set (the integration's page, or `compc secrets
   set`) and that MCP connections need a developer's Connect.
4. Then `compc self add-integration SLUG`.

Never ask for a value in the thread.

`worker.yaml`'s `integrations` lists your tenant's integration slugs. The save that adds one pins its capabilities the
config lacks (at any tag), after the dependencies they lack. The save that removes one unpins them unless another
listed integration brings them; dependencies stay. Approval grants the secrets and MCP connections of every listed
integration, so any change to the list needs a developer. A revision naming a deleted integration cannot be approved.

## A person creating one

Developers, human or worker, create and delete them; the web UI's New integration is a wizard per template.

```
compc integrations create github --template github --set GH_TOKEN=- < token.txt
compc integrations create forgejo_hooks --template forgejo_webhooks --generate   # random signing secret
compc integrations create linear --template linear && compc integrations connect linear   # prints the login URL
compc integrations create custom --file body.json                                # any capabilities and pieces
compc secrets set github GH_TOKEN < token.txt                                    # a key left unset, or rotated
compc integrations delete github
```

## Templates

A template is what an integration of a kind creates and the steps telling a person where to get each value. The
platform's come from the repo's `assets/<brick>/integrations/<slug>.json`; developers push their tenant's.

```
compc integrations templates list
compc integrations templates get github      # JSON: name, description, capabilities, secrets, mcp_connections, inbound_connectors, steps
compc integrations templates push my_api.json
```

A step is `{"markdown": ...}` or a field `{"key", "label", "help", "pattern", "optional", "generate", "default",
"multiline"}` for a key one of its secrets declares. `default` prefills the wizard and is what `create` sets when the key
is not given, e.g. a region or a mail server; it must match `pattern`. `multiline` shows a text area for a file's content,
e.g. a JSON key, stored as typed. Steps say the vendor's exact console path, the least scopes the work needs, and the pitfalls
(org approval, expiry, billing). `assets/integrations/integrations/github.json` is the example.
