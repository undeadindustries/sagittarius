package config_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/undeadindustries/sagittarius/internal/config"
)

func TestStoreRegistryPreventsConcurrentLostUpdatesAndSyncsSiblings(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	reg, err := config.NewStoreRegistry(nil)
	if err != nil {
		t.Fatalf("NewStoreRegistry: %v", err)
	}

	var events atomic.Int64
	unsub := reg.Subscribe(func(config.ChangeEvent) {
		events.Add(1)
	})
	defer unsub()

	repoA := t.TempDir()
	repoB := t.TempDir()

	docsA, relA, err := reg.OpenDocuments(repoA)
	if err != nil {
		t.Fatalf("OpenDocuments(repoA): %v", err)
	}
	defer relA()

	docsB, relB, err := reg.OpenDocuments(repoB)
	if err != nil {
		t.Fatalf("OpenDocuments(repoB): %v", err)
	}
	defer relB()

	startVer := docsA.GlobalVersion()
	if startVer != 1 {
		t.Fatalf("initial GlobalVersion = %d, want 1", startVer)
	}

	var g errgroup.Group
	g.Go(func() error {
		return docsA.MutateGlobal(func(s *config.Settings) error {
			return s.SetUITheme("greyscale")
		})
	})
	g.Go(func() error {
		return docsB.MutateGlobal(func(s *config.Settings) error {
			rounds := 42
			if s.Sagittarius == nil {
				s.Sagittarius = &config.SagittariusSettings{}
			}
			s.Sagittarius.MaxToolRounds = &rounds
			return nil
		})
	})
	if err := g.Wait(); err != nil {
		t.Fatalf("concurrent MutateGlobal failed: %v", err)
	}

	// Both updates must survive in both sessions AND on disk (reloaded fresh).
	for name, d := range map[string]*config.Documents{"docsA": docsA, "docsB": docsB} {
		merged := d.Merged()
		if got := merged.UI().Theme; got != "greyscale" {
			t.Fatalf("%s lost ui.theme update: got %q, want greyscale", name, got)
		}
		if got := config.ResolveMaxToolRounds(merged.Sagittarius, 100); got != 42 {
			t.Fatalf("%s lost maxToolRounds update: got %d, want 42", name, got)
		}
	}

	reloaded, err := config.LoadDocuments(repoA)
	if err != nil {
		t.Fatalf("LoadDocuments: %v", err)
	}
	if got := reloaded.Merged().UI().Theme; got != "greyscale" {
		t.Fatalf("disk lost ui.theme: %q", got)
	}
	if got := config.ResolveMaxToolRounds(reloaded.Merged().Sagittarius, 100); got != 42 {
		t.Fatalf("disk lost maxToolRounds: %d", got)
	}

	if events.Load() != 2 {
		t.Fatalf("ChangeEvent count = %d, want 2", events.Load())
	}

	// Stale ifVersion must fail closed with ErrSettingsConflict.
	err = docsA.MutateGlobalIfVersion(startVer, func(s *config.Settings) error {
		return s.SetUITheme("default")
	})
	if !errors.Is(err, config.ErrSettingsConflict) {
		t.Fatalf("MutateGlobalIfVersion(stale) = %v, want ErrSettingsConflict", err)
	}
}

func TestProjectStoreConcurrentWritesAndOptimisticLocking(t *testing.T) {
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	reg, err := config.NewStoreRegistry(nil)
	if err != nil {
		t.Fatalf("NewStoreRegistry: %v", err)
	}

	repo := t.TempDir()
	docs1, rel1, err := reg.OpenDocuments(repo)
	if err != nil {
		t.Fatalf("OpenDocuments 1: %v", err)
	}
	defer rel1()

	docs2, rel2, err := reg.OpenDocuments(repo)
	if err != nil {
		t.Fatalf("OpenDocuments 2: %v", err)
	}
	defer rel2()

	initialProjVer := docs1.ProjectVersion()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = docs1.MutateProject(func(project, _ *config.Settings) error {
			if project.Sagittarius == nil {
				project.Sagittarius = &config.SagittariusSettings{}
			}
			project.Sagittarius.DefaultMode = "plan"
			return nil
		})
	}()
	go func() {
		defer wg.Done()
		_ = docs2.MutateProject(func(project, _ *config.Settings) error {
			on := true
			if project.Sagittarius == nil {
				project.Sagittarius = &config.SagittariusSettings{}
			}
			project.Sagittarius.ScriptToolEnabled = &on
			return nil
		})
	}()
	wg.Wait()

	if docs1.Merged().Sagittarius.DefaultMode != "plan" || !config.ScriptToolEnabled(docs1.Merged(), nil) {
		t.Fatalf("docs1 project merge lost concurrent write: %+v", docs1.Merged().Sagittarius)
	}
	if docs2.Merged().Sagittarius.DefaultMode != "plan" || !config.ScriptToolEnabled(docs2.Merged(), nil) {
		t.Fatalf("docs2 project merge lost concurrent write: %+v", docs2.Merged().Sagittarius)
	}

	err = docs1.MutateProjectIfVersion(initialProjVer, func(project, _ *config.Settings) error {
		project.Sagittarius.DefaultMode = "ask"
		return nil
	})
	if !errors.Is(err, config.ErrSettingsConflict) {
		t.Fatalf("MutateProjectIfVersion(stale) = %v, want ErrSettingsConflict", err)
	}
}

type failingProjectFS struct {
	err error
}

func (f *failingProjectFS) ReadFile(string) ([]byte, error)             { return nil, f.err }
func (f *failingProjectFS) WriteFile(string, []byte, fs.FileMode) error { return f.err }
func (f *failingProjectFS) MkdirAll(string, fs.FileMode) error          { return f.err }
func (f *failingProjectFS) Remove(string) error                         { return f.err }
func (f *failingProjectFS) Rename(string, string) error                 { return f.err }

func TestProjectStoreSetProjectFSResetAndReload(t *testing.T) {
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())

	repo := t.TempDir()
	localSettingsPath := config.ResolveProjectSettingsPath(repo)
	if err := os.MkdirAll(filepath.Dir(localSettingsPath), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(localSettingsPath, []byte(`{"sagittarius":{"defaultMode":"ask"}}`), 0o600); err != nil {
		t.Fatalf("WriteFile local: %v", err)
	}

	// Start with an unreadable ProjectFS (modeling EACCES before a sudo lease is attached).
	unreadable := &failingProjectFS{err: fs.ErrPermission}
	ps, err := config.NewProjectStoreWithFS(repo, repo, unreadable)
	if err != nil {
		t.Fatalf("NewProjectStoreWithFS: %v", err)
	}
	if snap, _ := ps.Snapshot(); snap != nil {
		t.Fatalf("expected nil snapshot on EACCES initial load, got %+v", snap)
	}
	if ps.ProjectFS() != unreadable {
		t.Fatal("ProjectFS() did not return initial ProjectFS")
	}

	var events atomic.Int64
	unsub := ps.Subscribe(func(config.ChangeEvent) {
		events.Add(1)
	})
	defer unsub()

	// Transition to a readable ProjectFS (modeling attaching a LocalSudoLease):
	// store must reload off-lock and publish the newly readable project settings.
	sudoFS := newMemProjectFS()
	sudoFS.files[filepath.Clean(localSettingsPath)] = []byte(`{"sagittarius":{"defaultMode":"plan"}}`)
	ps.SetProjectFS(sudoFS)

	if ps.ProjectFS() != sudoFS {
		t.Fatal("ProjectFS() did not update to sudoFS")
	}
	snap, ver := ps.Snapshot()
	if snap == nil || snap.Sagittarius == nil || snap.Sagittarius.DefaultMode != "plan" {
		t.Fatalf("after SetProjectFS(sudoFS), snapshot = %+v, want defaultMode=plan", snap)
	}
	if ver < 2 {
		t.Fatalf("version = %d, want >= 2 after ProjectFS reload", ver)
	}

	// Setting the exact same ProjectFS again must be a no-op (no spurious reload/event).
	prevVer := ver
	prevEvents := events.Load()
	ps.SetProjectFS(sudoFS)
	if _, gotVer := ps.Snapshot(); gotVer != prevVer {
		t.Fatalf("idempotent SetProjectFS bumped version %d -> %d", prevVer, gotVer)
	}
	if events.Load() != prevEvents {
		t.Fatalf("idempotent SetProjectFS emitted ChangeEvent (%d -> %d)", prevEvents, events.Load())
	}

	// Transitioning back to nil (disabling sudo -u) must clear p.projectFS and
	// reload from the local OS filesystem instead of keeping sudoFS pinned.
	ps.SetProjectFS(nil)
	if ps.ProjectFS() != nil {
		t.Fatalf("ProjectFS() after SetProjectFS(nil) = %#v, want nil", ps.ProjectFS())
	}
	snap, _ = ps.Snapshot()
	if snap == nil || snap.Sagittarius == nil || snap.Sagittarius.DefaultMode != "ask" {
		t.Fatalf("after SetProjectFS(nil), snapshot = %+v, want local OS defaultMode=ask", snap)
	}
}

func TestProjectStoreReloadFromNilToReadableProjectFS(t *testing.T) {
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())

	// Local directory has no settings.json (or is unreadable to the local user).
	repo := t.TempDir()
	reg, err := config.NewStoreRegistry(nil)
	if err != nil {
		t.Fatalf("NewStoreRegistry: %v", err)
	}

	docs, release, err := reg.OpenDocuments(repo)
	if err != nil {
		t.Fatalf("OpenDocuments: %v", err)
	}
	defer release()

	if docs.Project != nil {
		t.Fatalf("expected nil initial project settings, got %+v", docs.Project)
	}

	// Attaching a readable ProjectFS via ProjectWithHost must transition nil -> pfs
	// and reload settings so existing subscribed Documents immediately see them.
	sudoFS := newMemProjectFS()
	settingsPath := config.ResolveProjectSettingsPath(repo)
	sudoFS.files[filepath.Clean(settingsPath)] = []byte(`{"sagittarius":{"defaultMode":"debug"}}`)

	ps, err := reg.ProjectWithHost(repo, repo, "", sudoFS)
	if err != nil {
		t.Fatalf("ProjectWithHost(sudoFS): %v", err)
	}
	if ps.ProjectFS() != sudoFS {
		t.Fatal("ProjectStore did not adopt sudoFS")
	}
	if got := docs.Merged().Sagittarius.DefaultMode; got != "debug" {
		t.Fatalf("subscribed Documents DefaultMode = %q, want debug", got)
	}

	// Opening a new Documents view with nil pfs must mirror the store's active ProjectFS.
	docs2, release2, err := reg.OpenDocumentsWithHost(repo, repo, "", nil)
	if err != nil {
		t.Fatalf("OpenDocumentsWithHost(nil): %v", err)
	}
	defer release2()
	if docs2.ProjectFS() != sudoFS {
		t.Fatalf("docs2.ProjectFS() = %#v, want mirrored sudoFS", docs2.ProjectFS())
	}
}

func TestStoreRegistryEvictProjectExactAndAlias(t *testing.T) {
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())

	realRepo := filepath.Join(t.TempDir(), "real-repo")
	if err := os.MkdirAll(realRepo, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	linkRepo := filepath.Join(t.TempDir(), "link-repo")
	if err := os.Symlink(realRepo, linkRepo); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	reg, err := config.NewStoreRegistry(nil)
	if err != nil {
		t.Fatalf("NewStoreRegistry: %v", err)
	}

	// 1. Exact eviction removes cached store so next lookup constructs a fresh one.
	pfsA := newMemProjectFS()
	settingsPath := config.ResolveProjectSettingsPath(realRepo)
	pfsA.files[filepath.Clean(settingsPath)] = []byte(`{"sagittarius":{"defaultMode":"plan"}}`)

	ps1, err := reg.ProjectWithHost(realRepo, realRepo, "", pfsA)
	if err != nil {
		t.Fatalf("ProjectWithHost 1: %v", err)
	}
	reg.EvictProject(realRepo)

	pfsB := newMemProjectFS()
	pfsB.files[filepath.Clean(settingsPath)] = []byte(`{"sagittarius":{"defaultMode":"debug"}}`)
	ps2, err := reg.ProjectWithHost(realRepo, realRepo, "", pfsB)
	if err != nil {
		t.Fatalf("ProjectWithHost 2: %v", err)
	}
	if ps1 == ps2 {
		t.Fatal("EvictProject(exact) returned same ProjectStore pointer")
	}
	if snap, _ := ps2.Snapshot(); snap == nil || snap.Sagittarius == nil || snap.Sagittarius.DefaultMode != "debug" {
		t.Fatalf("fresh ProjectStore snapshot = %+v, want defaultMode=debug", snap)
	}

	// 2. Alias eviction via symlink path removes the store cached under realRepo.
	reg.EvictProject(linkRepo + string(os.PathSeparator))

	ps3, err := reg.ProjectWithHost(realRepo, realRepo, "", nil)
	if err != nil {
		t.Fatalf("ProjectWithHost 3: %v", err)
	}
	if ps3 == ps2 {
		t.Fatal("EvictProject(symlink alias) did not evict cached store")
	}
	if ps3.ProjectFS() != nil {
		t.Fatalf("after eviction and nil pfs reload, ProjectFS() = %#v, want nil", ps3.ProjectFS())
	}
}

func TestGlobalStoreReloadsExternalEditsOnSnapshotAndMutate(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	gs, err := config.NewGlobalStore(nil)
	if err != nil {
		t.Fatalf("NewGlobalStore: %v", err)
	}
	settingsPath := gs.Loader().Path()

	if _, _, err := gs.Mutate(0, func(s *config.Settings) error {
		return s.SetUITheme("default")
	}); err != nil {
		t.Fatalf("initial Mutate: %v", err)
	}
	_, verAfterInit := gs.Snapshot()

	writeExternal := func(t *testing.T, raw string, bump time.Duration) {
		t.Helper()
		if err := os.WriteFile(settingsPath, []byte(raw), 0o600); err != nil {
			t.Fatalf("external WriteFile: %v", err)
		}
		future := time.Now().Add(bump)
		if err := os.Chtimes(settingsPath, future, future); err != nil {
			t.Fatalf("Chtimes: %v", err)
		}
	}

	// 1. External edit must be visible on Snapshot() with a bumped version.
	writeExternal(t, `{"ui":{"theme":"default"},"remoteHosts":{"ext-1":{"ssh":"alice@box1"}}}`, 2*time.Second)

	snap, verAfterExt := gs.Snapshot()
	if verAfterExt <= verAfterInit {
		t.Fatalf("Snapshot() version = %d, want > %d after external edit", verAfterExt, verAfterInit)
	}
	hosts, err := snap.RemoteHosts()
	if err != nil {
		t.Fatalf("RemoteHosts: %v", err)
	}
	if hosts["ext-1"].SSH != "alice@box1" {
		t.Fatalf("Snapshot() missed external remote host: %+v", hosts)
	}

	// 2. Second external edit before Mutate(0, ...) must NOT be clobbered.
	writeExternal(t, `{"ui":{"theme":"default"},"remoteHosts":{"ext-1":{"ssh":"alice@box1"},"ext-2":{"ssh":"bob@box2"}}}`, 4*time.Second)

	afterMut, _, err := gs.Mutate(0, func(s *config.Settings) error {
		return s.SetUITheme("greyscale")
	})
	if err != nil {
		t.Fatalf("Mutate after external edit: %v", err)
	}
	if afterMut.UI().Theme != "greyscale" {
		t.Fatalf("Mutate lost theme update: got %q", afterMut.UI().Theme)
	}
	mutHosts, err := afterMut.RemoteHosts()
	if err != nil {
		t.Fatalf("RemoteHosts after Mutate: %v", err)
	}
	if mutHosts["ext-2"].SSH != "bob@box2" {
		t.Fatalf("Mutate clobbered external host ext-2: %+v", mutHosts)
	}

	// 3. Optimistic locking (ifVersion != 0) must reject stale version after an external edit.
	_, preExtVer := gs.Snapshot()
	writeExternal(t, `{"ui":{"theme":"greyscale"},"remoteHosts":{"ext-3":{"ssh":"carol@box3"}}}`, 6*time.Second)
	if _, _, err := gs.Mutate(preExtVer, func(s *config.Settings) error {
		return s.SetUITheme("default")
	}); !errors.Is(err, config.ErrSettingsConflict) {
		t.Fatalf("Mutate(stale after external edit) = %v, want ErrSettingsConflict", err)
	}

	// 4. SetLoaderPath resets cached stat metadata so a populated target file reloads cleanly.
	altPath := filepath.Join(t.TempDir(), "alt-settings.json")
	if err := os.WriteFile(altPath, []byte(`{"ui":{"theme":"light"}}`), 0o600); err != nil {
		t.Fatalf("WriteFile alt: %v", err)
	}
	gs.SetLoaderPath(altPath)
	altSnap, _ := gs.Snapshot()
	if altSnap.UI().Theme != "light" {
		t.Fatalf("Snapshot after SetLoaderPath = %q, want light", altSnap.UI().Theme)
	}
}

func TestStoreRegistryEvictHostProjects(t *testing.T) {
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	reg, err := config.NewStoreRegistry(nil)
	if err != nil {
		t.Fatalf("NewStoreRegistry: %v", err)
	}

	pfs := newMemProjectFS()
	psA1, err := reg.ProjectWithHost("ssh://host-a/srv/app1", "/srv/app1", "host-a", pfs)
	if err != nil {
		t.Fatalf("ProjectWithHost host-a/app1: %v", err)
	}
	psA2, err := reg.ProjectWithHost("ssh://host-a/srv/app2", "/srv/app2", "host-a", pfs)
	if err != nil {
		t.Fatalf("ProjectWithHost host-a/app2: %v", err)
	}
	psOtherHost, err := reg.ProjectWithHost("ssh://host-a-extra/srv/app1", "/srv/app1", "host-a-extra", pfs)
	if err != nil {
		t.Fatalf("ProjectWithHost host-a-extra: %v", err)
	}
	localRepo := t.TempDir()
	psLocal, err := reg.Project(localRepo)
	if err != nil {
		t.Fatalf("Project local: %v", err)
	}

	reg.EvictHostProjects("host-a")

	gotA1, _ := reg.ProjectWithHost("ssh://host-a/srv/app1", "/srv/app1", "host-a", pfs)
	gotA2, _ := reg.ProjectWithHost("ssh://host-a/srv/app2", "/srv/app2", "host-a", pfs)
	gotOtherHost, _ := reg.ProjectWithHost("ssh://host-a-extra/srv/app1", "/srv/app1", "host-a-extra", pfs)
	gotLocal, _ := reg.Project(localRepo)

	if gotA1 == psA1 || gotA2 == psA2 {
		t.Fatal("EvictHostProjects(host-a) did not evict cached stores for host-a")
	}
	if gotOtherHost != psOtherHost {
		t.Fatal("EvictHostProjects(host-a) evicted unrelated host-a-extra")
	}
	if gotLocal != psLocal {
		t.Fatal("EvictHostProjects(host-a) evicted unrelated local project store")
	}
}

type fakePooledEntry struct {
	mu     sync.Mutex
	alive  bool
	reads  atomic.Int64
	files  map[string][]byte
	onRead func()
}

type fakePooledLease struct {
	entry *fakePooledEntry
}

var _ config.PooledProjectFS = (*fakePooledLease)(nil)

func (l *fakePooledLease) ProjectFSPoolEntry() (any, bool) {
	if l == nil || l.entry == nil {
		return nil, false
	}
	l.entry.mu.Lock()
	alive := l.entry.alive
	l.entry.mu.Unlock()
	if !alive {
		return nil, false
	}
	return l.entry, true
}

func (l *fakePooledLease) ReadFile(path string) ([]byte, error) {
	l.entry.reads.Add(1)
	if l.entry.onRead != nil {
		l.entry.onRead()
	}
	l.entry.mu.Lock()
	defer l.entry.mu.Unlock()
	b, ok := l.entry.files[filepath.Clean(path)]
	if !ok {
		return nil, fs.ErrNotExist
	}
	out := make([]byte, len(b))
	copy(out, b)
	return out, nil
}

func (l *fakePooledLease) WriteFile(path string, data []byte, _ fs.FileMode) error {
	l.entry.mu.Lock()
	defer l.entry.mu.Unlock()
	if l.entry.files == nil {
		l.entry.files = make(map[string][]byte)
	}
	cp := make([]byte, len(data))
	copy(cp, data)
	l.entry.files[filepath.Clean(path)] = cp
	return nil
}

func (l *fakePooledLease) MkdirAll(string, fs.FileMode) error { return nil }
func (l *fakePooledLease) Remove(path string) error {
	l.entry.mu.Lock()
	defer l.entry.mu.Unlock()
	delete(l.entry.files, filepath.Clean(path))
	return nil
}
func (l *fakePooledLease) Rename(oldPath, newPath string) error {
	l.entry.mu.Lock()
	defer l.entry.mu.Unlock()
	oldKey := filepath.Clean(oldPath)
	b, ok := l.entry.files[oldKey]
	if !ok {
		return fs.ErrNotExist
	}
	l.entry.files[filepath.Clean(newPath)] = b
	delete(l.entry.files, oldKey)
	return nil
}

func TestProjectStorePooledProjectFSSiblingLeasesNoReloadOrEvent(t *testing.T) {
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())

	t.Run("existing settings file", func(t *testing.T) {
		reg, err := config.NewStoreRegistry(nil)
		if err != nil {
			t.Fatalf("NewStoreRegistry: %v", err)
		}
		settingsPath := config.ResolveProjectSettingsPath("/srv/app")
		entry1 := &fakePooledEntry{
			alive: true,
			files: map[string][]byte{
				filepath.Clean(settingsPath): []byte(`{"sagittarius":{"defaultMode":"plan"}}`),
			},
		}
		lease1 := &fakePooledLease{entry: entry1}
		ps, err := reg.ProjectWithHost("ssh://spark1/srv/app", "/srv/app", "spark1", lease1)
		if err != nil {
			t.Fatalf("ProjectWithHost initial: %v", err)
		}
		if got := entry1.reads.Load(); got != 1 {
			t.Fatalf("initial reads = %d, want 1", got)
		}

		var events atomic.Int64
		unsub := reg.Subscribe(func(ev config.ChangeEvent) {
			if ev.Scope == config.ScopeProject {
				events.Add(1)
			}
		})
		defer unsub()

		// Sibling lease wrapping the same live pool entry must be a pure no-op:
		// zero remote reads, zero version bump, zero ChangeEvent.
		lease2 := &fakePooledLease{entry: entry1}
		ps2, err := reg.ProjectWithHost("ssh://spark1/srv/app", "/srv/app", "spark1", lease2)
		if err != nil {
			t.Fatalf("ProjectWithHost sibling: %v", err)
		}
		if ps2 != ps {
			t.Fatal("ProjectWithHost returned different ProjectStore instance")
		}
		if got := entry1.reads.Load(); got != 1 {
			t.Fatalf("sibling lease triggered ReadFile (%d reads, want 1)", got)
		}
		if _, ver := ps.Snapshot(); ver != 1 {
			t.Fatalf("sibling lease bumped version to %d, want 1", ver)
		}
		if got := events.Load(); got != 0 {
			t.Fatalf("sibling lease emitted %d ChangeEvents, want 0", got)
		}

		// When entry1 closes (refs == 0), a fresh entry2 with identical settings
		// replaces ProjectFS cleanly without bumping version or firing ChangeEvent.
		entry1.mu.Lock()
		entry1.alive = false
		entry1.mu.Unlock()

		entry2 := &fakePooledEntry{
			alive: true,
			files: map[string][]byte{
				filepath.Clean(settingsPath): []byte(`{ "sagittarius": { "defaultMode": "plan" } }`),
			},
		}
		lease3 := &fakePooledLease{entry: entry2}
		if _, err := reg.ProjectWithHost("ssh://spark1/srv/app", "/srv/app", "spark1", lease3); err != nil {
			t.Fatalf("ProjectWithHost reconnect identical: %v", err)
		}
		if ps.ProjectFS() != lease3 {
			t.Fatal("dead pool entry was not replaced by fresh lease3")
		}
		if got := entry2.reads.Load(); got != 1 {
			t.Fatalf("reconnect reads = %d, want 1", got)
		}
		if _, ver := ps.Snapshot(); ver != 1 {
			t.Fatalf("identical reconnect bumped version to %d, want 1", ver)
		}
		if got := events.Load(); got != 0 {
			t.Fatalf("identical reconnect emitted %d ChangeEvents, want 0", got)
		}

		// When a new entry serves changed settings, version increments and 1 event fires.
		entry2.mu.Lock()
		entry2.alive = false
		entry2.mu.Unlock()

		entry3 := &fakePooledEntry{
			alive: true,
			files: map[string][]byte{
				filepath.Clean(settingsPath): []byte(`{"sagittarius":{"defaultMode":"debug"}}`),
			},
		}
		lease4 := &fakePooledLease{entry: entry3}
		if _, err := reg.ProjectWithHost("ssh://spark1/srv/app", "/srv/app", "spark1", lease4); err != nil {
			t.Fatalf("ProjectWithHost reconnect changed: %v", err)
		}
		snap, ver := ps.Snapshot()
		if snap == nil || snap.Sagittarius == nil || snap.Sagittarius.DefaultMode != "debug" {
			t.Fatalf("reloaded snapshot = %+v, want defaultMode=debug", snap)
		}
		if ver != 2 {
			t.Fatalf("changed reconnect version = %d, want 2", ver)
		}
		if got := events.Load(); got != 1 {
			t.Fatalf("changed reconnect emitted %d ChangeEvents, want 1", got)
		}
	})

	t.Run("absent settings file nil to nil", func(t *testing.T) {
		reg, err := config.NewStoreRegistry(nil)
		if err != nil {
			t.Fatalf("NewStoreRegistry: %v", err)
		}
		entry1 := &fakePooledEntry{alive: true, files: map[string][]byte{}}
		ps, err := reg.ProjectWithHost("ssh://spark1/srv/empty", "/srv/empty", "spark1", &fakePooledLease{entry: entry1})
		if err != nil {
			t.Fatalf("ProjectWithHost initial: %v", err)
		}
		var events atomic.Int64
		unsub := reg.Subscribe(func(ev config.ChangeEvent) {
			if ev.Scope == config.ScopeProject {
				events.Add(1)
			}
		})
		defer unsub()

		entry1.mu.Lock()
		entry1.alive = false
		entry1.mu.Unlock()

		entry2 := &fakePooledEntry{alive: true, files: map[string][]byte{}}
		lease2 := &fakePooledLease{entry: entry2}
		if _, err := reg.ProjectWithHost("ssh://spark1/srv/empty", "/srv/empty", "spark1", lease2); err != nil {
			t.Fatalf("ProjectWithHost nil->nil: %v", err)
		}
		if ps.ProjectFS() != lease2 {
			t.Fatal("dead pool entry was not replaced for empty workspace")
		}
		if snap, ver := ps.Snapshot(); snap != nil || ver != 1 {
			t.Fatalf("nil->nil snapshot=%+v ver=%d, want nil, 1", snap, ver)
		}
		if got := events.Load(); got != 0 {
			t.Fatalf("nil->nil reload emitted %d ChangeEvents, want 0", got)
		}
	})
}

func TestProjectStoreSetProjectFSConcurrentWaitersSeeLoadedSnapshot(t *testing.T) {
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())

	repo := t.TempDir()
	reg, err := config.NewStoreRegistry(nil)
	if err != nil {
		t.Fatalf("NewStoreRegistry: %v", err)
	}
	// Seed store with local nil snapshot first.
	if _, err := reg.Project(repo); err != nil {
		t.Fatalf("initial Project: %v", err)
	}

	readStarted := make(chan struct{})
	releaseRead := make(chan struct{})
	settingsPath := config.ResolveProjectSettingsPath(repo)
	entry := &fakePooledEntry{
		alive: true,
		files: map[string][]byte{
			filepath.Clean(settingsPath): []byte(`{"sagittarius":{"defaultMode":"plan"}}`),
		},
		onRead: func() {
			close(readStarted)
			<-releaseRead
		},
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if _, err := reg.ProjectWithHost(repo, repo, "", &fakePooledLease{entry: entry}); err != nil {
			t.Errorf("goroutine 1 ProjectWithHost: %v", err)
		}
	}()

	<-readStarted

	// Concurrent caller using a sibling lease on the same live entry must wait
	// for goroutine 1's off-lock load rather than observing a stale nil snapshot.
	gotModeCh := make(chan string, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		docs, rel, err := reg.OpenDocumentsWithHost(repo, repo, "", &fakePooledLease{entry: entry})
		if err != nil {
			t.Errorf("goroutine 2 OpenDocumentsWithHost: %v", err)
			return
		}
		defer rel()
		mode := ""
		if m := docs.Merged(); m != nil && m.Sagittarius != nil {
			mode = m.Sagittarius.DefaultMode
		}
		gotModeCh <- mode
	}()

	// Give goroutine 2 time to enter SetProjectFS and block on fsLoading.
	select {
	case m := <-gotModeCh:
		t.Fatalf("goroutine 2 returned prematurely before load finished with mode %q", m)
	case <-time.After(30 * time.Millisecond):
	}

	close(releaseRead)
	wg.Wait()

	if got := <-gotModeCh; got != "plan" {
		t.Fatalf("goroutine 2 observed merged defaultMode=%q, want plan", got)
	}
	if reads := entry.reads.Load(); reads != 1 {
		t.Fatalf("concurrent sibling callers performed %d reads, want 1", reads)
	}
}
