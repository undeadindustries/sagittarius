// Package toolhost implements the Protocol v2 ToolHost server (`sagittarius proxy`)
// and its client-side `tools.Host` adapter (`RemoteHost`).
//
// In the default "brain local, hands remote" topology (AD-200), the agent turn
// loop, provider calls, and API keys stay on the user's workstation while
// workspace file operations, PTY/non-PTY subprocesses, symbol indexing, and
// walks run on the remote host over an NDJSON JSON-RPC 2.0 stream.
//
// Security boundaries:
//   - The server confines workspace operations using Go's kernel-backed os.Root
//     so path traversal (`..`) and symlink escapes inside the repository are
//     rejected race-free with `-32009 permission_denied`, even if client checks
//     were bypassed.
//   - Protected metadata paths (`.sagittarius/snapshots`, `.git/hooks`,
//     `.git/config`) are rejected on every mutating call.
//   - Client connections register zero JSON-RPC request handlers; the server
//     can only emit output/exit notifications for process IDs the client opened,
//     bounded by per-stream credit windows.
//   - `internal/archtest` forbids importing `internal/credentials`,
//     `internal/provider`, or `internal/agent` here.
package toolhost
