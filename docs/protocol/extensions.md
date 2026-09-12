# Protocol extensions

Vendor methods live under the `_x/` prefix (for example `_x/acme/ping`).
Unknown methods return JSON-RPC `-32601`. Clients must ignore unknown
notification methods.

Optional metadata may be attached as `_meta` on request objects. Servers
that do not recognize `_meta` ignore it.

Do not reuse the `session/`, `workspace/`, `settings/`, `providers/`,
`models/`, `mcp/`, `tools/`, `tool/`, or `ask/` prefixes for extensions.
