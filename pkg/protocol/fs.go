package protocol

// Workspace filesystem (`fs/*`) protocol limits (AD-252).
const (
	// MaxFSListEntries caps entries returned in one fs/list page so large
	// directories (for example node_modules) never breach the 8 MiB frame cap.
	MaxFSListEntries = 5000
	// MaxFSStatBatchPaths caps paths accepted in one fs/statBatch request.
	MaxFSStatBatchPaths = 500
	// MaxFSReadChunkBytes caps raw bytes returned per fs/read call (4 MiB raw
	// base64-encodes to ~5.33 MiB, safely under the 8 MiB JSON-RPC frame cap).
	MaxFSReadChunkBytes = 4 * 1024 * 1024
	// MaxFSIndexPaths caps root-relative file paths returned by fs/index.
	MaxFSIndexPaths = 100000
	// MaxFSGitStatusBytes caps git status porcelain output parsed by fs/gitStatus.
	MaxFSGitStatusBytes = 4 * 1024 * 1024
)

// FSRef identifies a local or remote workspace root for workspace-scoped fs/*
// calls without requiring an open agent session.
type FSRef struct {
	HostID string `json:"hostId,omitempty"`
	Root   string `json:"root"`
}

// FSEntry describes one directory entry or stat result using root-relative
// forward-slash paths.
type FSEntry struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	Kind      string `json:"kind"`             // "file" | "dir" | "symlink"
	Target    string `json:"target,omitempty"` // for symlinks: "file" | "dir" | "outside" | "broken"
	Size      int64  `json:"size"`
	Mode      uint32 `json:"mode,omitempty"`
	MtimeNano int64  `json:"mtimeNano"`
}

// FSListParams is the input to fs/list. Path is root-relative ("" or "." lists
// the workspace root).
type FSListParams struct {
	Ref    FSRef  `json:"ref"`
	Path   string `json:"path,omitempty"`
	Offset int    `json:"offset,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

// FSListResult is returned by fs/list, sorted directories-first then natural
// case-insensitive name order.
type FSListResult struct {
	Path      string    `json:"path"`
	Entries   []FSEntry `json:"entries"`
	Total     int       `json:"total"`
	Truncated bool      `json:"truncated,omitempty"`
}

// FSStatParams is the input to fs/stat.
type FSStatParams struct {
	Ref         FSRef  `json:"ref"`
	Path        string `json:"path,omitempty"`
	IncludeHash bool   `json:"includeHash,omitempty"`
}

// FSStatResult is returned by fs/stat. AbsPath is the host-resolved absolute
// path used for Copy Path and local Reveal in Finder/Explorer.
type FSStatResult struct {
	Entry   FSEntry `json:"entry"`
	AbsPath string  `json:"absPath"`
	Hash    string  `json:"hash,omitempty"`
}

// FSStatBatchParams is the input to fs/statBatch for polling open editor tabs
// and expanded folders in a single round-trip.
type FSStatBatchParams struct {
	Ref   FSRef    `json:"ref"`
	Paths []string `json:"paths"`
}

// FSStatBatchResult maps existing root-relative paths to their FSEntry metadata
// and lists paths that no longer exist in Missing.
type FSStatBatchResult struct {
	Entries map[string]FSEntry `json:"entries"`
	Missing []string           `json:"missing,omitempty"`
}

// FSReadParams is the input to fs/read.
type FSReadParams struct {
	Ref    FSRef  `json:"ref"`
	Path   string `json:"path"`
	Offset int64  `json:"offset,omitempty"`
	Length int    `json:"length,omitempty"`
}

// FSReadResult carries either decoded UTF-8 Text (with leading UTF-8 BOM
// stripped and flagged in BOM) or raw Data for binary / non-UTF-8 files.
type FSReadResult struct {
	Path      string `json:"path"`
	Text      string `json:"text,omitempty"`
	Data      []byte `json:"data,omitempty"`
	Encoding  string `json:"encoding"` // "utf-8" | "binary" | "non-utf8"
	EOL       string `json:"eol,omitempty"`
	BOM       bool   `json:"bom,omitempty"`
	Binary    bool   `json:"binary,omitempty"`
	Size      int64  `json:"size"`
	MtimeNano int64  `json:"mtimeNano"`
	Hash      string `json:"hash,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// FSIndexParams is the input to fs/index (Quick Open path list).
type FSIndexParams struct {
	Ref FSRef `json:"ref"`
}

// FSIndexResult lists non-ignored workspace file paths from git ls-files or a
// bounded directory walk fallback.
type FSIndexResult struct {
	Paths     []string `json:"paths"`
	Truncated bool     `json:"truncated,omitempty"`
	Source    string   `json:"source"` // "git" | "walk"
}

// FSGitStatusParams is the input to fs/gitStatus.
type FSGitStatusParams struct {
	Ref FSRef `json:"ref"`
}

// FSGitStatusEntry reports git porcelain status or ignored status for one
// root-relative path (trailing "/" omitted; directory entries propagate in UI).
type FSGitStatusEntry struct {
	Path    string `json:"path"`
	XY      string `json:"xy,omitempty"`
	Ignored bool   `json:"ignored,omitempty"`
}

// FSGitStatusResult reports repository status, active branch, and per-path
// git decorations for a workspace.
type FSGitStatusResult struct {
	IsRepo    bool               `json:"isRepo"`
	Branch    string             `json:"branch,omitempty"`
	Entries   []FSGitStatusEntry `json:"entries,omitempty"`
	Truncated bool               `json:"truncated,omitempty"`
}
