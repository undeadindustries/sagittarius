// Package fsservice implements workspace-confined filesystem operations backing
// the Protocol v2 `fs/*` RPC family for both local (`*os.Root`) and remote SSH
// (`tools.Host` / `sagittarius proxy`) workspaces.
//
// Security invariants:
//   - All wire paths are root-relative with forward slashes; absolute paths,
//     `~`, NUL bytes, control characters, and `..` escapes are rejected before
//     touching the filesystem.
//   - Local workspaces open `*os.Root` (`os.OpenRoot`) so kernel-enforced
//     descriptor resolution blocks symlink escapes and TOCTOU swaps.
//   - Remote workspaces compose existing `tools.Host` methods through a
//     validated `*tools.Workspace` (backed on the remote end by `sagittarius
//     proxy`'s own `*os.Root` sandbox), avoiding any `toolhost` wire skew.
//   - Internal Sagittarius directories (`.sagittarius/trash` and
//     `.sagittarius/snapshots`) are hidden from listings and indices and
//     rejected with `protocol.ErrCodeFSProtected` if addressed directly.
package fsservice
