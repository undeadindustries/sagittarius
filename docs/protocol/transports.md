# Session protocol transports

The session protocol never opens a TCP listener. Both ends share a byte stream.

## stdio

`sagittarius serve --stdio` speaks JSON-RPC NDJSON on stdin/stdout. The GUI
host (`sagittarius gui --remote user@host`) runs `ssh host sagittarius serve --stdio`
and owns that pipe. One GUI window is one process. EOF is cancel then close.

## Unix socket

A live session may also listen on `~/.sagittarius/run/<slug>/<sid>.sock`
(directory 0700, socket 0600). Paths that exceed the OS Unix-socket limit
fall back to `$XDG_RUNTIME_DIR`. `sagittarius attach --stdio <sid>` is a
byte bridge only — it does not parse the protocol — so SSH still carries
stdio.

`sagittarius sessions --json` lists sockets joined with `session.Probe`.
`--prune` removes a socket only when the flock is `ProbeFree`.

## Browser host

`sagittarius gui` binds `127.0.0.1:<ephemeral>` and serves `web/` from
`embed.FS`. Measured embed size (`web/` on disk, 2026-09-12): 10,010 bytes
(`index.html` + `app.js` + `style.css`). The Go binary grows by that amount
plus `embed` metadata — no Node toolchain in `make build`.
