# Session protocol security model

- No TCP listener in v1. Remote reachability is SSH.
- The browser host (`sagittarius gui`) binds `127.0.0.1` only, with a
  per-launch random token in the URL. Every RPC and SSE request checks the
  token. `Origin` must be localhost.
- Unix sockets are 0600 under a 0700 run directory.
- `--yolo` is allowed on `serve`, `attach`, and `gui` (same operator as the
  TUI). It is refused when Google Chat is enabled.
- `serve` / `attach` / `gui` refuse to start inside a tool child
  (`SAGITTARIUS_TOOL_CHILD`).
- Confirm and ask fail closed (deny) on timeout.
- `KindSecret` settings rows are write-only and never returned in
  `settings/list`.
- `fs/list_dir` and workspace open/create are bounded to `$HOME` unless
  `--allow-any-path`.
