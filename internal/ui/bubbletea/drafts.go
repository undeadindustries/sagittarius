package bubbletea

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/storage"
)

const (
	tuiDraftVersion  = 1
	tuiDraftsSubdir  = "tui-drafts"
	tuiDraftDirPerm  = 0o700
	tuiDraftFilePerm = 0o600
	tuiDraftMaxBytes = 4 << 20 // 4 MiB serialized draft limit
	tuiDraftTTL      = 7 * 24 * time.Hour
	tuiDraftDebounce = 1 * time.Second
	tuiDraftMaxWait  = 5 * time.Second

	tuiDraftRestoredNotice = "Restored unsaved prompt draft"
)

// tuiDraftRecord is the on-disk JSON schema for a persisted TUI composer draft.
// Each workspace maps to one file named <sha256hex(cleanWorkDir)>.json under
// <configDir>/tui-drafts/.
type tuiDraftRecord struct {
	V       int               `json:"v"`
	WorkDir string            `json:"workDir"`
	Text    string            `json:"text"`
	Pastes  map[string]string `json:"pastes,omitempty"`
	Queue   []string          `json:"queue,omitempty"`
	SavedAt string            `json:"savedAt"` // RFC 3339
}

type draftTickMsg struct {
	gen uint64
}

type draftSavedMsg struct {
	gen uint64
	err error
}

// tuiDraftIO serializes asynchronous draft disk operations and tracks the
// latest draft generation so stale save/delete commands drop themselves before
// touching disk. Held by pointer on model so Bubble Tea copies share the same
// mutex and generation counter.
type tuiDraftIO struct {
	mu        sync.Mutex
	latestGen atomic.Uint64
}

// resolveTUIDraftDir returns <configDir>/tui-drafts using the standard
// Sagittarius home resolution ($SAGITTARIUS_HOME/.sagittarius or ~/.sagittarius).
func resolveTUIDraftDir() (string, error) {
	base, err := config.ResolveSagittariusDir()
	if err != nil {
		return "", fmt.Errorf("tui draft: resolve config dir: %w", err)
	}
	return filepath.Join(base, tuiDraftsSubdir), nil
}

// normalizeTUIDraftKey canonicalizes a workspace key for draft lookup while
// preserving remote "ssh://<host><root>" keys verbatim (filepath.Clean would
// collapse "ssh://" into "ssh:/").
func normalizeTUIDraftKey(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, storage.SSHWorkspaceScheme) {
		return trimmed
	}
	return filepath.Clean(trimmed)
}

// tuiDraftPath returns the deterministic file path for wsKey inside dir.
func tuiDraftPath(dir, wsKey string) string {
	sum := sha256.Sum256([]byte(wsKey))
	return filepath.Join(dir, fmt.Sprintf("%x.json", sum))
}

// saveTUIDraft durably persists rec for workDir under dir using an atomic
// temp-file write + fsync + rename with 0700/0600 permissions. It rejects
// serialized payloads exceeding tuiDraftMaxBytes and lazily sweeps expired
// drafts in dir.
func saveTUIDraft(dir, workDir string, rec tuiDraftRecord) error {
	if strings.TrimSpace(dir) == "" {
		return errors.New("tui draft: draft directory is required")
	}
	cleanWorkDir := normalizeTUIDraftKey(workDir)
	if cleanWorkDir == "" {
		return errors.New("tui draft: workDir is required")
	}

	now := time.Now().UTC()
	rec.V = tuiDraftVersion
	rec.WorkDir = cleanWorkDir
	if rec.SavedAt == "" {
		rec.SavedAt = now.Format(time.RFC3339)
	} else if parsed, err := time.Parse(time.RFC3339, rec.SavedAt); err == nil {
		now = parsed
	}

	data, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("tui draft: marshal record: %w", err)
	}
	if len(data) > tuiDraftMaxBytes {
		return fmt.Errorf("tui draft: serialized draft exceeds %d byte limit (%d bytes)", tuiDraftMaxBytes, len(data))
	}

	if err := os.MkdirAll(dir, tuiDraftDirPerm); err != nil {
		return fmt.Errorf("tui draft: create draft dir: %w", err)
	}
	if err := os.Chmod(dir, tuiDraftDirPerm); err != nil {
		return fmt.Errorf("tui draft: chmod draft dir: %w", err)
	}

	tmp, err := os.CreateTemp(dir, ".draft-*.tmp")
	if err != nil {
		return fmt.Errorf("tui draft: create temp file: %w", err)
	}
	tmpName := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			// Best-effort cleanup of temp file on error path.
			_ = os.Remove(tmpName)
		}
	}()

	if err := tmp.Chmod(tuiDraftFilePerm); err != nil {
		_ = tmp.Close() // best-effort close before returning chmod error
		return fmt.Errorf("tui draft: chmod temp file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close() // best-effort close before returning write error
		return fmt.Errorf("tui draft: write temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close() // best-effort close before returning sync error
		return fmt.Errorf("tui draft: sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("tui draft: close temp file: %w", err)
	}

	target := tuiDraftPath(dir, cleanWorkDir)
	if err := os.Rename(tmpName, target); err != nil {
		return fmt.Errorf("tui draft: rename temp file: %w", err)
	}
	cleanupTmp = false
	syncDirBestEffort(dir)

	sweepExpiredTUIDrafts(dir, now)
	return nil
}

// loadTUIDraft reads and validates the persisted draft for workDir from dir.
// It returns (nil, nil) when no draft exists or the draft has expired past
// tuiDraftTTL, and returns an error if the file is oversized, corrupt, or has
// a mismatched WorkDir.
func loadTUIDraft(dir, workDir string, now time.Time) (*tuiDraftRecord, error) {
	if strings.TrimSpace(dir) == "" || strings.TrimSpace(workDir) == "" {
		return nil, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	sweepExpiredTUIDrafts(dir, now)

	cleanWorkDir := normalizeTUIDraftKey(workDir)
	target := tuiDraftPath(dir, cleanWorkDir)

	f, err := os.Open(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("tui draft: open draft: %w", err)
	}
	defer func() {
		// Read-only file handle; close error is non-actionable.
		_ = f.Close()
	}()

	data, err := io.ReadAll(io.LimitReader(f, tuiDraftMaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("tui draft: read draft: %w", err)
	}
	if len(data) > tuiDraftMaxBytes {
		return nil, fmt.Errorf("tui draft: draft file exceeds %d byte limit", tuiDraftMaxBytes)
	}

	var rec tuiDraftRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, fmt.Errorf("tui draft: decode draft: %w", err)
	}
	if rec.V != tuiDraftVersion {
		return nil, fmt.Errorf("tui draft: unsupported version %d", rec.V)
	}
	if rec.WorkDir != cleanWorkDir {
		return nil, fmt.Errorf("tui draft: workDir mismatch (got %q, want %q)", rec.WorkDir, cleanWorkDir)
	}
	savedAt, err := time.Parse(time.RFC3339, rec.SavedAt)
	if err != nil {
		return nil, fmt.Errorf("tui draft: invalid savedAt timestamp: %w", err)
	}
	if now.Sub(savedAt) > tuiDraftTTL {
		// Best-effort removal of expired draft.
		_ = os.Remove(target)
		return nil, nil
	}
	return &rec, nil
}

// deleteTUIDraft removes the persisted draft for workDir under dir. Missing
// files are ignored so deleteTUIDraft is idempotent.
func deleteTUIDraft(dir, workDir string) error {
	if strings.TrimSpace(dir) == "" || strings.TrimSpace(workDir) == "" {
		return nil
	}
	target := tuiDraftPath(dir, normalizeTUIDraftKey(workDir))
	if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("tui draft: delete draft: %w", err)
	}
	return nil
}

// sweepExpiredTUIDrafts removes *.json draft files in dir whose SavedAt
// timestamp (or file ModTime if unreadable) is older than tuiDraftTTL relative
// to now. Temp files and active drafts are left untouched.
func sweepExpiredTUIDrafts(dir string, now time.Time) {
	if strings.TrimSpace(dir) == "" {
		return
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if isTUIDraftExpired(path, entry, now) {
			// Best-effort sweep; ignore races with concurrent deletes.
			_ = os.Remove(path)
		}
	}
}

func isTUIDraftExpired(path string, entry os.DirEntry, now time.Time) bool {
	f, err := os.Open(path)
	if err == nil {
		data, readErr := io.ReadAll(io.LimitReader(f, tuiDraftMaxBytes+1))
		_ = f.Close() // read-only descriptor
		if readErr == nil && len(data) <= tuiDraftMaxBytes {
			var meta struct {
				SavedAt string `json:"savedAt"`
			}
			if json.Unmarshal(data, &meta) == nil && meta.SavedAt != "" {
				if savedAt, parseErr := time.Parse(time.RFC3339, meta.SavedAt); parseErr == nil {
					return now.Sub(savedAt) > tuiDraftTTL
				}
			}
		}
	}
	info, err := entry.Info()
	if err != nil {
		return false
	}
	return now.Sub(info.ModTime()) > tuiDraftTTL
}

// syncDirBestEffort flushes directory metadata after an atomic rename,
// gracefully ignoring platforms and filesystems that reject directory fsync.
func syncDirBestEffort(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	defer func() {
		// Read-only directory descriptor; close error is non-actionable.
		_ = d.Close()
	}()
	if err := d.Sync(); err != nil {
		if errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOSYS) ||
			errors.Is(err, syscall.EBADF) || errors.Is(err, errors.ErrUnsupported) {
			return
		}
	}
}

// restoreDraft hydrates the composer input and collapsed paste store from rec,
// folding any persisted queued follow-ups into the visible composer input
// rather than re-arming m.queue so restored prompts are never submitted behind
// the user's back on a later turn.
func (m *model) restoreDraft(rec *tuiDraftRecord) {
	if rec == nil || (rec.Text == "" && len(rec.Queue) == 0) {
		return
	}
	parts := make([]string, 0, len(rec.Queue)+1)
	for _, q := range rec.Queue {
		if strings.TrimSpace(q) != "" {
			parts = append(parts, q)
		}
	}
	if rec.Text != "" {
		parts = append(parts, rec.Text)
	}
	if len(parts) == 0 {
		return
	}
	m.input.SetValue(strings.Join(parts, "\n\n"))
	m.input.CursorEnd()
	m.pastes = newPasteStore()
	for k, v := range rec.Pastes {
		m.pastes.content[k] = v
	}
	m.queue = nil
	m.syncInputLayout()
	m.draftNotice = tuiDraftRestoredNotice
	m.recordDraftBaseline()
}

// draftWorkspaceKey returns the canonical persistence key for the session's
// workspace, incorporating HostID so remote workspaces never collide with a
// local directory of the same path.
func (m *model) draftWorkspaceKey() string {
	return storage.Workspace{HostID: m.opts.HostID, Root: m.opts.WorkDir}.Key()
}

// recordDraftBaseline snapshots the current composer state so trackDraftChange
// can detect subsequent edits without allocating on idle frames.
func (m *model) recordDraftBaseline() {
	m.draftLastText = m.input.Value()
	m.draftLastQueue = slices.Clone(m.queue)
	if len(m.pastes.content) > 0 {
		m.draftLastPastes = maps.Clone(m.pastes.content)
	} else {
		m.draftLastPastes = nil
	}
}

func (m *model) draftClock() time.Time {
	if m.draftNow != nil {
		return m.draftNow()
	}
	return time.Now()
}

func (m *model) draftSnapshotRecord(now time.Time) tuiDraftRecord {
	var pastes map[string]string
	if len(m.pastes.content) > 0 {
		pastes = maps.Clone(m.pastes.content)
	}
	var queue []string
	if len(m.queue) > 0 {
		queue = slices.Clone(m.queue)
	}
	return tuiDraftRecord{
		V:       tuiDraftVersion,
		WorkDir: m.draftWorkspaceKey(),
		Text:    m.input.Value(),
		Pastes:  pastes,
		Queue:   queue,
		SavedAt: now.UTC().Format(time.RFC3339),
	}
}

func (m *model) ensureDraftIO() *tuiDraftIO {
	if m.draftIO == nil {
		m.draftIO = &tuiDraftIO{}
	}
	return m.draftIO
}

// trackDraftChange compares the live composer state against the last observed
// baseline and schedules either an immediate delete (when cleared) or a
// debounced save tick (1s debounce, 5s max-wait). Zero disk I/O happens here.
func (m *model) trackDraftChange() tea.Cmd {
	if !m.hotExitEnabled || m.opts.Headless || m.opts.WorkDir == "" || m.draftDir == "" {
		return nil
	}
	curText := m.input.Value()
	if curText == m.draftLastText &&
		slices.Equal(m.queue, m.draftLastQueue) &&
		maps.Equal(m.pastes.content, m.draftLastPastes) {
		return nil
	}

	m.recordDraftBaseline()
	m.draftGen++
	gen := m.draftGen
	m.ensureDraftIO().latestGen.Store(gen)

	if curText == "" && len(m.queue) == 0 {
		m.draftDirty = false
		m.draftFirstDirtyAt = time.Time{}
		m.draftNotice = ""
		return m.deleteDraftCmd(gen)
	}

	now := m.draftClock()
	m.draftDirty = true
	if m.draftFirstDirtyAt.IsZero() {
		m.draftFirstDirtyAt = now
	}
	elapsed := now.Sub(m.draftFirstDirtyAt)
	if elapsed >= tuiDraftMaxWait {
		m.draftDirty = false
		m.draftFirstDirtyAt = time.Time{}
		return m.saveDraftCmd(gen, m.draftSnapshotRecord(now))
	}

	delay := tuiDraftDebounce
	if remaining := tuiDraftMaxWait - elapsed; remaining < delay {
		delay = remaining
	}
	return tea.Tick(delay, func(time.Time) tea.Msg {
		return draftTickMsg{gen: gen}
	})
}

// handleDraftTick flushes the dirty composer draft asynchronously when either
// the debounce generation matches or the max-wait window has elapsed.
func (m *model) handleDraftTick(msg draftTickMsg) tea.Cmd {
	if !m.hotExitEnabled || m.opts.Headless || m.opts.WorkDir == "" || m.draftDir == "" || !m.draftDirty {
		return nil
	}
	now := m.draftClock()
	maxWaitReached := !m.draftFirstDirtyAt.IsZero() && now.Sub(m.draftFirstDirtyAt) >= tuiDraftMaxWait
	if msg.gen != m.draftGen && !maxWaitReached {
		return nil
	}
	m.draftDirty = false
	m.draftFirstDirtyAt = time.Time{}
	gen := m.draftGen
	if m.input.Value() == "" && len(m.queue) == 0 {
		return m.deleteDraftCmd(gen)
	}
	return m.saveDraftCmd(gen, m.draftSnapshotRecord(now))
}

func (m *model) saveDraftCmd(gen uint64, rec tuiDraftRecord) tea.Cmd {
	dir := m.draftDir
	wsKey := m.draftWorkspaceKey()
	draftIO := m.ensureDraftIO()
	return func() tea.Msg {
		draftIO.mu.Lock()
		defer draftIO.mu.Unlock()
		if gen < draftIO.latestGen.Load() {
			return draftSavedMsg{gen: gen}
		}
		err := saveTUIDraft(dir, wsKey, rec)
		if err != nil {
			slog.Warn("tui draft: save failed", "error", err)
		}
		return draftSavedMsg{gen: gen, err: err}
	}
}

func (m *model) deleteDraftCmd(gen uint64) tea.Cmd {
	dir := m.draftDir
	wsKey := m.draftWorkspaceKey()
	draftIO := m.ensureDraftIO()
	return func() tea.Msg {
		draftIO.mu.Lock()
		defer draftIO.mu.Unlock()
		if gen < draftIO.latestGen.Load() {
			return draftSavedMsg{gen: gen}
		}
		err := deleteTUIDraft(dir, wsKey)
		if err != nil {
			slog.Warn("tui draft: delete failed", "error", err)
		}
		return draftSavedMsg{gen: gen, err: err}
	}
}

// flushDraftSync synchronously persists or clears the final draft state after
// the Bubble Tea program exits.
func (m *model) flushDraftSync() {
	if !m.hotExitEnabled || m.opts.Headless || m.opts.WorkDir == "" || m.draftDir == "" {
		return
	}
	draftIO := m.ensureDraftIO()
	m.draftGen++
	gen := m.draftGen
	draftIO.latestGen.Store(gen)

	draftIO.mu.Lock()
	defer draftIO.mu.Unlock()
	if gen < draftIO.latestGen.Load() {
		return
	}
	wsKey := m.draftWorkspaceKey()
	if m.input.Value() == "" && len(m.queue) == 0 {
		if err := deleteTUIDraft(m.draftDir, wsKey); err != nil {
			slog.Warn("tui draft: final delete failed", "error", err)
		}
		return
	}
	rec := m.draftSnapshotRecord(m.draftClock())
	if err := saveTUIDraft(m.draftDir, wsKey, rec); err != nil {
		slog.Warn("tui draft: final save failed", "error", err)
	}
}
