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
	// MaxFSWriteBytes caps UTF-8 text files saved via single-shot fs/write (4 MiB).
	MaxFSWriteBytes = 4 * 1024 * 1024
	// MaxFSWriteChunkBytes caps raw bytes sent in one staged fs/writeChunk call (4 MiB).
	MaxFSWriteChunkBytes = 4 * 1024 * 1024
	// MaxFSIndexPaths caps root-relative file paths returned by fs/index.
	MaxFSIndexPaths = 100000
	// MaxFSGitStatusBytes caps git status porcelain output parsed by fs/gitStatus.
	MaxFSGitStatusBytes = 4 * 1024 * 1024
	// MaxFSGitBranchesBytes caps git for-each-ref output parsed by fs/gitBranches.
	MaxFSGitBranchesBytes = 4 * 1024 * 1024
	// MaxFSCopyEntries caps entries duplicated in one recursive fs/copy call.
	MaxFSCopyEntries = 20000
	// MaxFSCopyBytes caps total bytes duplicated in one recursive fs/copy call (4 GiB).
	MaxFSCopyBytes = int64(4) * 1024 * 1024 * 1024
	// LargeFSCopyConfirmBytes is the threshold above which fs/copyAcross returns
	// NeedsConfirm: true unless ConfirmedLarge is set (500 MiB).
	LargeFSCopyConfirmBytes = int64(500) * 1024 * 1024
	// MaxFSWatchDirs caps expanded directories watched per workspace via fs/watch.
	MaxFSWatchDirs = 128
	// MaxFSWatchFiles caps open file paths watched (via parent directories) per workspace.
	MaxFSWatchFiles = 64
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
	Name       string `json:"name"`
	Path       string `json:"path"`
	Kind       string `json:"kind"`                 // "file" | "dir" | "symlink"
	Target     string `json:"target,omitempty"`     // for symlinks: "file" | "dir" | "outside" | "broken"
	LinkTarget string `json:"linkTarget,omitempty"` // for symlinks: link target string (never followed by zip download)
	Size       int64  `json:"size"`
	Mode       uint32 `json:"mode,omitempty"`
	MtimeNano  int64  `json:"mtimeNano"`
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
	Raw    bool   `json:"raw,omitempty"`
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

// FSGitBranchesParams is the input to fs/gitBranches.
type FSGitBranchesParams struct {
	Ref FSRef `json:"ref"`
}

// FSGitBranch describes one local or remote-tracking Git branch returned by
// fs/gitBranches.
type FSGitBranch struct {
	Name           string `json:"name"`
	Remote         string `json:"remote,omitempty"`
	Current        bool   `json:"current,omitempty"`
	Upstream       string `json:"upstream,omitempty"`
	Ahead          int    `json:"ahead,omitempty"`
	Behind         int    `json:"behind,omitempty"`
	CommitSHA      string `json:"commitSha,omitempty"`
	CommitSubject  string `json:"commitSubject,omitempty"`
	LastCommitUnix int64  `json:"lastCommitUnix,omitempty"`
}

// FSGitBranchesResult reports the workspace repository's current checkout
// state, working-tree cleanliness, any blocking in-progress Git operation, and
// available local and remote-tracking branches.
type FSGitBranchesResult struct {
	IsRepo       bool          `json:"isRepo"`
	Current      string        `json:"current,omitempty"`
	Detached     bool          `json:"detached,omitempty"`
	HeadSHA      string        `json:"headSha,omitempty"`
	Dirty        bool          `json:"dirty,omitempty"`
	InProgressOp string        `json:"inProgressOp,omitempty"`
	Branches     []FSGitBranch `json:"branches,omitempty"`
}

// FSGitCheckoutParams requests switching the workspace working tree to Branch,
// creating a new local branch from HEAD when Create is true, or creating a
// local tracking branch from TrackRemote (for example "origin/feat/foo").
type FSGitCheckoutParams struct {
	Ref         FSRef  `json:"ref"`
	Branch      string `json:"branch,omitempty"`
	Create      bool   `json:"create,omitempty"`
	TrackRemote string `json:"trackRemote,omitempty"`
}

// FSGitCheckoutResult reports the resulting HEAD state after fs/gitCheckout.
type FSGitCheckoutResult struct {
	Branch         string `json:"branch,omitempty"`
	PreviousBranch string `json:"previousBranch,omitempty"`
	HeadSHA        string `json:"headSha,omitempty"`
	Detached       bool   `json:"detached,omitempty"`
}

// FSCreateParams creates an empty file or directory (plus missing parent
// directories) at Path. Fails with ErrCodeFSConflict if Path already exists.
type FSCreateParams struct {
	Ref  FSRef  `json:"ref"`
	Path string `json:"path"`
	Kind string `json:"kind"` // "file" | "dir"
}

// FSCreateResult returns metadata for the newly created entry.
type FSCreateResult struct {
	Entry FSEntry `json:"entry"`
}

// FSRenameParams moves or renames From to To within the workspace root.
type FSRenameParams struct {
	Ref       FSRef  `json:"ref"`
	From      string `json:"from"`
	To        string `json:"to"`
	Overwrite bool   `json:"overwrite,omitempty"`
}

// FSRenameResult returns metadata for the entry at To.
type FSRenameResult struct {
	Entry FSEntry `json:"entry"`
}

// FSCopyParams duplicates From (file or directory tree) to To within the
// workspace root, bounded by MaxFSCopyEntries and MaxFSCopyBytes.
type FSCopyParams struct {
	Ref  FSRef  `json:"ref"`
	From string `json:"from"`
	To   string `json:"to"`
}

// FSCopyResult reports the root entry created at To and total copied counts.
type FSCopyResult struct {
	Entry  FSEntry `json:"entry"`
	Copied int     `json:"copied"`
	Bytes  int64   `json:"bytes"`
}

// FSCopyAcrossTrashedItem pairs a workspace-relative path with its project-trash
// ID so callers can record undo/redo entries for replaced or cut items.
type FSCopyAcrossTrashedItem struct {
	Path    string `json:"path"`
	TrashID string `json:"trashId"`
}

// FSCopyAcrossParams configures a daemon-side cross-workspace copy or cut
// between two local workspaces or two workspaces on the same brain-remote host.
type FSCopyAcrossParams struct {
	SrcRef         FSRef    `json:"srcRef"`
	SrcPaths       []string `json:"srcPaths"`
	DstRef         FSRef    `json:"dstRef"`
	DstDir         string   `json:"dstDir"`
	Mode           string   `json:"mode"`                     // "copy" | "cut"
	ConflictPolicy string   `json:"conflictPolicy,omitempty"` // "" | "ask" | "skip" | "keep_both" | "replace"
	ConfirmedLarge bool     `json:"confirmedLarge,omitempty"`
}

// FSCopyAcrossResult summarizes a daemon-side cross-workspace copy or cut
// operation, including confirmation gates, conflicts, created/replaced/trashed
// paths, skipped entries, and any non-fatal per-file errors.
type FSCopyAcrossResult struct {
	NeedsConfirm     bool                      `json:"needsConfirm,omitempty"`
	TotalBytes       int64                     `json:"totalBytes"`
	TotalFiles       int                       `json:"totalFiles"`
	Conflicts        []string                  `json:"conflicts,omitempty"`
	CreatedPaths     []string                  `json:"createdPaths,omitempty"`
	ReplacedItems    []FSCopyAcrossTrashedItem `json:"replacedItems,omitempty"`
	TrashedSources   []FSCopyAcrossTrashedItem `json:"trashedSources,omitempty"`
	SkippedSymlinks  []string                  `json:"skippedSymlinks,omitempty"`
	SkippedConflicts []string                  `json:"skippedConflicts,omitempty"`
	CopiedFiles      int                       `json:"copiedFiles"`
	CopiedBytes      int64                     `json:"copiedBytes"`
	Errors           []string                  `json:"errors,omitempty"`
}

// FSTrashParams moves workspace paths into <root>/.sagittarius/trash/<id>/
// (or permanently deletes them when Permanent is true after an EXDEV prompt).
type FSTrashParams struct {
	Ref       FSRef    `json:"ref"`
	Paths     []string `json:"paths"`
	Permanent bool     `json:"permanent,omitempty"`
}

// FSTrashedItem records one item moved into the project trash (or permanently
// removed when TrashID is empty).
type FSTrashedItem struct {
	TrashID string `json:"trashId,omitempty"`
	Path    string `json:"path"`
	Kind    string `json:"kind"`
	Bytes   int64  `json:"bytes"`
}

// FSTrashResult lists every item processed by fs/trash.
type FSTrashResult struct {
	Items []FSTrashedItem `json:"items"`
}

// FSRestoreParams restores items from .sagittarius/trash back to their
// recorded original workspace paths.
type FSRestoreParams struct {
	Ref       FSRef    `json:"ref"`
	TrashIDs  []string `json:"trashIds"`
	Overwrite bool     `json:"overwrite,omitempty"`
}

// FSRestoredItem records one successfully restored trash entry.
type FSRestoredItem struct {
	TrashID string `json:"trashId"`
	Path    string `json:"path"`
}

// FSRestoreResult reports restored entries and any original paths skipped
// because another file now occupies them (when Overwrite is false).
type FSRestoreResult struct {
	Restored  []FSRestoredItem `json:"restored"`
	Conflicts []string         `json:"conflicts,omitempty"`
}

// FSTrashListParams lists recoverable items in <root>/.sagittarius/trash.
type FSTrashListParams struct {
	Ref FSRef `json:"ref"`
}

// FSTrashEntry describes one recoverable item in Recently Deleted.
type FSTrashEntry struct {
	TrashID   string `json:"trashId"`
	Path      string `json:"path"`
	Kind      string `json:"kind"`
	DeletedAt string `json:"deletedAt"`
	Bytes     int64  `json:"bytes"`
}

// FSTrashListResult returns recoverable trash items ordered newest-first.
type FSTrashListResult struct {
	Items []FSTrashEntry `json:"items"`
}

// FSTrashPurgeParams permanently deletes specific entries from .sagittarius/trash.
type FSTrashPurgeParams struct {
	Ref      FSRef    `json:"ref"`
	TrashIDs []string `json:"trashIds"`
}

// FSTrashPurgeResult reports the count of permanently purged trash entries.
type FSTrashPurgeResult struct {
	Purged int `json:"purged"`
}

// FSWriteParams writes UTF-8 text to Path atomically, preserving EOL ("lf" or
// "crlf") and leading UTF-8 BOM, and rejecting writes with ErrCodeFSConflict
// when IfHash is non-empty and differs from the current on-disk sha256.
type FSWriteParams struct {
	Ref        FSRef  `json:"ref"`
	Path       string `json:"path"`
	Text       string `json:"text"`
	EOL        string `json:"eol,omitempty"` // "lf" | "crlf"
	BOM        bool   `json:"bom,omitempty"`
	IfHash     string `json:"ifHash,omitempty"`
	CreateOnly bool   `json:"createOnly,omitempty"`
}

// FSConflictData is attached to ErrCodeFSConflict error.data on stale saves.
type FSConflictData struct {
	CurrentHash string `json:"currentHash,omitempty"`
	MtimeNano   int64  `json:"mtimeNano,omitempty"`
}

// FSWriteResult returns the updated entry metadata, sha256 hash, and resolved
// host absolute path for FileStateRegistry synchronization.
type FSWriteResult struct {
	Entry   FSEntry `json:"entry"`
	Hash    string  `json:"hash"`
	AbsPath string  `json:"absPath,omitempty"`
}

// FSWriteBeginParams starts a chunked atomic file upload to Path inside Ref.
// When Overwrite is false and Path already exists, fails with ErrCodeFSConflict.
type FSWriteBeginParams struct {
	Ref       FSRef  `json:"ref"`
	Path      string `json:"path"`
	Mode      uint32 `json:"mode,omitempty"`
	Overwrite bool   `json:"overwrite,omitempty"`
}

// FSWriteBeginResult returns the server-minted staged upload token.
type FSWriteBeginResult struct {
	UploadID string `json:"uploadId"`
}

// FSWriteChunkParams appends up to MaxFSWriteChunkBytes at sequential Offset.
type FSWriteChunkParams struct {
	Ref      FSRef  `json:"ref"`
	UploadID string `json:"uploadId"`
	Offset   int64  `json:"offset"`
	Data     []byte `json:"data"`
}

// FSWriteCommitParams fsyncs and atomically renames the staged upload into place.
type FSWriteCommitParams struct {
	Ref      FSRef  `json:"ref"`
	UploadID string `json:"uploadId"`
}

// FSWriteCommitResult returns the committed entry metadata and resolved host path.
type FSWriteCommitResult struct {
	Entry   FSEntry `json:"entry"`
	AbsPath string  `json:"absPath,omitempty"`
}

// FSWriteAbortParams discards an uncommitted staged upload and deletes its temp file.
type FSWriteAbortParams struct {
	Ref      FSRef  `json:"ref"`
	UploadID string `json:"uploadId"`
}

// FSWatchParams registers or replaces the caller's watched workspace targets
// (expanded tree directories, open editor file paths, and optional .git
// sentinels) for live files_changed notifications.
type FSWatchParams struct {
	Ref      FSRef    `json:"ref"`
	Dirs     []string `json:"dirs,omitempty"`
	Files    []string `json:"files,omitempty"`
	WatchGit bool     `json:"watchGit,omitempty"`
}

// FSWatchResult reports whether OS-backed live watching is active or the
// client should continue polling.
type FSWatchResult struct {
	Active      bool   `json:"active"`
	Mode        string `json:"mode"` // "fsnotify" | "remote-fsnotify" | "poll"
	WatchedDirs int    `json:"watchedDirs"`
	Partial     bool   `json:"partial,omitempty"`
}

// FSUnwatchParams removes the caller's filesystem watch subscription for Ref.
type FSUnwatchParams struct {
	Ref FSRef `json:"ref"`
}
