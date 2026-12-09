package protocol

// Wire budgets for changes/* and fs/gitDiff responses so payloads stay well
// under the 8 MiB JSON-RPC frame cap.
const (
	MaxChangesDiffBytes        = 4 * 1024 * 1024
	MaxChangesFiles            = 2000
	MaxFSGitDiffBytes          = 4 * 1024 * 1024
	MaxFSGitDiffUntrackedBytes = 1024 * 1024
)

// DiffLine represents one line in a structured unified diff hunk over the wire.
type DiffLine struct {
	// Op is " " (context), "-" (removed), or "+" (added).
	Op        string `json:"op"`
	Text      string `json:"text"`
	NoNewline bool   `json:"noNewline,omitempty"`
}

// DiffHunk is one contiguous unified-diff hunk with stable content-derived ID.
type DiffHunk struct {
	ID       string     `json:"id,omitempty"`
	OldStart int        `json:"oldStart"`
	OldLines int        `json:"oldLines"`
	NewStart int        `json:"newStart"`
	NewLines int        `json:"newLines"`
	Lines    []DiffLine `json:"lines"`
}

// ChangeFile summarizes one file with pending agent changes in a session.
type ChangeFile struct {
	Path      string   `json:"path"`
	Status    string   `json:"status"` // "added" | "modified" | "deleted"
	Additions int      `json:"additions"`
	Deletions int      `json:"deletions"`
	Turns     []int    `json:"turns,omitempty"`
	CallIDs   []string `json:"callIds,omitempty"`
	Pending   bool     `json:"pending"`
	Binary    bool     `json:"binary,omitempty"`
	TooLarge  bool     `json:"tooLarge,omitempty"`
}

// ChangeTurn summarizes one user turn that modified at least one file.
//
// Time is an RFC 3339 (nanosecond) UTC string, empty when unknown, so the
// generated JSON Schema matches the wire format and omitempty actually omits.
type ChangeTurn struct {
	Turn      int      `json:"turn"`
	Label     string   `json:"label"`
	Time      string   `json:"time,omitempty"`
	Files     []string `json:"files"`
	CanReject bool     `json:"canReject"`
	Additions int      `json:"additions"`
	Deletions int      `json:"deletions"`
}

// ChangesListParams requests the pending file and turn summary for a session.
type ChangesListParams struct {
	SessionID string `json:"sessionId"`
}

// ChangesListResult is the reply to changes/list.
type ChangesListResult struct {
	Files     []ChangeFile `json:"files"`
	Turns     []ChangeTurn `json:"turns"`
	Enabled   bool         `json:"enabled"`
	Rev       int          `json:"rev"`
	Truncated bool         `json:"truncated,omitempty"`
}

// ChangesDiffParams requests structured hunks for one file in a session or turn.
type ChangesDiffParams struct {
	SessionID string `json:"sessionId"`
	Path      string `json:"path"`
	Mode      string `json:"mode,omitempty"` // "session" (default) | "turn"
	Turn      int    `json:"turn,omitempty"`
}

// ChangesDiffResult is the reply to changes/diff.
type ChangesDiffResult struct {
	Path     string     `json:"path"`
	Status   string     `json:"status"`
	OldHash  string     `json:"oldHash"`
	NewHash  string     `json:"newHash"`
	Binary   bool       `json:"binary,omitempty"`
	TooLarge bool       `json:"tooLarge,omitempty"`
	Pending  bool       `json:"pending"`
	Hunks    []DiffHunk `json:"hunks,omitempty"`
}

// ChangesRejectParams reverts selected hunks (or the entire pending file when
// HunkIDs is empty) for Path in SessionID.
type ChangesRejectParams struct {
	SessionID string   `json:"sessionId"`
	Path      string   `json:"path"`
	HunkIDs   []string `json:"hunkIds,omitempty"`
	IfHash    string   `json:"ifHash,omitempty"`
}

// ChangesRejectResult is the reply to changes/reject.
type ChangesRejectResult struct {
	Seq   int      `json:"seq"`
	Count int      `json:"count"`
	Paths []string `json:"paths"`
	Rev   int      `json:"rev"`
}

// ChangesRejectTurnParams reverts all files modified in Turn back to their
// pre-turn state.
type ChangesRejectTurnParams struct {
	SessionID string `json:"sessionId"`
	Turn      int    `json:"turn"`
}

// ChangesRejectTurnResult is the reply to changes/rejectTurn.
type ChangesRejectTurnResult struct {
	Seq   int      `json:"seq"`
	Count int      `json:"count"`
	Paths []string `json:"paths"`
	Rev   int      `json:"rev"`
}

// ChangesAcceptParams marks selected hunks, one file (Path set, HunkIDs empty),
// or all pending files (Path empty) as reviewed without touching disk.
type ChangesAcceptParams struct {
	SessionID string   `json:"sessionId"`
	Path      string   `json:"path,omitempty"`
	HunkIDs   []string `json:"hunkIds,omitempty"`
}

// ChangesAcceptResult is the reply to changes/accept.
type ChangesAcceptResult struct {
	Rev int `json:"rev"`
}

// ChangesUndoParams undoes a recent changes/reject or changes/rejectTurn batch
// only when the snapshot stack top matches ExpectSeq.
type ChangesUndoParams struct {
	SessionID string `json:"sessionId"`
	ExpectSeq int    `json:"expectSeq"`
	Count     int    `json:"count,omitempty"`
}

// ChangesUndoResult is the reply to changes/undo.
type ChangesUndoResult struct {
	Paths []string `json:"paths"`
	Rev   int      `json:"rev"`
}

// FSGitDiffParams requests a read-only git worktree diff for a workspace.
type FSGitDiffParams struct {
	Ref    FSRef  `json:"ref"`
	Path   string `json:"path,omitempty"`
	Staged bool   `json:"staged,omitempty"`
}

// FSGitDiffFile is one changed or untracked file returned by fs/gitDiff.
type FSGitDiffFile struct {
	Path      string     `json:"path"`
	OldPath   string     `json:"oldPath,omitempty"`
	Status    string     `json:"status"` // "added" | "modified" | "deleted" | "renamed"
	Additions int        `json:"additions"`
	Deletions int        `json:"deletions"`
	Binary    bool       `json:"binary,omitempty"`
	TooLarge  bool       `json:"tooLarge,omitempty"`
	Hunks     []DiffHunk `json:"hunks,omitempty"`
}

// FSGitDiffResult is the reply to fs/gitDiff.
type FSGitDiffResult struct {
	IsRepo    bool            `json:"isRepo"`
	Files     []FSGitDiffFile `json:"files,omitempty"`
	Truncated bool            `json:"truncated,omitempty"`
}
