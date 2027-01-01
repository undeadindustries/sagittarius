package config

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ErrSettingsConflict is returned when a conditional settings write specifies
// an ifVersion that no longer matches the store's current version.
var ErrSettingsConflict = errors.New("settings conflict: document version changed")

// ChangeEvent notifies subscribers that a GlobalStore or ProjectStore published
// a new immutable settings snapshot.
type ChangeEvent struct {
	Scope   SettingScope
	Root    string
	Version uint64
}

func cloneSettingsSnapshot(s *Settings) (*Settings, error) {
	if s == nil {
		return nil, nil
	}
	raw, err := encodeSettingsDocument(s)
	if err != nil {
		return nil, err
	}
	out, err := decodeSettingsDocument(raw)
	if err != nil {
		return nil, err
	}
	if out.Raw == nil {
		out.Raw = map[string]json.RawMessage{}
	}
	return out, nil
}

// GlobalStore coordinates atomic reads and writes to the host-wide
// ~/.sagittarius/settings.json document across concurrent daemon sessions,
// preventing lost updates from stale per-session copies.
type GlobalStore struct {
	mu          sync.RWMutex
	loader      *Loader
	current     *Settings
	version     uint64
	statModTime time.Time
	statSize    int64
	statExists  bool

	subSeq atomic.Uint64
	subsMu sync.RWMutex
	subs   map[uint64]func(ChangeEvent)
}

func statFileMetadata(path string) (modTime time.Time, size int64, exists, ok bool) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return time.Time{}, 0, false, false
	}
	info, err := os.Stat(trimmed)
	if err == nil {
		return info.ModTime(), info.Size(), true, true
	}
	if os.IsNotExist(err) {
		return time.Time{}, 0, false, true
	}
	return time.Time{}, 0, false, false
}

func (g *GlobalStore) recordStatLocked() {
	if g.loader == nil {
		return
	}
	modTime, size, exists, ok := statFileMetadata(g.loader.Path())
	if !ok {
		return
	}
	g.statModTime = modTime
	g.statSize = size
	g.statExists = exists
}

// reloadIfChangedLocked refreshes g.current from disk when settings.json has
// been modified or created/removed externally since the last load or save.
// Callers must hold g.mu.Lock().
func (g *GlobalStore) reloadIfChangedLocked() bool {
	if g.loader == nil {
		return false
	}
	modTime, size, exists, ok := statFileMetadata(g.loader.Path())
	if !ok {
		return false
	}
	if exists == g.statExists && (!exists || (modTime.Equal(g.statModTime) && size == g.statSize)) {
		return false
	}
	loaded, err := g.loader.Load()
	if err != nil && !errors.Is(err, ErrSecretsInSettings) {
		slog.Warn("could not reload externally modified global settings", "path", g.loader.Path(), "error", err)
		return false
	}
	if loaded == nil {
		loaded = &Settings{Raw: map[string]json.RawMessage{}}
	}
	snap, err := cloneSettingsSnapshot(loaded)
	if err != nil {
		slog.Warn("could not snapshot reloaded global settings", "path", g.loader.Path(), "error", err)
		return false
	}
	g.current = snap
	g.version++
	g.recordStatLocked()
	return true
}

// NewGlobalStore loads the global settings file via loader (or NewLoader when
// nil) and initializes version 1.
func NewGlobalStore(loader *Loader) (*GlobalStore, error) {
	var err error
	if loader == nil {
		loader, err = NewLoader()
		if err != nil {
			return nil, fmt.Errorf("global store: %w", err)
		}
	}
	loaded, err := loader.Load()
	if err != nil && !errors.Is(err, ErrSecretsInSettings) {
		return nil, fmt.Errorf("global store: %w", err)
	}
	if loaded == nil {
		loaded = &Settings{Raw: map[string]json.RawMessage{}}
	}
	snap, err := cloneSettingsSnapshot(loaded)
	if err != nil {
		return nil, fmt.Errorf("global store snapshot: %w", err)
	}
	gs := &GlobalStore{
		loader:  loader,
		current: snap,
		version: 1,
		subs:    make(map[uint64]func(ChangeEvent)),
	}
	gs.recordStatLocked()
	return gs, nil
}

// Loader returns the underlying settings Loader. Safe for concurrent use with
// SetLoaderPath.
func (g *GlobalStore) Loader() *Loader {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.loader
}

// SetLoaderPath re-points the store's backing Loader to newPath (for example
// after migrating the global Sagittarius directory) so subsequent saves write
// directly to the new settings.json without split-brain.
func (g *GlobalStore) SetLoaderPath(newPath string) {
	if g == nil {
		return
	}
	trimmed := strings.TrimSpace(newPath)
	if trimmed == "" {
		return
	}
	g.mu.Lock()
	var notifier *ReloadNotifier
	if g.loader != nil {
		notifier = g.loader.notifier
	}
	g.loader = &Loader{
		path:     filepath.Clean(trimmed),
		notifier: notifier,
	}
	g.statModTime = time.Time{}
	g.statSize = 0
	g.statExists = false
	g.mu.Unlock()
}

// Snapshot returns an isolated copy of the current global Settings and its
// monotonic version counter, reloading from disk if settings.json was modified
// externally.
func (g *GlobalStore) Snapshot() (*Settings, uint64) {
	g.mu.RLock()
	var path string
	if g.loader != nil {
		path = g.loader.Path()
	}
	prevMod, prevSize, prevExists := g.statModTime, g.statSize, g.statExists
	cur := g.current
	ver := g.version
	g.mu.RUnlock()

	if modTime, size, exists, ok := statFileMetadata(path); ok &&
		(exists != prevExists || (exists && (!modTime.Equal(prevMod) || size != prevSize))) {
		g.mu.Lock()
		g.reloadIfChangedLocked()
		cur = g.current
		ver = g.version
		g.mu.Unlock()
	}
	cp, err := cloneSettingsSnapshot(cur)
	if err != nil || cp == nil {
		return &Settings{Raw: map[string]json.RawMessage{}}, ver
	}
	return cp, ver
}

// Version returns the current global document version.
func (g *GlobalStore) Version() uint64 {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.version
}

// Subscribe registers fn to receive ChangeEvents after each committed write.
// Calling the returned function unsubscribes fn.
func (g *GlobalStore) Subscribe(fn func(ChangeEvent)) func() {
	if g == nil || fn == nil {
		return func() {}
	}
	id := g.subSeq.Add(1)
	g.subsMu.Lock()
	g.subs[id] = fn
	g.subsMu.Unlock()
	return func() {
		g.subsMu.Lock()
		delete(g.subs, id)
		g.subsMu.Unlock()
	}
}

// Mutate applies fn to a fresh clone of the latest global snapshot, checks
// ifVersion (0 skips the check), saves to disk, advances the version counter,
// and notifies subscribers off-lock.
func (g *GlobalStore) Mutate(ifVersion uint64, fn func(*Settings) error) (*Settings, uint64, error) {
	if fn == nil {
		return nil, 0, fmt.Errorf("mutate global store: nil mutator")
	}
	g.mu.Lock()
	g.reloadIfChangedLocked()
	if ifVersion != 0 && g.version != ifVersion {
		g.mu.Unlock()
		return nil, 0, fmt.Errorf("%w: have %d, got ifVersion %d", ErrSettingsConflict, g.version, ifVersion)
	}
	working, err := cloneSettingsSnapshot(g.current)
	if err != nil {
		g.mu.Unlock()
		return nil, 0, err
	}
	if working == nil {
		working = &Settings{Raw: map[string]json.RawMessage{}}
	}
	if err := fn(working); err != nil {
		g.mu.Unlock()
		return nil, 0, err
	}
	if err := g.loader.Save(working); err != nil {
		g.mu.Unlock()
		return nil, 0, err
	}
	committed, err := cloneSettingsSnapshot(working)
	if err != nil {
		g.mu.Unlock()
		return nil, 0, err
	}
	g.current = committed
	g.version++
	g.recordStatLocked()
	ver := g.version
	retCopy, _ := cloneSettingsSnapshot(committed)
	g.mu.Unlock()

	g.notify(ChangeEvent{Scope: ScopeGlobal, Version: ver})
	return retCopy, ver, nil
}

func (g *GlobalStore) notify(ev ChangeEvent) {
	g.subsMu.RLock()
	listeners := make([]func(ChangeEvent), 0, len(g.subs))
	for _, fn := range g.subs {
		listeners = append(listeners, fn)
	}
	g.subsMu.RUnlock()
	for _, fn := range listeners {
		fn(ev)
	}
}

// PooledProjectFS may be implemented by refcounted ProjectFS handles (such as
// remote.Lease and toolhost.LocalSudoLease) whose wrapper pointer differs per
// Acquire call while sharing one underlying pooled transport entry.
type PooledProjectFS interface {
	ProjectFS
	ProjectFSPoolEntry() (entry any, alive bool)
}

// ProjectStore coordinates atomic reads and writes to a single workspace's
// <workDir>/<projectDirName>/settings.json across sessions sharing that project.
type ProjectStore struct {
	mu             sync.RWMutex
	key            string
	workDir        string
	projectDirName string
	projectFS      ProjectFS
	fsSeq          uint64
	fsLoading      chan struct{}
	current        *Settings // nil when no project file exists yet
	version        uint64

	subSeq atomic.Uint64
	subsMu sync.RWMutex
	subs   map[uint64]func(ChangeEvent)
}

// NewProjectStore loads the project settings for workDir (missing file yields a
// nil snapshot at version 1).
func NewProjectStore(workDir string) (*ProjectStore, error) {
	return NewProjectStoreWithFSAndDir(workDir, workDir, SagittariusDir, nil)
}

// NewProjectStoreWithFS loads project settings for workDir via pfs (local OS
// when nil), keying ChangeEvents under key (for example "ssh://<host>/<root>"
// on remote workspaces).
func NewProjectStoreWithFS(key, workDir string, pfs ProjectFS) (*ProjectStore, error) {
	return NewProjectStoreWithFSAndDir(key, workDir, SagittariusDir, pfs)
}

// NewProjectStoreWithFSAndDir loads project settings from
// <workDir>/<dirName>/settings.json via pfs (local OS when nil), defaulting
// dirName to SagittariusDir when blank.
func NewProjectStoreWithFSAndDir(key, workDir, dirName string, pfs ProjectFS) (*ProjectStore, error) {
	if workDir == "" {
		return nil, fmt.Errorf("project store: %w", ErrNoProjectScope)
	}
	clean := filepath.Clean(workDir)
	if key == "" {
		key = clean
	}
	dirName = strings.TrimSpace(dirName)
	if dirName == "" {
		dirName = SagittariusDir
	}
	loaded, err := LoadProjectSettingsWithFSAndDir(clean, dirName, pfs)
	if err != nil {
		slog.Warn("could not load project settings", "workDir", clean, "projectDir", dirName, "error", err)
		loaded = nil
	}
	snap, err := cloneSettingsSnapshot(loaded)
	if err != nil {
		return nil, fmt.Errorf("project store snapshot: %w", err)
	}
	return &ProjectStore{
		key:            key,
		workDir:        clean,
		projectDirName: dirName,
		projectFS:      pfs,
		current:        snap,
		version:        1,
		subs:           make(map[uint64]func(ChangeEvent)),
	}, nil
}

// WorkDir returns the project root directory governed by p.
func (p *ProjectStore) WorkDir() string { return p.workDir }

// ProjectDirName returns the active project directory name governed by p.
func (p *ProjectStore) ProjectDirName() string {
	if p == nil {
		return SagittariusDir
	}
	p.mu.RLock()
	name := p.projectDirName
	p.mu.RUnlock()
	if strings.TrimSpace(name) == "" {
		return SagittariusDir
	}
	return name
}

// Reload re-reads the project settings file from disk (or remote ProjectFS)
// using the store's active projectDirName, publishes the new snapshot, bumps
// the version, and notifies subscribers off-lock.
func (p *ProjectStore) Reload() error {
	if p == nil {
		return nil
	}
	p.mu.RLock()
	dirName := p.projectDirName
	pfs := p.projectFS
	p.mu.RUnlock()
	return p.rebindDir(dirName, pfs)
}

func (p *ProjectStore) rebindDir(newDirName string, pfs ProjectFS) error {
	dirName := strings.TrimSpace(newDirName)
	if dirName == "" {
		dirName = SagittariusDir
	}
	p.mu.RLock()
	activeFS := p.projectFS
	workDir := p.workDir
	p.mu.RUnlock()
	if pfs != nil {
		activeFS = pfs
	}

	loaded, err := LoadProjectSettingsWithFSAndDir(workDir, dirName, activeFS)
	if err != nil {
		return fmt.Errorf("reload project settings (%s): %w", dirName, err)
	}
	snap, err := cloneSettingsSnapshot(loaded)
	if err != nil {
		return fmt.Errorf("clone reloaded project settings: %w", err)
	}

	p.mu.Lock()
	p.fsSeq++
	p.fsLoading = nil
	p.projectDirName = dirName
	if pfs != nil {
		p.projectFS = pfs
	}
	p.current = snap
	p.version++
	rootKey := gOrKey(p.key, p.workDir)
	verNum := p.version
	p.mu.Unlock()

	p.notify(ChangeEvent{Scope: ScopeProject, Root: rootKey, Version: verNum})
	return nil
}

// ProjectFS returns the active ProjectFS bound to p (nil for local OS I/O).
// Safe for concurrent use.
func (p *ProjectStore) ProjectFS() ProjectFS {
	if p == nil {
		return nil
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.projectFS
}

// SetProjectFS replaces the active ProjectFS (e.g. a fresh remote Lease, a
// LocalSudoLease, or nil to reset back to local OS I/O) used by subsequent
// reads and mutations on p. Sibling PooledProjectFS handles over the same live
// pool entry are treated as identical without re-reading disk or remote I/O;
// when a genuine ProjectFS change reloads an identical snapshot, p updates its
// handle without advancing version or emitting a spurious ChangeEvent.
// Safe for concurrent use.
func (p *ProjectStore) SetProjectFS(pfs ProjectFS) {
	if p == nil {
		return
	}
	var (
		workDir string
		dirName string
		seq     uint64
		done    chan struct{}
	)
	for {
		p.mu.Lock()
		if sameLiveProjectFS(p.projectFS, pfs) {
			wait := p.fsLoading
			p.mu.Unlock()
			if wait == nil {
				return
			}
			<-wait
			continue
		}
		p.fsSeq++
		seq = p.fsSeq
		done = make(chan struct{})
		p.fsLoading = done
		p.projectFS = pfs
		workDir = p.workDir
		dirName = p.projectDirName
		p.mu.Unlock()
		break
	}
	var closeOnce sync.Once
	closeDone := func() {
		closeOnce.Do(func() {
			close(done)
		})
	}
	defer func() {
		p.mu.Lock()
		if p.fsSeq == seq && p.fsLoading == done {
			p.fsLoading = nil
		}
		p.mu.Unlock()
		closeDone()
	}()

	if strings.TrimSpace(dirName) == "" {
		dirName = SagittariusDir
	}
	loaded, err := LoadProjectSettingsWithFSAndDir(workDir, dirName, pfs)
	if err != nil {
		slog.Warn("could not reload project settings after ProjectFS change", "workDir", workDir, "projectDir", dirName, "error", err)
		loaded = nil
	}
	snap, err := cloneSettingsSnapshot(loaded)
	if err != nil {
		slog.Warn("could not clone reloaded project settings", "workDir", workDir, "projectDir", dirName, "error", err)
		return
	}

	p.mu.Lock()
	if p.fsSeq != seq {
		p.mu.Unlock()
		return
	}
	changed := !settingsSnapshotsEqual(p.current, snap)
	p.current = snap
	p.fsLoading = nil
	if !changed {
		p.mu.Unlock()
		closeDone()
		return
	}
	p.version++
	rootKey := gOrKey(p.key, p.workDir)
	verNum := p.version
	p.mu.Unlock()

	closeDone()
	p.notify(ChangeEvent{Scope: ScopeProject, Root: rootKey, Version: verNum})
}

func sameLiveProjectFS(a, b ProjectFS) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	pa, okA := a.(PooledProjectFS)
	pb, okB := b.(PooledProjectFS)
	if okA && okB {
		ea, aliveA := pa.ProjectFSPoolEntry()
		eb, aliveB := pb.ProjectFSPoolEntry()
		if !aliveA || !aliveB || ea == nil || eb == nil {
			return false
		}
		ta, tb := reflect.TypeOf(ea), reflect.TypeOf(eb)
		if ta != tb || !ta.Comparable() {
			return false
		}
		return ea == eb
	}
	ta, tb := reflect.TypeOf(a), reflect.TypeOf(b)
	if ta != tb || !ta.Comparable() {
		return false
	}
	return a == b
}

func settingsSnapshotsEqual(a, b *Settings) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	rawA, errA := encodeSettingsDocument(a)
	rawB, errB := encodeSettingsDocument(b)
	if errA != nil || errB != nil {
		return false
	}
	if bytes.Equal(rawA, rawB) {
		return true
	}
	var va, vb any
	if err := json.Unmarshal(rawA, &va); err != nil {
		return false
	}
	if err := json.Unmarshal(rawB, &vb); err != nil {
		return false
	}
	return reflect.DeepEqual(va, vb)
}

// Snapshot returns an isolated copy of the current project Settings (nil when
// absent) and its monotonic version counter.
func (p *ProjectStore) Snapshot() (*Settings, uint64) {
	if p == nil {
		return nil, 0
	}
	p.mu.RLock()
	cur := p.current
	ver := p.version
	p.mu.RUnlock()
	cp, err := cloneSettingsSnapshot(cur)
	if err != nil {
		return nil, ver
	}
	return cp, ver
}

// Version returns the current project document version.
func (p *ProjectStore) Version() uint64 {
	if p == nil {
		return 0
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.version
}

// Subscribe registers fn to receive ChangeEvents after each committed write.
func (p *ProjectStore) Subscribe(fn func(ChangeEvent)) func() {
	if p == nil || fn == nil {
		return func() {}
	}
	id := p.subSeq.Add(1)
	p.subsMu.Lock()
	p.subs[id] = fn
	p.subsMu.Unlock()
	return func() {
		p.subsMu.Lock()
		delete(p.subs, id)
		p.subsMu.Unlock()
	}
}

// Mutate applies fn to a fresh clone of the latest project snapshot, checks
// ifVersion (0 skips the check), writes atomically to disk, advances version,
// and notifies subscribers off-lock.
func (p *ProjectStore) Mutate(ifVersion uint64, globalSnap *Settings, fn func(project, global *Settings) error) (*Settings, uint64, error) {
	if fn == nil {
		return nil, 0, fmt.Errorf("mutate project store: nil mutator")
	}
	p.mu.Lock()
	if ifVersion != 0 && p.version != ifVersion {
		p.mu.Unlock()
		return nil, 0, fmt.Errorf("%w: have %d, got ifVersion %d", ErrSettingsConflict, p.version, ifVersion)
	}
	working, err := cloneSettingsSnapshot(p.current)
	if err != nil {
		p.mu.Unlock()
		return nil, 0, err
	}
	if working == nil {
		working = &Settings{Raw: map[string]json.RawMessage{}}
	}
	if err := fn(working, globalSnap); err != nil {
		p.mu.Unlock()
		return nil, 0, err
	}
	dirName := p.projectDirName
	if strings.TrimSpace(dirName) == "" {
		dirName = SagittariusDir
	}
	if err := writeProjectSettingsAtomicWithFSAndDir(p.workDir, dirName, working, p.projectFS); err != nil {
		p.mu.Unlock()
		return nil, 0, err
	}
	committed, err := cloneSettingsSnapshot(working)
	if err != nil {
		p.mu.Unlock()
		return nil, 0, err
	}
	p.current = committed
	p.version++
	ver := gOrKey(p.key, p.workDir)
	verNum := p.version
	retCopy, _ := cloneSettingsSnapshot(committed)
	p.mu.Unlock()

	p.notify(ChangeEvent{Scope: ScopeProject, Root: ver, Version: verNum})
	return retCopy, verNum, nil
}

func gOrKey(key, fallback string) string {
	if key != "" {
		return key
	}
	return fallback
}

func (p *ProjectStore) notify(ev ChangeEvent) {
	p.subsMu.RLock()
	listeners := make([]func(ChangeEvent), 0, len(p.subs))
	for _, fn := range p.subs {
		listeners = append(listeners, fn)
	}
	p.subsMu.RUnlock()
	for _, fn := range listeners {
		fn(ev)
	}
}

func writeProjectSettingsAtomicWithFSAndDir(workDir, dirName string, project *Settings, pfs ProjectFS) error {
	if workDir == "" {
		return fmt.Errorf("save project settings: %w", ErrNoProjectScope)
	}
	if project == nil {
		project = &Settings{Raw: map[string]json.RawMessage{}}
	}
	path := ResolveProjectSettingsPathFor(workDir, dirName)
	out, err := encodeSettingsDocument(project)
	if err != nil {
		return err
	}
	found, err := FindSecretFields(out)
	if err != nil {
		return err
	}
	if len(found) > 0 {
		return fmt.Errorf("%w: %v", ErrSecretsInSettings, found)
	}
	dir := filepath.Dir(path)
	if pfs != nil {
		if err := pfs.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("create project settings dir %q: %w", dir, err)
		}
		var randBuf [8]byte
		_, _ = rand.Read(randBuf[:])
		tmpPath := filepath.Join(dir, ".settings-"+hex.EncodeToString(randBuf[:])+".json.tmp")
		if err := pfs.WriteFile(tmpPath, out, 0o600); err != nil {
			_ = pfs.Remove(tmpPath)
			return fmt.Errorf("write temp project settings %q: %w", tmpPath, err)
		}
		if err := pfs.Rename(tmpPath, path); err != nil {
			_ = pfs.Remove(tmpPath)
			return fmt.Errorf("rename project settings file: %w", err)
		}
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create project settings dir %q: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".settings-*.json.tmp")
	if err != nil {
		return fmt.Errorf("create temp project settings: %w", err)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(out); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("write temp project settings %q: %w", tmpPath, err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("chmod temp project settings %q: %w", tmpPath, err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close temp project settings %q: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("rename project settings file: %w", err)
	}
	return nil
}

type projectLoad struct {
	done    chan struct{}
	ps      *ProjectStore
	err     error
	evicted bool
}

// StoreRegistry owns the single host GlobalStore and lazily opened per-project
// ProjectStores for a multi-session daemon process.
type StoreRegistry struct {
	global *GlobalStore

	mu            sync.Mutex
	projects      map[string]*ProjectStore
	projectUnsubs map[string]func()
	loading       map[string]*projectLoad

	subSeq atomic.Uint64
	subsMu sync.RWMutex
	subs   map[uint64]func(ChangeEvent)
}

// NewStoreRegistry constructs a StoreRegistry backed by loader (or NewLoader
// when nil).
func NewStoreRegistry(loader *Loader) (*StoreRegistry, error) {
	gs, err := NewGlobalStore(loader)
	if err != nil {
		return nil, err
	}
	reg := &StoreRegistry{
		global:        gs,
		projects:      make(map[string]*ProjectStore),
		projectUnsubs: make(map[string]func()),
		loading:       make(map[string]*projectLoad),
		subs:          make(map[uint64]func(ChangeEvent)),
	}
	gs.Subscribe(reg.forward)
	return reg, nil
}

// Global returns the host-wide GlobalStore.
func (r *StoreRegistry) Global() *GlobalStore { return r.global }

// Project returns (creating on first access) the ProjectStore for a local
// workDir, or nil when workDir has no distinct project settings tier (empty or
// equal to the global home directory).
func (r *StoreRegistry) Project(workDir string) (*ProjectStore, error) {
	return r.ProjectWithHost("", workDir, "", nil)
}

// ProjectWithHost returns (creating on first access) the ProjectStore keyed by
// workspaceKey for workDir, reading/writing via pfs (local OS when nil).
//
// Initial file I/O (including remote SSH reads) runs outside r.mu via per-key
// singleflight so a slow or unreachable host never stalls unrelated sessions.
// On cache hits with a non-nil pfs, the store's active ProjectFS is refreshed
// so a previously released remote Lease never pins a closed handle.
func (r *StoreRegistry) ProjectWithHost(workspaceKey, workDir, hostID string, pfs ProjectFS) (*ProjectStore, error) {
	if workDir == "" {
		return nil, nil
	}
	clean := filepath.Clean(workDir)
	key := strings.TrimSpace(workspaceKey)
	if key == "" {
		key = workspaceKeyForHost(clean, hostID)
	}
	gSnap, _ := r.global.Snapshot()
	projectDirName := ResolveProjectDirName(gSnap, key)
	if hostID == "" && pfs == nil && sameSettingsFile(ResolveProjectSettingsPathFor(clean, projectDirName), r.global.Loader().Path()) {
		return nil, nil
	}
	r.mu.Lock()
	if ps, ok := r.projects[key]; ok {
		r.mu.Unlock()
		if pfs != nil {
			ps.SetProjectFS(pfs)
		}
		return ps, nil
	}
	if ld, ok := r.loading[key]; ok {
		r.mu.Unlock()
		<-ld.done
		if ld.err == nil && ld.ps != nil && pfs != nil {
			ld.ps.SetProjectFS(pfs)
		}
		return ld.ps, ld.err
	}
	ld := &projectLoad{done: make(chan struct{})}
	if r.loading == nil {
		r.loading = make(map[string]*projectLoad)
	}
	r.loading[key] = ld
	r.mu.Unlock()

	ps, err := NewProjectStoreWithFSAndDir(key, clean, projectDirName, pfs)

	r.mu.Lock()
	if r.loading[key] == ld {
		delete(r.loading, key)
	}
	if err == nil && !ld.evicted {
		unsub := ps.Subscribe(r.forward)
		r.projects[key] = ps
		if r.projectUnsubs == nil {
			r.projectUnsubs = make(map[string]func())
		}
		r.projectUnsubs[key] = unsub
	}
	ld.ps, ld.err = ps, err
	close(ld.done)
	r.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return ps, nil
}

// EvictProject removes any cached ProjectStore matching workspaceKey (exact,
// cleaned path, or workspaceKeysMatch alias) from r so subsequent lookups load
// a fresh ProjectStore with current host/ProjectFS settings. Existing live
// Documents remain valid; matching in-flight singleflight loads are detached
// so they cannot re-populate the cache with stale state.
func (r *StoreRegistry) EvictProject(workspaceKey string) {
	if r == nil {
		return
	}
	trimmed := strings.TrimSpace(workspaceKey)
	if trimmed == "" {
		return
	}
	cleaned := ""
	if !strings.HasPrefix(trimmed, sshWorkspacePrefix) {
		cleaned = filepath.Clean(trimmed)
	}
	matches := func(existingKey string) bool {
		if existingKey == trimmed {
			return true
		}
		if cleaned != "" && existingKey == cleaned {
			return true
		}
		if workspaceKeysMatch(existingKey, trimmed) {
			return true
		}
		return cleaned != "" && workspaceKeysMatch(existingKey, cleaned)
	}

	var unsubs []func()
	r.mu.Lock()
	for existingKey := range r.projects {
		if !matches(existingKey) {
			continue
		}
		delete(r.projects, existingKey)
		if unsub, ok := r.projectUnsubs[existingKey]; ok {
			delete(r.projectUnsubs, existingKey)
			unsubs = append(unsubs, unsub)
		}
	}
	for existingKey, ld := range r.loading {
		if !matches(existingKey) {
			continue
		}
		ld.evicted = true
		delete(r.loading, existingKey)
	}
	r.mu.Unlock()

	for _, unsub := range unsubs {
		unsub()
	}
}

// EvictHostProjects removes every cached ProjectStore belonging to remote
// hostID ("ssh://<hostID>/...") from r so editing or removing a remote host
// profile does not retain stale ProjectFS handles or cached settings. Matching
// in-flight singleflight loads are detached so they cannot re-populate the
// cache.
func (r *StoreRegistry) EvictHostProjects(hostID string) {
	if r == nil {
		return
	}
	id := strings.TrimSpace(hostID)
	if id == "" {
		return
	}
	prefix := sshWorkspacePrefix + id + "/"
	matches := func(existingKey string) bool {
		return strings.HasPrefix(canonicalWorkspaceKey(existingKey), prefix)
	}

	var unsubs []func()
	r.mu.Lock()
	for existingKey := range r.projects {
		if !matches(existingKey) {
			continue
		}
		delete(r.projects, existingKey)
		if unsub, ok := r.projectUnsubs[existingKey]; ok {
			delete(r.projectUnsubs, existingKey)
			unsubs = append(unsubs, unsub)
		}
	}
	for existingKey, ld := range r.loading {
		if !matches(existingKey) {
			continue
		}
		ld.evicted = true
		delete(r.loading, existingKey)
	}
	r.mu.Unlock()

	for _, unsub := range unsubs {
		unsub()
	}
}

// RebindProjectDir updates an open ProjectStore's directory name after a
// project-directory migration, reloads its snapshot from
// <workDir>/<newDirName>/settings.json, advances its version, and notifies
// subscribers so every attached Documents view refreshes immediately. When no
// ProjectStore is currently open for key, RebindProjectDir is a no-op.
func (r *StoreRegistry) RebindProjectDir(key, workDir, newDirName string, pfs ProjectFS) error {
	if r == nil {
		return nil
	}
	dirName := SagittariusDir
	if strings.TrimSpace(newDirName) != "" {
		cleanDir, err := ValidateProjectDirName(newDirName)
		if err != nil {
			return fmt.Errorf("rebind project dir: %w", err)
		}
		if cleanDir != "" {
			dirName = cleanDir
		}
	}
	lookupKey := strings.TrimSpace(key)
	cleanWorkDir := ""
	if strings.TrimSpace(workDir) != "" {
		cleanWorkDir = filepath.Clean(workDir)
	}
	if lookupKey == "" {
		lookupKey = cleanWorkDir
	}
	if lookupKey == "" {
		return nil
	}

	r.mu.Lock()
	ps := r.projects[lookupKey]
	if ps == nil && cleanWorkDir != "" && cleanWorkDir != lookupKey {
		ps = r.projects[cleanWorkDir]
	}
	if ps == nil {
		for existingKey, candidate := range r.projects {
			if workspaceKeysMatch(existingKey, lookupKey) {
				ps = candidate
				break
			}
		}
	}
	r.mu.Unlock()

	if ps == nil {
		return nil
	}
	return ps.rebindDir(dirName, pfs)
}

// Subscribe registers fn to receive ChangeEvents from the GlobalStore and every
// ProjectStore managed by r.
func (r *StoreRegistry) Subscribe(fn func(ChangeEvent)) func() {
	if r == nil || fn == nil {
		return func() {}
	}
	id := r.subSeq.Add(1)
	r.subsMu.Lock()
	r.subs[id] = fn
	r.subsMu.Unlock()
	return func() {
		r.subsMu.Lock()
		delete(r.subs, id)
		r.subsMu.Unlock()
	}
}

func (r *StoreRegistry) forward(ev ChangeEvent) {
	r.subsMu.RLock()
	listeners := make([]func(ChangeEvent), 0, len(r.subs))
	for _, fn := range r.subs {
		listeners = append(listeners, fn)
	}
	r.subsMu.RUnlock()
	for _, fn := range listeners {
		fn(ev)
	}
}

// OpenDocuments constructs a Documents view bound to r's GlobalStore and (when
// applicable) ProjectStore, keeping the session's snapshots and Merged() view
// automatically synchronized whenever any session commits a change. Call the
// returned release func on session close to detach store subscriptions.
func (r *StoreRegistry) OpenDocuments(workDir string) (*Documents, func(), error) {
	return r.OpenDocumentsWithHost("", workDir, "", nil)
}

// OpenDocumentsWithHost is OpenDocuments parameterized by workspaceKey, remote
// hostID, and optional ProjectFS so remote SSH workspaces participate in shared
// store synchronization without colliding with local paths.
func (r *StoreRegistry) OpenDocumentsWithHost(workspaceKey, workDir, hostID string, pfs ProjectFS) (*Documents, func(), error) {
	if r == nil {
		docs, err := LoadDocumentsWithHost(workDir, hostID, pfs)
		return docs, func() {}, err
	}
	ps, err := r.ProjectWithHost(workspaceKey, workDir, hostID, pfs)
	if err != nil {
		return nil, nil, err
	}
	effWorkDir := ""
	if ps != nil {
		effWorkDir = ps.WorkDir()
	}
	key := strings.TrimSpace(workspaceKey)
	if key == "" && workDir != "" {
		key = workspaceKeyForHost(filepath.Clean(workDir), hostID)
	}
	gSnap, _ := r.global.Snapshot()
	projectDirName := ResolveProjectDirName(gSnap, key)
	var pSnap *Settings
	if ps != nil {
		pSnap, _ = ps.Snapshot()
		projectDirName = ps.ProjectDirName()
	}
	effPFS := pfs
	if effPFS == nil && ps != nil {
		effPFS = ps.ProjectFS()
	}
	d := &Documents{
		Global:         gSnap,
		Project:        pSnap,
		workDir:        effWorkDir,
		workspaceKey:   key,
		projectDirName: projectDirName,
		hostID:         strings.TrimSpace(hostID),
		projectFS:      effPFS,
		loader:         r.global.Loader(),
		globalStore:    r.global,
		projectStore:   ps,
	}
	d.merged = d.computeMergedLocked()

	unsubGlobal := r.global.Subscribe(func(ChangeEvent) {
		d.refreshFromStores()
	})
	var unsubProject func()
	if ps != nil {
		unsubProject = ps.Subscribe(func(ChangeEvent) {
			d.refreshFromStores()
		})
	}
	release := func() {
		unsubGlobal()
		if unsubProject != nil {
			unsubProject()
		}
	}
	return d, release, nil
}
