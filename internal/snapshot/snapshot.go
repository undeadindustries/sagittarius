// Package snapshot records the file mutations Sagittarius performs during a
// session so the user can review them (/diff, Changes tab) and revert them
// (/undo, reject).
//
// Rather than a shadow git repository (the OpenCode/fork approach, which has
// well-documented data-loss failure modes around silent `git add` failures and
// multi-gigabyte full-body diffs), Sagittarius captures the before/after
// content of each file edit directly. This is dependency-free, works in
// non-git projects, is session-scoped by construction (only Sagittarius writes
// are tracked, never unrelated worktree drift), and computes unified diffs in
// process. Per-file content is capped (config.DefaultSnapshotMaxFileBytes) so a
// single huge file is recorded as metadata only.
//
// The snapshot index lives under ~/.sagittarius/tmp/<slug>/snapshots/, outside
// the project root, so the agent's workspace-bounded file tools can never reach
// or corrupt it.
package snapshot

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/storage"
)

// FileSystem abstracts the workspace file operations needed to capture and
// restore file snapshots without importing internal/tools.
type FileSystem interface {
	ReadFile(path string) ([]byte, error)
	WriteFile(path string, data []byte, perm fs.FileMode) error
	Remove(path string) error
	Stat(path string) (fs.FileInfo, error)
	MkdirAll(path string, perm fs.FileMode) error
}

type osFS struct{}

func (osFS) ReadFile(path string) ([]byte, error) { return os.ReadFile(path) }

func (osFS) WriteFile(path string, data []byte, perm fs.FileMode) error {
	// Atomic write: temp file in target directory, fsync, close, rename.
	// Preserves existing file mode when overwriting an existing file, and
	// refuses to bypass POSIX read-only permissions via rename.
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		perm = info.Mode().Perm()
		if perm&0o200 == 0 {
			return &os.PathError{Op: "open", Path: path, Err: os.ErrPermission}
		}
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".sag-snap-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (osFS) Remove(path string) error                     { return os.Remove(path) }
func (osFS) Stat(path string) (fs.FileInfo, error)        { return os.Stat(path) }
func (osFS) MkdirAll(path string, perm fs.FileMode) error { return os.MkdirAll(path, perm) }

// Options configures NewManager.
type Options struct {
	// MaxFileBytes caps the size of file content captured per snapshot. Files
	// larger than this are recorded as metadata only (diff/undo unavailable).
	// Non-positive falls back to config.DefaultSnapshotMaxFileBytes.
	MaxFileBytes int
	// FileSystem overrides local OS file operations for workspace files when
	// non-nil (satisfied by tools.Host).
	FileSystem FileSystem
	// WorkspaceKey overrides projectRoot when resolving the client-side
	// ~/.sagittarius/tmp/<slug>/snapshots directory (for example
	// "ssh://<host>/<root>"), keeping remote and local sessions isolated.
	WorkspaceKey string
}

// Sentinel errors returned by undo and Changes review operations.
var (
	// ErrExternalModification reports that a file on disk differs from the bytes
	// recorded by CommitWrite (edited, deleted, or replaced externally after the
	// agent wrote it), so Undo/Reject refuses to clobber user changes unless
	// forced.
	ErrExternalModification = errors.New("modified since agent wrote it")
	// ErrStaleHunk reports that a requested hunk ID, content hash, or expected
	// stack sequence no longer matches the current snapshot state.
	ErrStaleHunk = errors.New("change state is stale; reload diff")
	// ErrTurnSuperseded reports that a later turn also modified one or more
	// files in the requested turn, so whole-turn reject is disallowed.
	ErrTurnSuperseded = errors.New("a later turn also changed these files; reject per hunk instead")
	// ErrDisabled reports that snapshots are disabled for this session.
	ErrDisabled = errors.New("snapshots are disabled")
	// ErrNotFound reports that no tracked change exists for the requested file or turn.
	ErrNotFound = errors.New("no tracked changes found")
	// ErrTooLarge reports that a file or diff exceeds snapshot/diff size limits.
	ErrTooLarge = errors.New("file too large to snapshot")
	// ErrBinaryUnsupported reports that hunk-level reject/accept was requested
	// for a binary file (full-file reject/accept must be used instead).
	ErrBinaryUnsupported = errors.New("hunk actions are not supported for binary files")
)

// UndoOptions configures Manager.UndoWithOptions.
type UndoOptions struct {
	// Force bypasses the post-write content check and overwrites external edits
	// or recreates externally deleted files with the pre-agent snapshot.
	Force bool
}

const (
	recordKindWrite  = "write"
	recordKindReject = "reject"
	recordKindTurn   = "turn"
	recordKindAccept = "accept"

	maxTurnLabelRunes = 120
)

// change records one file mutation (write or reject) on the undo stack.
// It is embedded in indexRecord so v2 JSONL lines remain structurally
// backwards-compatible with v1 write records.
type change struct {
	Rel          string    `json:"path,omitempty"`
	Tool         string    `json:"tool,omitempty"`
	Before       string    `json:"before,omitempty"`
	After        string    `json:"after,omitempty"`
	Existed      bool      `json:"existed,omitempty"`
	AfterExisted *bool     `json:"afterExisted,omitempty"`
	Skipped      bool      `json:"skipped,omitempty"`
	Seq          int       `json:"seq,omitempty"`
	Time         time.Time `json:"time,omitzero"`

	// V2 metadata attached to write/reject entries.
	Kind   string `json:"kind,omitempty"`
	Turn   int    `json:"turn,omitempty"`
	CallID string `json:"callId,omitempty"`
}

// indexRecord is the wire format of one JSONL line in the session snapshot
// index. Legacy v1 lines have Kind == "" and decode as writes.
type indexRecord struct {
	change
	Label string `json:"label,omitempty"` // kind=turn: single-line prompt preview
	Base  string `json:"base,omitempty"`  // kind=accept: accepted baseline bytes
	Upto  int    `json:"upto,omitempty"`  // kind=accept: highest stack seq covered
}

type turnMeta struct {
	Turn  int
	Label string
	Time  time.Time
}

type acceptState struct {
	base    string
	existed bool
	upto    int
	time    time.Time
}

// Manager tracks per-session file changes, undo history, and review state.
type Manager struct {
	root string
	// spelledRoot is projectRoot as the caller passed it (cleaned). Paths built
	// from that spelling instead of a symlink-resolved one still map into root.
	spelledRoot  string
	indexPath    string
	maxFileBytes int
	fs           FileSystem
	preexisting  bool // true if indexPath already existed before NewManager ran

	mu      sync.Mutex
	pending map[string]captured // absPath -> state captured before the write
	stack   []change            // LIFO undo stack for this session

	firstBefore  map[string]string      // rel -> content before the first write
	firstExisted map[string]bool        // rel -> existed before the first write
	lastAfter    map[string]string      // rel -> content after the latest write
	lastExisted  map[string]bool        // rel -> existed after the latest write
	turns        map[int]turnMeta       // turn ordinal -> label & timestamp
	turnWritten  map[int]bool           // turns already persisted to indexPath
	accepts      map[string]acceptState // rel -> accepted review baseline
	currentTurn  int
	seq          int
	rev          int
	onChange     func()
}

type captured struct {
	content string
	existed bool
	skipped bool
}

// NewManager constructs a Manager rooted at projectRoot. The session index is
// created under ~/.sagittarius/tmp/<slug>/snapshots/<sessionID>.jsonl.
func NewManager(projectRoot, sessionID string, opts Options) (*Manager, error) {
	root, err := canonicalRootWithFS(projectRoot, opts.FileSystem)
	if err != nil {
		return nil, err
	}
	tmpKey := strings.TrimSpace(opts.WorkspaceKey)
	if tmpKey == "" {
		tmpKey = root
	}
	tmp, err := storage.ProjectTmpDir(tmpKey)
	if err != nil {
		return nil, fmt.Errorf("snapshot: resolve tmp dir: %w", err)
	}
	snapDir := filepath.Join(tmp, "snapshots")
	if err := os.MkdirAll(snapDir, 0o700); err != nil {
		return nil, fmt.Errorf("snapshot: create dir %q: %w", snapDir, err)
	}
	maxBytes := opts.MaxFileBytes
	if maxBytes <= 0 {
		maxBytes = config.DefaultSnapshotMaxFileBytes
	}
	fsys := opts.FileSystem
	if fsys == nil {
		fsys = osFS{}
	}
	m := &Manager{
		root:         root,
		spelledRoot:  filepath.Clean(strings.TrimSpace(projectRoot)),
		indexPath:    filepath.Join(snapDir, sanitizeSessionID(sessionID)+".jsonl"),
		maxFileBytes: maxBytes,
		fs:           fsys,
		pending:      make(map[string]captured),
		firstBefore:  make(map[string]string),
		firstExisted: make(map[string]bool),
		lastAfter:    make(map[string]string),
		lastExisted:  make(map[string]bool),
		turns:        make(map[int]turnMeta),
		turnWritten:  make(map[int]bool),
		accepts:      make(map[string]acceptState),
	}
	// Replay any existing index for this session id so /diff, /undo, and
	// Changes work across separate processes and resumed sessions.
	m.loadIndex()
	return m, nil
}

// loadIndex replays the on-disk session index into in-memory tracking. Corrupt
// or partial lines are skipped (best-effort) so a truncated index never blocks
// startup. Caller is the constructor, before the Manager is shared.
func (m *Manager) loadIndex() {
	data, err := os.ReadFile(m.indexPath)
	if err != nil {
		return
	}
	m.preexisting = true
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var rec indexRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		switch rec.Kind {
		case recordKindTurn:
			if rec.Turn > 0 {
				m.turns[rec.Turn] = turnMeta{Turn: rec.Turn, Label: rec.Label, Time: rec.Time}
				m.turnWritten[rec.Turn] = true
				if rec.Turn > m.currentTurn {
					m.currentTurn = rec.Turn
				}
			}
		case recordKindAccept:
			if rec.Rel != "" {
				m.accepts[rec.Rel] = acceptState{
					base:    rec.Base,
					existed: rec.Existed,
					upto:    rec.Upto,
					time:    rec.Time,
				}
			}
		case "", recordKindWrite, recordKindReject:
			c := rec.change
			if c.Rel == "" {
				continue
			}
			if c.Kind == "" {
				c.Kind = recordKindWrite
			}
			if _, seen := m.firstBefore[c.Rel]; !seen {
				m.firstBefore[c.Rel] = c.Before
				m.firstExisted[c.Rel] = c.Existed
			}
			m.lastAfter[c.Rel] = c.After
			m.lastExisted[c.Rel] = changeAfterExisted(c)
			m.stack = append(m.stack, c)
			if c.Seq > m.seq {
				m.seq = c.Seq
			}
			if c.Turn > m.currentTurn {
				m.currentTurn = c.Turn
			}
		}
	}
	if len(m.stack) > 0 || len(m.accepts) > 0 {
		m.rev = 1
	}
}

func changeAfterExisted(c change) bool {
	if c.AfterExisted != nil {
		return *c.AfterExisted
	}
	return true
}

// Enabled reports whether snapshotting is active. A nil Manager is disabled.
func (m *Manager) Enabled() bool { return m != nil }

// Root returns the canonical workspace root tracked by this Manager.
func (m *Manager) Root() string {
	if m == nil {
		return ""
	}
	return m.root
}

// OnChange registers a callback invoked (outside m.mu) whenever tracked file
// changes or review state change (commit, undo, reject, or accept). Passing nil
// clears the callback.
func (m *Manager) OnChange(fn func()) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.onChange = fn
	m.mu.Unlock()
}

func (m *Manager) notifyChange(fn func()) {
	if fn != nil {
		fn()
	}
}

// BeginTurn records the start of a user turn so subsequent agent edits can be
// grouped and reviewed by turn. Turn metadata is persisted lazily on the first
// write in that turn so read-only chats do not create snapshot index files.
func (m *Manager) BeginTurn(n int, label string) {
	if m == nil {
		return
	}
	clean := normalizeTurnLabel(label)
	now := time.Now().UTC()

	m.mu.Lock()
	if n <= 0 {
		n = m.currentTurn + 1
	}
	m.currentTurn = n
	m.turns[n] = turnMeta{Turn: n, Label: clean, Time: now}
	m.mu.Unlock()
}

// UndoTarget identifies the topmost file mutation that /undo would revert.
type UndoTarget struct {
	Path      string
	Turn      int
	TurnLabel string
}

// LatestUndoTarget returns metadata for the topmost entry on the undo stack
// when any unreviewed pending changes exist. Nil-safe.
func (m *Manager) LatestUndoTarget() (UndoTarget, bool) {
	if m == nil {
		return UndoTarget{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.stack) == 0 {
		return UndoTarget{}, false
	}
	top := m.stack[len(m.stack)-1]
	if top.Rel == "" || !m.isFilePendingLocked(top.Rel) {
		return UndoTarget{}, false
	}
	label := ""
	if top.Turn > 0 {
		label = m.turns[top.Turn].Label
	}
	return UndoTarget{
		Path:      top.Rel,
		Turn:      top.Turn,
		TurnLabel: label,
	}, true
}

// TopUndoPaths returns the sorted unique relative paths of the top n undo stack
// entries (used by the daemon to check protected paths and acquire locks before
// running /undo). Nil-safe.
func (m *Manager) TopUndoPaths(n int) []string {
	if m == nil {
		return nil
	}
	if n <= 0 {
		n = 1
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.stack) == 0 {
		return nil
	}
	if n > len(m.stack) {
		n = len(m.stack)
	}
	seen := make(map[string]struct{}, n)
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		rel := m.stack[len(m.stack)-1-i].Rel
		if rel == "" {
			continue
		}
		if _, dup := seen[rel]; !dup {
			seen[rel] = struct{}{}
			out = append(out, rel)
		}
	}
	sort.Strings(out)
	return out
}

// TurnPathsFrom returns the sorted unique relative paths that would be touched
// by UndoFromTurnBestEffort(fromTurn). Nil-safe.
func (m *Manager) TurnPathsFrom(fromTurn int) []string {
	if m == nil || fromTurn <= 0 {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	seen := make(map[string]struct{})
	for _, c := range m.stack {
		if c.Turn >= fromTurn && c.Rel != "" {
			seen[c.Rel] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for rel := range seen {
		out = append(out, rel)
	}
	sort.Strings(out)
	return out
}

// DetachTurnsFrom clears turn ownership on tracked edits from turns >= fromTurn
// when a conversation rewinds without reverting disk files. The edits remain
// tracked in session /diff and Changes, while future turns starting at fromTurn
// will not collide with or inherit edits from the discarded conversation branch.
func (m *Manager) DetachTurnsFrom(fromTurn int) {
	if m == nil || fromTurn <= 0 {
		return
	}
	m.mu.Lock()
	changed := false
	for i := range m.stack {
		if m.stack[i].Turn >= fromTurn {
			m.stack[i].Turn = 0
			changed = true
		}
	}
	for t := range m.turns {
		if t >= fromTurn {
			delete(m.turns, t)
			delete(m.turnWritten, t)
			changed = true
		}
	}
	if m.currentTurn >= fromTurn {
		m.currentTurn = fromTurn - 1
		changed = true
	}
	var cb func()
	if changed {
		m.rev++
		m.rewriteIndexLocked()
		cb = m.onChange
	}
	m.mu.Unlock()
	m.notifyChange(cb)
}

func normalizeTurnLabel(s string) string {
	fields := strings.Fields(strings.TrimSpace(s))
	if len(fields) == 0 {
		return ""
	}
	joined := strings.Join(fields, " ")
	runes := []rune(joined)
	if len(runes) <= maxTurnLabelRunes {
		return joined
	}
	return string(runes[:maxTurnLabelRunes-1]) + "…"
}

// Preexisting reports whether the session's snapshot index already existed on
// disk before this Manager was constructed (for example when SAGITTARIUS_SESSION_ID
// is reused across processes). Callers closing a temporary session use this to
// avoid discarding a shared /undo index owned by an earlier invocation.
func (m *Manager) Preexisting() bool {
	return m != nil && m.preexisting
}

// IndexPath returns the on-disk session index location (for diagnostics/docs).
func (m *Manager) IndexPath() string {
	if m == nil {
		return ""
	}
	return m.indexPath
}

// Discard removes this session's on-disk snapshot index and clears in-memory
// tracking. Called when a temporary session closes so no snapshot state lingers
// on disk. Missing index files are treated as already discarded.
func (m *Manager) Discard() error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	indexPath := m.indexPath
	m.pending = make(map[string]captured)
	m.stack = nil
	m.firstBefore = make(map[string]string)
	m.firstExisted = make(map[string]bool)
	m.lastAfter = make(map[string]string)
	m.lastExisted = make(map[string]bool)
	m.turns = make(map[int]turnMeta)
	m.turnWritten = make(map[int]bool)
	m.accepts = make(map[string]acceptState)
	m.currentTurn = 0
	m.rev++
	cb := m.onChange
	m.mu.Unlock()

	m.notifyChange(cb)

	if indexPath == "" {
		return nil
	}
	if err := os.Remove(indexPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("snapshot: discard index %q: %w", indexPath, err)
	}
	return nil
}

// RemoveIndex removes the snapshot index file for sessionID under projectKey's
// tmp directory. Used by the temporary-session sweep to clean up after crashed
// processes. Missing files return nil.
func RemoveIndex(projectKey, sessionID string) error {
	projectKey = strings.TrimSpace(projectKey)
	sessionID = strings.TrimSpace(sessionID)
	if projectKey == "" || sessionID == "" {
		return nil
	}
	tmp, err := storage.ProjectTmpDir(projectKey)
	if err != nil {
		return fmt.Errorf("snapshot: resolve tmp dir: %w", err)
	}
	indexPath := filepath.Join(tmp, "snapshots", sanitizeSessionID(sessionID)+".jsonl")
	if err := os.Remove(indexPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("snapshot: remove index %q: %w", indexPath, err)
	}
	return nil
}

// CaptureWrite records the current state of absPath immediately before a
// file-mutating tool executes. Paired with CommitWrite after the write succeeds.
func (m *Manager) CaptureWrite(absPath string) {
	if m == nil {
		return
	}
	if _, ok := m.relPath(absPath); !ok {
		return
	}
	content, existed, skipped := m.readCapped(absPath)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pending[absPath] = captured{content: content, existed: existed, skipped: skipped}
}

// CommitWrite finalizes a change after a successful file-mutating tool call. It
// reads the new bytes, pushes an undo entry tagged with the active turn and
// tool call ID, appends to the on-disk session index, and notifies listeners.
func (m *Manager) CommitWrite(absPath, toolName, callID string) {
	if m == nil {
		return
	}
	rel, ok := m.relPath(absPath)
	if !ok {
		return
	}
	after, afterExisted, afterSkipped := m.readCapped(absPath)

	m.mu.Lock()
	before := m.pending[absPath]
	delete(m.pending, absPath)
	if _, seen := m.firstBefore[rel]; !seen {
		m.firstBefore[rel] = before.content
		m.firstExisted[rel] = before.existed
	}
	m.seq++
	c := change{
		Kind:         recordKindWrite,
		Rel:          rel,
		Tool:         toolName,
		CallID:       callID,
		Turn:         m.currentTurn,
		Before:       before.content,
		After:        after,
		Existed:      before.existed,
		AfterExisted: &afterExisted,
		Skipped:      before.skipped || afterSkipped,
		Seq:          m.seq,
		Time:         time.Now().UTC(),
	}
	m.stack = append(m.stack, c)
	m.lastAfter[rel] = after
	m.lastExisted[rel] = afterExisted
	m.rev++
	// Persist turn metadata lazily on the first write in this turn.
	if m.currentTurn > 0 && !m.turnWritten[m.currentTurn] {
		if tm, ok := m.turns[m.currentTurn]; ok {
			m.appendRecordLocked(indexRecord{
				change: change{Kind: recordKindTurn, Turn: tm.Turn, Time: tm.Time},
				Label:  tm.Label,
			})
			m.turnWritten[m.currentTurn] = true
		}
	}
	// The append stays inside the critical section. Coding subagents commit
	// writes in parallel, and a change record carries whole file bodies, so two
	// concurrent O_APPEND encodes can interleave into one corrupt JSONL line.
	// Holding the lock also closes the window where an append lands between
	// Undo's rewrite, resurrecting a change that was just reverted.
	m.appendRecordLocked(indexRecord{change: c})
	cb := m.onChange
	m.mu.Unlock()

	m.notifyChange(cb)
}

// Diff renders the net unified diff for files changed this session. A non-empty
// pathFilter keeps only files whose relative path contains the filter.
func (m *Manager) Diff(pathFilter string) (string, error) {
	if m == nil {
		return "", nil
	}
	m.mu.Lock()
	rels := make([]string, 0, len(m.firstBefore))
	for rel := range m.firstBefore {
		rels = append(rels, rel)
	}
	type pair struct{ before, after string }
	state := make(map[string]pair, len(rels))
	for _, rel := range rels {
		state[rel] = pair{before: m.firstBefore[rel], after: m.lastAfter[rel]}
	}
	skipped := map[string]bool{}
	for _, c := range m.stack {
		if c.Skipped {
			skipped[c.Rel] = true
		}
	}
	m.mu.Unlock()

	sort.Strings(rels)
	filter := strings.TrimSpace(pathFilter)
	var out strings.Builder
	for _, rel := range rels {
		if filter != "" && !strings.Contains(rel, filter) {
			continue
		}
		st := state[rel]
		if skipped[rel] {
			fmt.Fprintf(&out, "--- a/%s\n+++ b/%s\n@@ file too large to snapshot; diff unavailable @@\n", rel, rel)
			continue
		}
		d := UnifiedDiff(st.before, st.after, rel)
		if d == "" {
			continue
		}
		out.WriteString(d)
	}
	return out.String(), nil
}

// Baseline is a file's state before this session first wrote it.
type Baseline struct {
	// Content is the file's bytes before the first write ("" for a file the
	// session created).
	Content string
	// Tracked is false when the session never wrote the file.
	Tracked bool
	// Captured is false when the file was too large to snapshot, so Content
	// is unknown.
	Captured bool
}

// SessionBaseline returns rel's pre-session state. Post-write checks diff it
// against the file on disk to separate findings the session's edits caused
// from ones that were already in the file.
func (m *Manager) SessionBaseline(rel string) Baseline {
	if m == nil {
		return Baseline{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	before, tracked := m.firstBefore[rel]
	if !tracked {
		return Baseline{}
	}
	for _, c := range m.stack {
		if c.Rel == rel && c.Skipped {
			return Baseline{Tracked: true}
		}
	}
	return Baseline{Content: before, Tracked: true, Captured: true}
}

// ChangedFiles returns the sorted relative paths with a net change this session.
func (m *Manager) ChangedFiles() []string {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var rels []string
	for rel, before := range m.firstBefore {
		if m.lastAfter[rel] != before || m.lastExisted[rel] != m.firstExisted[rel] {
			rels = append(rels, rel)
		}
	}
	sort.Strings(rels)
	return rels
}

// Undo reverts the last n recorded changes (LIFO), restoring each file's prior
// bytes (or removing files that did not exist before). It refuses to clobber a
// file whose on-disk bytes no longer match the agent's write; use
// UndoWithOptions with Force: true to override.
func (m *Manager) Undo(n int) ([]string, error) {
	return m.UndoWithOptions(n, UndoOptions{})
}

// TurnChangeCountFrom returns the number of distinct workspace files that have
// recorded agent writes in turns >= fromTurn. Nil-safe.
func (m *Manager) TurnChangeCountFrom(fromTurn int) int {
	if m == nil || fromTurn <= 0 {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	seen := make(map[string]struct{})
	for _, c := range m.stack {
		if c.Turn >= fromTurn && c.Rel != "" {
			seen[c.Rel] = struct{}{}
		}
	}
	return len(seen)
}

// TurnFileCounts returns a map of 1-based turn ordinal -> distinct file count
// for all turns currently tracked on the undo stack. Nil-safe.
func (m *Manager) TurnFileCounts() map[int]int {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	perTurn := make(map[int]map[string]struct{})
	for _, c := range m.stack {
		if c.Turn <= 0 || c.Rel == "" {
			continue
		}
		if perTurn[c.Turn] == nil {
			perTurn[c.Turn] = make(map[string]struct{})
		}
		perTurn[c.Turn][c.Rel] = struct{}{}
	}
	out := make(map[int]int, len(perTurn))
	for t, files := range perTurn {
		out[t] = len(files)
	}
	return out
}

// UndoFromTurnBestEffort attempts to revert all recorded agent writes from
// turns >= fromTurn in LIFO order. Files modified externally since the agent
// wrote them (or skipped as oversized) are left untouched on disk and reported
// in warnings instead of aborting the rest of the rewind.
func (m *Manager) UndoFromTurnBestEffort(fromTurn int) (reverted []string, warnings []string, err error) {
	if m == nil {
		return nil, nil, ErrDisabled
	}
	if fromTurn <= 0 {
		return nil, nil, nil
	}

	m.mu.Lock()
	// First identify every file with a write in turns >= fromTurn so legacy
	// kind="reject" records (which had Turn == 0) for those files unwind
	// alongside their underlying writes instead of staying orphaned on keep.
	targetFiles := make(map[string]struct{})
	for _, c := range m.stack {
		if c.Turn >= fromTurn && c.Rel != "" {
			targetFiles[c.Rel] = struct{}{}
		}
	}
	keep := make([]change, 0, len(m.stack))
	var target []change
	for _, c := range m.stack {
		if c.Turn >= fromTurn {
			target = append(target, c)
			continue
		}
		if c.Kind == recordKindReject && c.Turn == 0 {
			if _, ok := targetFiles[c.Rel]; ok {
				target = append(target, c)
				continue
			}
		}
		keep = append(keep, c)
	}
	if len(target) == 0 {
		m.mu.Unlock()
		return nil, nil, nil
	}
	// Reverse target to LIFO order so multi-edit sequences unwind cleanly.
	for i, j := 0, len(target)-1; i < j; i, j = i+1, j-1 {
		target[i], target[j] = target[j], target[i]
	}
	m.stack = keep
	m.mu.Unlock()

	conflicted := make(map[string]bool)
	revertedSet := make(map[string]bool)
	touched := make(map[string]bool)
	var keptOnConflict []change

	for _, c := range target {
		touched[c.Rel] = true
		if conflicted[c.Rel] {
			keptOnConflict = append(keptOnConflict, c)
			continue
		}
		if c.Skipped {
			conflicted[c.Rel] = true
			keptOnConflict = append(keptOnConflict, c)
			warnings = append(warnings, fmt.Sprintf("%s: skipped (%v)", c.Rel, ErrTooLarge))
			continue
		}
		if rErr := m.restore(c, false); rErr != nil {
			conflicted[c.Rel] = true
			keptOnConflict = append(keptOnConflict, c)
			warnings = append(warnings, fmt.Sprintf("%s: kept current file (%v)", c.Rel, rErr))
			continue
		}
		if !revertedSet[c.Rel] {
			revertedSet[c.Rel] = true
			reverted = append(reverted, c.Rel)
		}
	}

	m.mu.Lock()
	// Re-attach conflicted changes and restore chronological Seq order so
	// interleaved edits/rejects never invert m.stack.
	for i := len(keptOnConflict) - 1; i >= 0; i-- {
		m.stack = append(m.stack, keptOnConflict[i])
	}
	if len(keptOnConflict) > 0 {
		sort.SliceStable(m.stack, func(i, j int) bool {
			return m.stack[i].Seq < m.stack[j].Seq
		})
	}
	for t := range m.turns {
		if t >= fromTurn {
			delete(m.turns, t)
			delete(m.turnWritten, t)
		}
	}
	if m.currentTurn >= fromTurn {
		m.currentTurn = fromTurn - 1
	}
	for rel := range touched {
		if !conflicted[rel] {
			delete(m.accepts, rel)
		}
		m.recomputeTrackingLocked(rel)
	}
	var cb func()
	if len(reverted) > 0 || len(target) > len(keptOnConflict) {
		m.rev++
		m.rewriteIndexLocked()
		cb = m.onChange
	}
	m.mu.Unlock()

	m.notifyChange(cb)
	return reverted, warnings, nil
}

// UndoWithOptions reverts the last n recorded changes (LIFO) with explicit
// conflict-handling options. All entries in the batch are pre-flighted before
// any disk write, and partial write failures roll back already-written files
// without dropping or scrambling m.stack.
func (m *Manager) UndoWithOptions(n int, opts UndoOptions) ([]string, error) {
	if m == nil {
		return nil, ErrDisabled
	}
	if n <= 0 {
		n = 1
	}
	// Phase 1: snapshot the top n entries without popping m.stack yet.
	m.mu.Lock()
	if len(m.stack) == 0 {
		m.mu.Unlock()
		return nil, fmt.Errorf("nothing to undo")
	}
	count := min(n, len(m.stack))
	batch := make([]change, count)
	for i := 0; i < count; i++ {
		batch[i] = m.stack[len(m.stack)-1-i]
	}
	m.mu.Unlock()

	return m.finishUndoBatch(batch, opts.Force)
}

// finishUndoBatch pre-flights a LIFO batch off-lock, restores files with
// rollback on partial write failure, and only pops m.stack / rewrites the
// on-disk index once every file in the batch has been restored.
func (m *Manager) finishUndoBatch(batch []change, force bool) ([]string, error) {
	// Phase 2 (off-lock): pre-flight every entry before mutating disk so
	// Skipped (oversized) or externally modified files never leave a partial
	// revert or drop entries from m.stack.
	seenVerify := make(map[string]struct{}, len(batch))
	for _, c := range batch {
		if c.Skipped {
			return nil, fmt.Errorf("could not revert: %s (%w)", c.Rel, ErrTooLarge)
		}
		if force {
			continue
		}
		if _, dup := seenVerify[c.Rel]; dup {
			continue
		}
		seenVerify[c.Rel] = struct{}{}
		abs := joinRootRel(m.root, c.Rel)
		if err := m.verifyUnmodifiedSinceWrite(abs, c); err != nil {
			return nil, fmt.Errorf("could not revert: %s (%w)", c.Rel, err)
		}
	}

	// Phase 3 (off-lock): apply restores in LIFO order; roll back prior writes
	// if any file fails mid-batch.
	var applied []change
	restored := make([]string, 0, len(batch))
	for _, c := range batch {
		if err := m.restore(c, true); err != nil {
			for i := len(applied) - 1; i >= 0; i-- {
				prev := applied[i]
				prevAbs := joinRootRel(m.root, prev.Rel)
				_ = m.writeOrRemove(prevAbs, prev.After, changeAfterExisted(prev))
			}
			return nil, fmt.Errorf("could not revert: %s (%w)", c.Rel, err)
		}
		applied = append(applied, c)
		restored = append(restored, c.Rel)
	}

	// Phase 4: remove the exact applied batch from m.stack by Seq, update
	// tracking and accept invalidations, and persist the rewritten index.
	m.mu.Lock()
	toRemove := make(map[int]struct{}, len(batch))
	for _, c := range batch {
		toRemove[c.Seq] = struct{}{}
	}
	kept := m.stack[:0]
	for _, c := range m.stack {
		if _, drop := toRemove[c.Seq]; !drop {
			kept = append(kept, c)
		}
	}
	m.stack = kept
	for _, c := range batch {
		if acc, ok := m.accepts[c.Rel]; ok && c.Seq <= acc.upto {
			delete(m.accepts, c.Rel)
		}
		m.recomputeTrackingLocked(c.Rel)
	}
	var cb func()
	if len(restored) > 0 {
		m.rev++
		m.rewriteIndexLocked()
		cb = m.onChange
	}
	m.mu.Unlock()

	m.notifyChange(cb)
	return restored, nil
}

// rewriteIndexLocked atomically rewrites the on-disk index from the current
// turns, undo stack, and surviving accept records so it reflects post-undo
// state cleanly. Best-effort: a write failure leaves in-memory state
// authoritative for this process. Caller holds m.mu.
func (m *Manager) rewriteIndexLocked() {
	dir := filepath.Dir(m.indexPath)
	tmp, err := os.CreateTemp(dir, ".sag-snap-idx-*.tmp")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return
	}
	enc := json.NewEncoder(tmp)

	turnIDs := make([]int, 0, len(m.turns))
	for t := range m.turns {
		turnIDs = append(turnIDs, t)
	}
	sort.Ints(turnIDs)
	for _, t := range turnIDs {
		tm := m.turns[t]
		if err := enc.Encode(indexRecord{
			change: change{Kind: recordKindTurn, Turn: tm.Turn, Time: tm.Time},
			Label:  tm.Label,
		}); err != nil {
			_ = tmp.Close()
			return
		}
	}

	for _, c := range m.stack {
		if err := enc.Encode(indexRecord{change: c}); err != nil {
			_ = tmp.Close()
			return
		}
	}

	acceptRels := make([]string, 0, len(m.accepts))
	for rel := range m.accepts {
		acceptRels = append(acceptRels, rel)
	}
	sort.Strings(acceptRels)
	for _, rel := range acceptRels {
		acc := m.accepts[rel]
		if err := enc.Encode(indexRecord{
			change: change{Kind: recordKindAccept, Rel: rel, Existed: acc.existed, Time: acc.time},
			Base:   acc.base,
			Upto:   acc.upto,
		}); err != nil {
			_ = tmp.Close()
			return
		}
	}

	if err := tmp.Close(); err != nil {
		return
	}
	if err := os.Rename(tmpName, m.indexPath); err != nil {
		return
	}
	cleanup = false
}

// restore writes a change's prior content back to disk, or removes the file
// when it did not exist before the change. Unless force is true, restore first
// verifies the file on disk still matches c.After so user edits made after the
// agent's write are never silently overwritten.
func (m *Manager) restore(c change, force bool) error {
	abs := joinRootRel(m.root, c.Rel)
	if !force {
		if err := m.verifyUnmodifiedSinceWrite(abs, c); err != nil {
			return err
		}
	}
	if !c.Existed {
		if err := m.fs.Remove(abs); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := m.fs.MkdirAll(dirForRoot(m.root, abs), 0o755); err != nil {
		return err
	}
	return m.fs.WriteFile(abs, []byte(c.Before), 0o644)
}

func (m *Manager) verifyUnmodifiedSinceWrite(abs string, c change) error {
	expectExisted := changeAfterExisted(c)
	info, err := m.fs.Stat(abs)
	if !expectExisted {
		if err == nil {
			return fmt.Errorf("%w: file was recreated externally (use /undo --force to overwrite)", ErrExternalModification)
		}
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if !c.Existed {
				// Agent created the file and the user already deleted it: the
				// post-undo state ("does not exist") is already satisfied.
				return nil
			}
			return fmt.Errorf("%w: file was deleted externally (use /undo --force to restore)", ErrExternalModification)
		}
		return err
	}
	if info.IsDir() {
		return fmt.Errorf("%w: path is now a directory", ErrExternalModification)
	}
	if info.Size() != int64(len(c.After)) && (!c.Existed || info.Size() != int64(len(c.Before))) {
		return fmt.Errorf("%w: use /undo --force to overwrite", ErrExternalModification)
	}
	cur, err := m.fs.ReadFile(abs)
	if err != nil {
		return err
	}
	if string(cur) != c.After && (!c.Existed || string(cur) != c.Before) {
		return fmt.Errorf("%w: use /undo --force to overwrite", ErrExternalModification)
	}
	return nil
}

// recomputeTrackingLocked refreshes the per-file diff state after an undo: it
// points lastAfter/lastExisted at the now-topmost change for rel, or clears
// tracking when no change for rel remains on the stack. Caller holds m.mu.
func (m *Manager) recomputeTrackingLocked(rel string) {
	for i := len(m.stack) - 1; i >= 0; i-- {
		if m.stack[i].Rel == rel {
			m.lastAfter[rel] = m.stack[i].After
			m.lastExisted[rel] = changeAfterExisted(m.stack[i])
			return
		}
	}
	delete(m.firstBefore, rel)
	delete(m.firstExisted, rel)
	delete(m.lastAfter, rel)
	delete(m.lastExisted, rel)
	delete(m.accepts, rel)
}

// readCapped reads absPath, reporting whether it existed and whether it was
// skipped for exceeding the size cap. Skipped/missing files yield "".
func (m *Manager) readCapped(absPath string) (content string, existed bool, skipped bool) {
	info, err := m.fs.Stat(absPath)
	if err != nil {
		return "", false, false
	}
	if info.IsDir() {
		return "", true, true
	}
	if info.Size() > int64(m.maxFileBytes) {
		return "", true, true
	}
	data, err := m.fs.ReadFile(absPath)
	if err != nil {
		return "", true, false
	}
	return string(data), true, false
}

func (m *Manager) relPath(absPath string) (string, bool) {
	if rel, ok := relUnder(m.root, absPath); ok {
		return rel, true
	}
	if m.spelledRoot != m.root {
		return relUnder(m.spelledRoot, absPath)
	}
	return "", false
}

func joinRootRel(root, rel string) string {
	if strings.HasPrefix(root, "/") {
		return path.Join(root, filepath.ToSlash(rel))
	}
	return filepath.Join(root, filepath.FromSlash(rel))
}

func dirForRoot(root, abs string) string {
	if strings.HasPrefix(root, "/") {
		return path.Dir(abs)
	}
	return filepath.Dir(abs)
}

func relUnder(root, absPath string) (string, bool) {
	if strings.HasPrefix(root, "/") && strings.HasPrefix(absPath, "/") {
		cleanRoot := path.Clean(root)
		cleanAbs := path.Clean(absPath)
		if cleanAbs == cleanRoot {
			return ".", true
		}
		prefix := cleanRoot
		if !strings.HasSuffix(prefix, "/") {
			prefix += "/"
		}
		if !strings.HasPrefix(cleanAbs, prefix) {
			return "", false
		}
		return strings.TrimPrefix(cleanAbs, prefix), true
	}
	rel, err := filepath.Rel(root, absPath)
	if err != nil {
		return "", false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// appendRecordLocked appends one JSONL record to the session index. A write
// failure is non-fatal (in-memory state remains authoritative for this process).
// Caller holds m.mu.
func (m *Manager) appendRecordLocked(rec indexRecord) {
	f, err := os.OpenFile(m.indexPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	enc := json.NewEncoder(f)
	_ = enc.Encode(rec)
}

// canonicalRootWithFS resolves projectRoot to an absolute, symlink-evaluated
// path, matching tools.NewWorkspace.
func canonicalRootWithFS(projectRoot string, fsys FileSystem) (string, error) {
	if fsys != nil {
		if resolver, ok := fsys.(interface{ EvalSymlinks(string) (string, error) }); ok {
			p := strings.TrimSpace(projectRoot)
			if p == "" {
				return "", errors.New("snapshot: project root: project path is required")
			}
			if !filepath.IsAbs(p) {
				return "", fmt.Errorf("snapshot: project root: project path %q must be an absolute path", p)
			}
			clean := filepath.Clean(p)
			resolved, err := resolver.EvalSymlinks(clean)
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return clean, nil
				}
				return "", fmt.Errorf("snapshot: project root: %w", err)
			}
			return resolved, nil
		}
	}
	root, err := storage.CanonicalRoot(projectRoot)
	if err != nil {
		return "", fmt.Errorf("snapshot: project root: %w", err)
	}
	return root, nil
}

func sanitizeSessionID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return "session"
	}
	replacer := strings.NewReplacer(string(os.PathSeparator), "-", "/", "-", "\\", "-", " ", "-")
	return replacer.Replace(id)
}
