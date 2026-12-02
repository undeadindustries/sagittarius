package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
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
	mu      sync.RWMutex
	loader  *Loader
	current *Settings
	version uint64

	subSeq atomic.Uint64
	subsMu sync.RWMutex
	subs   map[uint64]func(ChangeEvent)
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
	return &GlobalStore{
		loader:  loader,
		current: snap,
		version: 1,
		subs:    make(map[uint64]func(ChangeEvent)),
	}, nil
}

// Loader returns the underlying settings Loader.
func (g *GlobalStore) Loader() *Loader { return g.loader }

// Snapshot returns an isolated copy of the current global Settings and its
// monotonic version counter.
func (g *GlobalStore) Snapshot() (*Settings, uint64) {
	g.mu.RLock()
	cur := g.current
	ver := g.version
	g.mu.RUnlock()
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

// ProjectStore coordinates atomic reads and writes to a single workspace's
// <workDir>/.sagittarius/settings.json across sessions sharing that project.
type ProjectStore struct {
	mu      sync.RWMutex
	workDir string
	current *Settings // nil when no project file exists yet
	version uint64

	subSeq atomic.Uint64
	subsMu sync.RWMutex
	subs   map[uint64]func(ChangeEvent)
}

// NewProjectStore loads the project settings for workDir (missing file yields a
// nil snapshot at version 1).
func NewProjectStore(workDir string) (*ProjectStore, error) {
	if workDir == "" {
		return nil, fmt.Errorf("project store: %w", ErrNoProjectScope)
	}
	clean := filepath.Clean(workDir)
	loaded, err := LoadProjectSettings(clean)
	if err != nil {
		slog.Warn("could not load project settings", "workDir", clean, "error", err)
		loaded = nil
	}
	snap, err := cloneSettingsSnapshot(loaded)
	if err != nil {
		return nil, fmt.Errorf("project store snapshot: %w", err)
	}
	return &ProjectStore{
		workDir: clean,
		current: snap,
		version: 1,
		subs:    make(map[uint64]func(ChangeEvent)),
	}, nil
}

// WorkDir returns the project root directory governed by p.
func (p *ProjectStore) WorkDir() string { return p.workDir }

// Snapshot returns an isolated copy of the current project Settings (nil when
// absent) and its monotonic version counter.
func (p *ProjectStore) Snapshot() (*Settings, uint64) {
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
	if err := writeProjectSettingsAtomic(p.workDir, working); err != nil {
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
	ver := p.version
	retCopy, _ := cloneSettingsSnapshot(committed)
	p.mu.Unlock()

	p.notify(ChangeEvent{Scope: ScopeProject, Root: p.workDir, Version: ver})
	return retCopy, ver, nil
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

func writeProjectSettingsAtomic(workDir string, project *Settings) error {
	if workDir == "" {
		return fmt.Errorf("save project settings: %w", ErrNoProjectScope)
	}
	if project == nil {
		project = &Settings{Raw: map[string]json.RawMessage{}}
	}
	path := ResolveProjectSettingsPath(workDir)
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

// StoreRegistry owns the single host GlobalStore and lazily opened per-project
// ProjectStores for a multi-session daemon process.
type StoreRegistry struct {
	global *GlobalStore

	mu       sync.Mutex
	projects map[string]*ProjectStore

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
		global:   gs,
		projects: make(map[string]*ProjectStore),
		subs:     make(map[uint64]func(ChangeEvent)),
	}
	gs.Subscribe(reg.forward)
	return reg, nil
}

// Global returns the host-wide GlobalStore.
func (r *StoreRegistry) Global() *GlobalStore { return r.global }

// Project returns (creating on first access) the ProjectStore for workDir, or
// nil when workDir has no distinct project settings tier (empty or equal to the
// global home directory).
func (r *StoreRegistry) Project(workDir string) (*ProjectStore, error) {
	if workDir == "" {
		return nil, nil
	}
	clean := filepath.Clean(workDir)
	if sameSettingsFile(ResolveProjectSettingsPath(clean), r.global.Loader().Path()) {
		return nil, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if ps, ok := r.projects[clean]; ok {
		return ps, nil
	}
	ps, err := NewProjectStore(clean)
	if err != nil {
		return nil, err
	}
	ps.Subscribe(r.forward)
	r.projects[clean] = ps
	return ps, nil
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
	if r == nil {
		docs, err := LoadDocuments(workDir)
		return docs, func() {}, err
	}
	ps, err := r.Project(workDir)
	if err != nil {
		return nil, nil, err
	}
	effWorkDir := ""
	if ps != nil {
		effWorkDir = ps.WorkDir()
	}
	gSnap, _ := r.global.Snapshot()
	var pSnap *Settings
	if ps != nil {
		pSnap, _ = ps.Snapshot()
	}
	d := &Documents{
		Global:       gSnap,
		Project:      pSnap,
		workDir:      effWorkDir,
		loader:       r.global.Loader(),
		globalStore:  r.global,
		projectStore: ps,
	}
	d.merged = mergeSettings(gSnap, pSnap)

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
