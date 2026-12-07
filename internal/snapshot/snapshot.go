// Package snapshot records the file mutations Sagittarius performs during a
// session so the user can review them (/diff) and revert them (/undo).
//
// Rather than a shadow git repository (the OpenCode/fork approach, which has
// well-documented data-loss failure modes around silent `git add` failures and
// multi-gigabyte full-body diffs), Sagittarius captures the before/after
// content of each write_file directly. This is dependency-free, works in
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
	return os.WriteFile(path, data, perm)
}
func (osFS) Remove(path string) error                     { return os.Remove(path) }
func (osFS) Stat(path string) (fs.FileInfo, error)        { return os.Stat(path) }
func (osFS) MkdirAll(path string, perm fs.FileMode) error { return os.MkdirAll(path, perm) }

// Options configures a Manager.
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

// ErrExternalModification reports that a file on disk differs from the bytes
// recorded by CommitWrite (edited, deleted, or replaced externally after the
// agent wrote it), so Undo refuses to clobber user changes unless Force is set.
var ErrExternalModification = errors.New("modified since agent wrote it")

// UndoOptions configures Manager.UndoWithOptions.
type UndoOptions struct {
	// Force bypasses the post-write content check and overwrites external edits
	// or recreates externally deleted files with the pre-agent snapshot.
	Force bool
}

// change records one write_file mutation.
type change struct {
	Rel          string    `json:"path"`
	Tool         string    `json:"tool"`
	Before       string    `json:"before"`
	After        string    `json:"after"`
	Existed      bool      `json:"existed"`
	AfterExisted *bool     `json:"afterExisted,omitempty"`
	Skipped      bool      `json:"skipped,omitempty"`
	Seq          int       `json:"seq"`
	Time         time.Time `json:"time"`
}

// Manager tracks per-session file changes.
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

	firstBefore  map[string]string // rel -> content before the first write
	firstExisted map[string]bool   // rel -> existed before the first write
	lastAfter    map[string]string // rel -> content after the latest write
	seq          int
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
	max := opts.MaxFileBytes
	if max <= 0 {
		max = config.DefaultSnapshotMaxFileBytes
	}
	fsys := opts.FileSystem
	if fsys == nil {
		fsys = osFS{}
	}
	m := &Manager{
		root:         root,
		spelledRoot:  filepath.Clean(strings.TrimSpace(projectRoot)),
		indexPath:    filepath.Join(snapDir, sanitizeSessionID(sessionID)+".jsonl"),
		maxFileBytes: max,
		fs:           fsys,
		pending:      make(map[string]captured),
		firstBefore:  make(map[string]string),
		firstExisted: make(map[string]bool),
		lastAfter:    make(map[string]string),
	}
	// Replay any existing index for this session id so /diff and /undo work
	// across separate processes (e.g. a headless write followed by a separate
	// `--slash /diff` or `--slash /undo` invocation, or a resumed session) when
	// the same session id is reused via SAGITTARIUS_SESSION_ID.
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
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var c change
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			continue
		}
		if _, seen := m.firstBefore[c.Rel]; !seen {
			m.firstBefore[c.Rel] = c.Before
			m.firstExisted[c.Rel] = c.Existed
		}
		m.lastAfter[c.Rel] = c.After
		m.stack = append(m.stack, c)
		if c.Seq > m.seq {
			m.seq = c.Seq
		}
	}
}

// Enabled reports whether snapshotting is active. A nil Manager is disabled.
func (m *Manager) Enabled() bool { return m != nil }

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
	m.mu.Unlock()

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
// write_file execution. Paired with CommitWrite after the write succeeds.
func (m *Manager) CaptureWrite(absPath string) {
	if m == nil {
		return
	}
	rel, ok := m.relPath(absPath)
	if !ok {
		return
	}
	content, existed, skipped := m.readCapped(absPath)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pending[absPath] = captured{content: content, existed: existed, skipped: skipped}
	if _, seen := m.firstBefore[rel]; !seen {
		m.firstBefore[rel] = content
		m.firstExisted[rel] = existed
	}
}

// CommitWrite finalizes a change after a successful write_file. It reads the new
// bytes, pushes an undo entry, and appends to the on-disk session index.
func (m *Manager) CommitWrite(absPath, toolName string) {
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
	m.seq++
	c := change{
		Rel:          rel,
		Tool:         toolName,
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
	// The append stays inside the critical section. Coding subagents commit
	// writes in parallel, and a change record carries whole file bodies, so two
	// concurrent O_APPEND encodes can interleave into one corrupt JSONL line.
	// Holding the lock also closes the window where an append lands between
	// Undo's truncate and its rewrite, resurrecting a change that was just
	// reverted.
	m.appendIndexLocked(c)
	m.mu.Unlock()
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
		if m.lastAfter[rel] != before {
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

// UndoWithOptions reverts the last n recorded changes (LIFO) with explicit
// conflict-handling options. Oversized (metadata-only) changes cannot be
// reverted and are reported as an error while still restoring the rest.
func (m *Manager) UndoWithOptions(n int, opts UndoOptions) ([]string, error) {
	if m == nil {
		return nil, fmt.Errorf("snapshots are disabled")
	}
	if n <= 0 {
		n = 1
	}
	// Phase 1: take a consistent batch off the top of the stack under the lock.
	m.mu.Lock()
	if len(m.stack) == 0 {
		m.mu.Unlock()
		return nil, fmt.Errorf("nothing to undo")
	}
	batch := m.popUndoBatchLocked(n)
	m.mu.Unlock()

	// Phase 2: restore files off-lock so concurrent CaptureWrite/CommitWrite are
	// not blocked behind filesystem I/O. A restore failure stops the LIFO walk:
	// the failed entry and every older entry still in the batch must go back on
	// the stack untouched so a later /undo can retry them in order.
	var restored []string
	var failures []string
	var pushBack []change
	for i, c := range batch {
		if c.Skipped {
			failures = append(failures, c.Rel+" (too large to snapshot)")
			continue
		}
		if err := m.restore(c, opts.Force); err != nil {
			failures = append(failures, fmt.Sprintf("%s (%v)", c.Rel, err))
			pushBack = batch[i:]
			break
		}
		restored = append(restored, c.Rel)
	}
	processed := batch[:len(batch)-len(pushBack)]

	// Phase 3: re-lock to re-attach un-restored entries, refresh per-file diff
	// tracking for everything we removed, and persist the trimmed stack.
	m.mu.Lock()
	for i := len(pushBack) - 1; i >= 0; i-- {
		m.stack = append(m.stack, pushBack[i])
	}
	for _, c := range processed {
		m.recomputeTracking(c.Rel)
	}
	if len(restored) > 0 {
		// Persist the trimmed stack so a later process (same session id) replays
		// the post-undo state rather than re-applying reverted changes.
		m.rewriteIndexLocked()
	}
	m.mu.Unlock()

	if len(failures) > 0 {
		return restored, fmt.Errorf("could not revert: %s", strings.Join(failures, "; "))
	}
	return restored, nil
}

// popUndoBatchLocked removes up to n entries from the top of the undo stack and
// returns them in LIFO (top-first) order so the caller can restore them off the
// lock. Caller holds m.mu.
func (m *Manager) popUndoBatchLocked(n int) []change {
	if n > len(m.stack) {
		n = len(m.stack)
	}
	batch := make([]change, n)
	for i := 0; i < n; i++ {
		batch[i] = m.stack[len(m.stack)-1-i]
	}
	m.stack = m.stack[:len(m.stack)-n]
	return batch
}

// rewriteIndexLocked rewrites the on-disk index from the current undo stack so
// it reflects post-undo state. Best-effort: a write failure leaves the in-memory
// state authoritative for this process. Caller holds m.mu.
func (m *Manager) rewriteIndexLocked() {
	f, err := os.OpenFile(m.indexPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	enc := json.NewEncoder(f)
	for _, c := range m.stack {
		_ = enc.Encode(c)
	}
}

// restore writes a change's prior content back to disk, or removes the file
// when it did not exist before the change. Unless force is true, restore first
// verifies the file on disk still matches c.After so user edits made after the
// agent's write are never silently overwritten.
func (m *Manager) restore(c change, force bool) error {
	abs := filepath.Join(m.root, filepath.FromSlash(c.Rel))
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
	if err := m.fs.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return err
	}
	return m.fs.WriteFile(abs, []byte(c.Before), 0o644)
}

func (m *Manager) verifyUnmodifiedSinceWrite(abs string, c change) error {
	expectExisted := c.AfterExisted == nil || *c.AfterExisted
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

// recomputeTracking refreshes the per-file diff state after an undo: it points
// lastAfter at the now-topmost change for rel, or clears tracking when no
// change for rel remains on the stack. Caller holds m.mu.
func (m *Manager) recomputeTracking(rel string) {
	for i := len(m.stack) - 1; i >= 0; i-- {
		if m.stack[i].Rel == rel {
			m.lastAfter[rel] = m.stack[i].After
			return
		}
	}
	delete(m.firstBefore, rel)
	delete(m.firstExisted, rel)
	delete(m.lastAfter, rel)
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

func relUnder(root, absPath string) (string, bool) {
	rel, err := filepath.Rel(root, absPath)
	if err != nil {
		return "", false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// appendIndexLocked appends one change record to the session JSONL index. A
// write failure is non-fatal (the in-memory stack still powers /diff and /undo)
// but is surfaced on stderr-style logging by the caller chain; here we silently
// best-effort to avoid coupling to a logger. Caller holds m.mu.
func (m *Manager) appendIndexLocked(c change) {
	f, err := os.OpenFile(m.indexPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	enc := json.NewEncoder(f)
	_ = enc.Encode(c)
}

// canonicalRoot resolves projectRoot to an absolute, symlink-evaluated path,
// matching tools.NewWorkspace. The scheduler captures write targets via
// Workspace.ResolvePath (which returns EvalSymlinks'd paths), so the snapshot
// root must be canonicalized the same way or relPath rejects every capture when
// the working directory is reached through a symlink.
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
