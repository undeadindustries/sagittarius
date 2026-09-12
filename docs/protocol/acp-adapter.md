# ACP adapter evaluation (not built)

The session protocol copies MCP/ACP `ContentBlock` shapes so a thin ACP
v1/v2 adapter can sit on `internal/host` later without a second session
factory.

What would map:

| ACP | Sagittarius |
| --- | --- |
| `initialize` / `session/new` | same names, different capability object |
| `session/prompt` content blocks | `text` / `image` / `resource` already match |
| permission requests | `tool/confirm` (ID request, fail-closed) |

What would not:

- ACP's agent-side filesystem tools vs Sagittarius built-in tools
- ACP session updates vs our `session/update` type union
- ACP's cwd-as-workspace vs our explicit `workspace/open`

Recommendation: keep the native protocol as the product surface. If an
ACP client is needed, write `internal/acp` as a translation leaf that
opens `host.Session` and maps methods. Do not replace `internal/protocol`.
