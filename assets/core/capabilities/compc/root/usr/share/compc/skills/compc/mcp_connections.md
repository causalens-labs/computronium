# MCP connections

An MCP connection is the tenant's login to a remote MCP server that uses OAuth (Linear, Notion, Slack, ...). An
integration owns it ([integrations.md](integrations.md)): creating the integration makes it `pending`, deleting it
revokes its tokens. Computronium holds its tokens, refreshes them and proxies the worker's MCP traffic, so a sandbox
never sees one. A connection acts as the account of the developer who connected it: use a dedicated account
(`compc-bot@company.com`) for shared work. Developers list and read them; only human developers connect them.

## Connecting

```
compc integrations connect linear                 # the login URL of each of its connections: first connect or reconnect
compc mcp-connections complete linear < url.txt   # the redirect URL the browser failed to load, from another machine
compc mcp-connections list                        # status: pending, active or expired; get SLUG shows the last error
```

Connecting is a browser login, so a developer must open the printed URL and consent: a worker cannot. Relay the URL and
say who must open it. A provider without dynamic client registration (Slack, GitHub, Asana) needs an app registered
with it using Computronium's callback URL: the web UI's Connect asks for its client id and secret, once per integration; deleting the integration deletes the app. Tell the user to paste them there, never in the thread: the integration template's wizard pages say how to register the app.

A worker uses the connections of the integrations its revision lists; harness adds each as a remote MCP server. One
not `active` is a warning, not an error.

## Expiry

Computronium refreshes tokens before they expire. When the provider refuses a refresh (`invalid_grant`) or issued no
refresh token, the connection becomes `expired`, every developer gets an inbox notice, and its MCP calls fail saying a
developer must reconnect it. Tell the user that a developer must reconnect it in Computronium (the integration's page,
Reconnect) or with `compc integrations connect SLUG`.
