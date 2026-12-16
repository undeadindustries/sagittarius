# MCP servers with Sagittarius

Sagittarius connects to Model Context Protocol (MCP) servers configured in
`~/.sagittarius/settings.json` under `mcpServers`. Discovered tools are
registered with the `mcp_<server>_<tool>` naming convention and appear alongside
built-in tools on every generate request.

## Configuration

The `/mcp` wizard adds, edits, enables/disables, and removes servers for you, so
you rarely need to hand-edit JSON. If you prefer, you can still add servers
directly to `settings.json`:

```json
{
  "mcpServers": {
    "my-server": {
      "command": "npx",
      "args": ["-y", "some-mcp-server"],
      "env": {
        "API_KEY": "${MY_API_KEY}"
      }
    },
    "remote": {
      "url": "http://127.0.0.1:8080/mcp",
      "type": "http",
      "headers": {
        "Authorization": "Bearer ${MCP_TOKEN}"
      }
    }
  }
}
```

### Transport types

| Field | Transport |
|-------|-----------|
| `command` + optional `args`, `env`, `cwd` | Stdio (subprocess) |
| `url` or `httpUrl` with `"type": "http"` | Streamable HTTP |
| `url` with `"type": "sse"` or URL containing `/sse` | SSE |

### Security

- Secrets belong in environment variables or secure storage — not in
  `settings.json` (see `SECURITY.md`).
- Optional bearer tokens for MCP servers can be stored via the credentials
  layer (`sagittarius-mcp-<server>` service naming).
- **HTTP Header Secrets (`${secret:HEADER-NAME}`):** Sensitive HTTP headers
  (such as `CF-Access-Client-Secret`, API keys, or custom tokens) can be stored
  in the secure credentials layer (keychain or encrypted file fallback).
  - In `settings.json`, header values reference the credential via
    `${secret:HEADER-NAME}`:
    ```json
    "headers": {
      "CF-Access-Client-Id": "12345.access",
      "CF-Access-Client-Secret": "${secret:CF-Access-Client-Secret}"
    }
    ```
  - In the `/mcp` wizard, any literal secret values entered in the headers field
    are automatically diverted into the credentials store upon saving, and
    written to `settings.json` as a `${secret:...}` reference.
  - At connect time, the client resolves these references against the
    credentials layer (service `sagittarius-mcp-<server>`, account `header:<name>`).
    If a secret is missing, connection fails fast with a diagnostic error naming
    the server and missing header.
  - Renaming a server in the `/mcp` wizard automatically migrates stored header
    secrets to the new server name. Removing a server deletes all of its stored
    header secrets alongside its bearer token.
- Environment variable references (`${VAR}`) are also supported in header values.

### OAuth 2.1 authentication (hosted HTTP / SSE servers)

Hosted MCP servers such as ClickUp (`https://mcp.clickup.com/mcp`), Linear,
Sentry, and Notion require OAuth 2.1 Authorization Code + PKCE (`S256`) rather
than static API keys. Sagittarius supports the MCP OAuth 2.1 specification out
of the box:

- **Zero-config discovery and registration:** Sagittarius discovers Protected
  Resource Metadata (RFC 9728) and Authorization Server Metadata (RFC 8414 /
  OpenID Connect), and registers a public client automatically via Dynamic
  Client Registration (RFC 7591) when no static client ID is configured.
- **No background browser popups:** Session startup and background reloads never
  open browser windows unprompted. Stored tokens refresh silently in the
  background (persisting rotated refresh tokens to your OS keychain or encrypted
  credentials file). When a server needs initial authorization or a revoked
  token must be renewed, its status becomes `Needs Sign-In` (`sign-in required`
  in the TUI).
- **Desktop GUI:** Open **Settings -> MCP Servers -> + Add MCP Server**, set
  Transport to `http` and URL to `https://mcp.clickup.com/mcp`, and click
  **Save Server**. Saving automatically opens the OAuth sign-in dialog and
  launches your default browser. You can also click **Sign In** or **Sign Out**
  directly on any HTTP/SSE server row.
- **Terminal UI:** Run `/mcp` (or `/mcp auth`), highlight the HTTP/SSE server,
  and press `o` to sign in or `O` (`Shift+O`) to sign out.
- **Remote SSH sessions:** When running over SSH where `http://127.0.0.1` on
  your laptop cannot reach the remote host directly, copy the authorization link
  (`c` in `/mcp`, or **Copy Sign-In Link** in Desktop), approve in your local
  browser, and paste the resulting `http://127.0.0.1:<port>/callback?code=...&state=...`
  URL back into Sagittarius (`p` in `/mcp`, or **Paste callback URL** in
  Desktop).
- **Optional pre-registered client settings:** Servers that disable Dynamic
  Client Registration can set an `oauth` block in `settings.json` (or under
  **Advanced OAuth 2.1 Settings** in the UI). OAuth tokens and any `OAuth Client Secret`
  are stored in the credentials layer under `sagittarius-mcp-oauth-<server>`, never in
  `settings.json`:
  ```json
  {
    "mcpServers": {
      "clickup": {
        "httpUrl": "https://mcp.clickup.com/mcp",
        "type": "http"
      },
      "custom-oauth": {
        "httpUrl": "https://mcp.example.com/mcp",
        "type": "http",
        "oauth": {
          "clientId": "my-client-id",
          "scopes": ["read", "write"],
          "redirectPort": 49152,
          "clientMetadataUrl": "https://app.example.com/oauth/client.json"
        }
      }
    }
  }
  ```

## Slash commands

| Command | Description |
|---------|-------------|
| `/mcp` | Open the server wizard: add, edit, sign in/out (OAuth), enable/disable, remove, reload |
| `/mcp auth` | Open the MCP manager to sign in or sign out of an OAuth server |
| `/mcp settings` | Open the same server wizard (listed so it appears in completion) |
| `/mcp list` | Show configured servers and connection status (text) |
| `/mcp reload` | Reconnect servers and rediscover tools |
| `/tools` | Browse the effective tool inventory and toggle MCP tools |
| `/tools list` | List built-in and MCP tools as text |
| `/tools desc` | List tools with descriptions |

In the `/mcp` wizard, bearer tokens entered for an HTTP/SSE server are stored in
the credentials layer (never written to `settings.json`). Per-tool enable and
disable lives in `/tools`, which persists each server's `includeTools` /
`excludeTools` filter.

## MCP tools in read-only modes

`agent` and `debug` modes run any enabled MCP tool. The read-only modes — `ask`,
`plan`, and the `/readonly` posture — admit an MCP tool only when it is marked
read-only, because nothing else about a remote tool tells us whether calling it
changes something. There are two ways to mark one:

1. **The server declares it.** A tool whose MCP annotations set `readOnlyHint`
   is admitted automatically, but only from a server you have set
   `"trust": true` on. The MCP specification is explicit that annotations are
   hints which "are not guaranteed to provide a faithful description of tool
   behavior" and that clients "should never make tool use decisions based on
   ToolAnnotations received from untrusted servers", so an untrusted server
   cannot talk its way into `ask` mode by asserting its own harmlessness.
2. **You vouch for it.** Add the tool to the server's `readOnlyTools` list.
   Press `a` on the tool's row in `/tools`, or edit `settings.json` directly.
   This works regardless of trust or annotations, and is the only route for the
   many servers that ship no annotations at all.

```json
{
  "mcpServers": {
    "math": {
      "command": "mcp-server-calculator",
      "readOnlyTools": ["calculate", "convert"]
    }
  }
}
```

`readOnlyTools` is an allowlist rather than a blocklist on purpose: a server you
add next month must not gain access to a mode whose whole promise is that
nothing changes, just because you have not gotten around to excluding it. In
`/tools` an admitted tool is labeled `read-only`, or `read-only (declared)` when
the server's own annotation carried it — the declared kind is not editable
there, since removing it from your allowlist could not revoke the server's
annotation.

A tool's read-only state is resolved when the server connects, the same as
`trust`, so run `/mcp reload` after hand-editing `readOnlyTools`. The `a` key in
`/tools` reloads for you.

## Go code intelligence (gopls)

For Go projects you can add language-server intelligence (diagnostics,
definitions, references, hover) by pointing Sagittarius at `gopls`'s built-in MCP
server. This needs `gopls` v0.20+ on your `PATH`
(`go install golang.org/x/tools/gopls@latest`):

```json
{
  "mcpServers": {
    "gopls": {
      "command": "gopls",
      "args": ["mcp"],
      "cwd": ".",
      "trust": true
    }
  }
}
```

Its tools appear as `mcp_gopls_*` and are available in `agent`/`debug` modes;
in `plan`/`ask` they need a read-only mark like any other MCP tool (see above).
Detached `gopls mcp` sees saved files only, so write changes before requesting
diagnostics. `trust: true` is reasonable for read-only LSP tools — and it also
lets their `readOnlyHint` annotations be honored — but keep it `false` for
write-capable servers.
See [code-quality.md](../code-quality.md) for the broader verify workflow.

## Extensions

Extensions installed under `~/.sagittarius/extensions/` can declare additional
MCP servers and skills in their extension manifest. Extension MCP servers are
merged into the active server set at reload time and appear in `/mcp` as
read-only entries (view and reload, but not edit or remove here).

## Related

- Fork reference: `gemini-cli/docs/tools/mcp-server.md`
- Activate skills: `docs/reference/commands.md` (`/skills`, `activate_skill` tool)
