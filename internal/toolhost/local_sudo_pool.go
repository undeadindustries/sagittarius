package toolhost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/symbols"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

type localSudoKey struct {
	root      string
	runAsUser string
}

type localSudoEntry struct {
	key     localSudoKey
	ready   chan struct{}
	refs    int
	evicted bool

	host    *RemoteHost
	closer  io.Closer
	dialErr error

	closeOnce sync.Once
}

func (e *localSudoEntry) closeTransport() {
	<-e.ready
	e.closeOnce.Do(func() {
		if e.host != nil {
			_ = e.host.Close()
		}
		if e.closer != nil {
			_ = e.closer.Close()
		}
	})
}

func (e *localSudoEntry) isReadyAndDead() bool {
	select {
	case <-e.ready:
	default:
		return false
	}
	if e.dialErr != nil || e.host == nil {
		return true
	}
	select {
	case <-e.host.Done():
		return true
	default:
		return false
	}
}

// LocalSudoPool manages refcounted local `sudo -n -u <user> sagittarius proxy`
// ToolHost processes keyed by (cleanRoot, runAsUser) so sessions, fs/* calls,
// and terminals in an elevated local workspace share one proxy without spawning
// a sudo child per RPC.
type LocalSudoPool struct {
	dialFn func(ctx context.Context, root, runAsUser string, policy protocol.HostPolicy) (*RemoteHost, io.Closer, error)

	mu      sync.Mutex
	entries map[localSudoKey]*localSudoEntry
	closed  bool
}

// NewLocalSudoPool constructs an empty LocalSudoPool.
func NewLocalSudoPool() *LocalSudoPool {
	return &LocalSudoPool{
		dialFn:  startLocalSudoProxy,
		entries: make(map[localSudoKey]*localSudoEntry),
	}
}

// Acquire returns a refcounted LocalSudoLease implementing tools.Host for
// (root, runAsUser). Callers must call Lease.Release when finished.
func (p *LocalSudoPool) Acquire(ctx context.Context, root, runAsUser string, policy protocol.HostPolicy) (*LocalSudoLease, error) {
	if p == nil {
		return nil, errors.New("local sudo pool is nil")
	}
	cleanUser, err := config.ValidateRunAsUser(runAsUser)
	if err != nil {
		return nil, fmt.Errorf("acquire local sudo host: %w", err)
	}
	if cleanUser == "" {
		return nil, errors.New("acquire local sudo host: runAsUser is required")
	}
	trimmedRoot := strings.TrimSpace(root)
	if trimmedRoot == "" || !filepath.IsAbs(trimmedRoot) {
		return nil, fmt.Errorf("acquire local sudo host: workspace root %q must be an absolute path", root)
	}
	logicalRoot := filepath.Clean(trimmedRoot)
	cleanRoot := canonicalLocalSudoRoot(logicalRoot)
	key := localSudoKey{root: cleanRoot, runAsUser: cleanUser}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, errors.New("local sudo pool is closed")
	}
	if existing, ok := p.entries[key]; ok {
		if existing.isReadyAndDead() {
			delete(p.entries, key)
		} else {
			existing.refs++
			p.mu.Unlock()
			select {
			case <-existing.ready:
			case <-ctx.Done():
				p.releaseEntry(existing)
				return nil, ctx.Err()
			}
			if existing.dialErr != nil {
				p.releaseEntry(existing)
				return nil, existing.dialErr
			}
			if existing.host == nil {
				p.releaseEntry(existing)
				return nil, ErrHostUnavailable
			}
			return &LocalSudoLease{pool: p, entry: existing, host: existing.host}, nil
		}
	}

	e := &localSudoEntry{
		key:   key,
		ready: make(chan struct{}),
		refs:  1,
	}
	p.entries[key] = e
	dial := p.dialFn
	if dial == nil {
		dial = startLocalSudoProxy
	}
	p.mu.Unlock()

	rh, closer, dialErr := dial(ctx, logicalRoot, cleanUser, policy)

	p.mu.Lock()
	e.host = rh
	e.closer = closer
	e.dialErr = dialErr
	close(e.ready)
	aborted := dialErr != nil || p.closed || e.evicted
	if aborted {
		if p.entries[key] == e {
			delete(p.entries, key)
		}
		e.refs--
	}
	p.mu.Unlock()

	if aborted {
		e.closeTransport()
		if dialErr != nil {
			return nil, dialErr
		}
		return nil, errors.New("local sudo proxy closed during startup")
	}
	return &LocalSudoLease{pool: p, entry: e, host: rh}, nil
}

// EvictRoot closes and removes all pooled sudo proxies targeting root across
// every runAsUser so switching elevation users forces a fresh connection.
func (p *LocalSudoPool) EvictRoot(root string) {
	if p == nil {
		return
	}
	cleanRoot := canonicalLocalSudoRoot(root)
	p.mu.Lock()
	var evicted []*localSudoEntry
	for k, e := range p.entries {
		if localSudoRootsMatch(k.root, cleanRoot) {
			e.evicted = true
			evicted = append(evicted, e)
			delete(p.entries, k)
		}
	}
	p.mu.Unlock()

	for _, e := range evicted {
		e.closeTransport()
	}
}

// canonicalLocalSudoRoot resolves symlinks on the deepest readable ancestor of
// p and re-attaches any remaining suffix. This ensures aliases like
// /var/tmp/locked/repo and /private/var/tmp/locked/repo collapse to one pool
// key even when an intermediate directory is 0700 and owned by runAsUser.
func canonicalLocalSudoRoot(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	clean := filepath.Clean(trimmed)
	if !filepath.IsAbs(clean) {
		return clean
	}
	var suffix []string
	cur := clean
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(suffix) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, suffix[i])
			}
			return filepath.Clean(resolved)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean
		}
		suffix = append(suffix, filepath.Base(cur))
		cur = parent
	}
}

func localSudoRootsMatch(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	ca := canonicalLocalSudoRoot(a)
	cb := canonicalLocalSudoRoot(b)
	if ca == cb {
		return true
	}
	ai, errA := os.Stat(ca)
	bi, errB := os.Stat(cb)
	return errA == nil && errB == nil && os.SameFile(ai, bi)
}

// Close shuts down all pooled local sudo proxies idempotently.
func (p *LocalSudoPool) Close() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	evicted := make([]*localSudoEntry, 0, len(p.entries))
	for k, e := range p.entries {
		e.evicted = true
		evicted = append(evicted, e)
		delete(p.entries, k)
	}
	p.mu.Unlock()

	for _, e := range evicted {
		e.closeTransport()
	}
	return nil
}

func (p *LocalSudoPool) releaseEntry(e *localSudoEntry) {
	p.mu.Lock()
	e.refs--
	shouldClose := e.refs <= 0
	if shouldClose && p.entries[e.key] == e {
		delete(p.entries, e.key)
	}
	p.mu.Unlock()

	if shouldClose {
		e.closeTransport()
	}
}

// LocalSudoLease is a refcounted tools.Host handle backed by a pooled local
// `sudo -n -u <user> sagittarius proxy` process.
type LocalSudoLease struct {
	pool        *LocalSudoPool
	entry       *localSudoEntry
	host        *RemoteHost
	releaseOnce sync.Once
}

var (
	_ tools.Host             = (*LocalSudoLease)(nil)
	_ tools.RangeReader      = (*LocalSudoLease)(nil)
	_ tools.StagedWriter     = (*LocalSudoLease)(nil)
	_ tools.Walker           = (*LocalSudoLease)(nil)
	_ tools.SymbolFinder     = (*LocalSudoLease)(nil)
	_ tools.ProcessProbe     = (*LocalSudoLease)(nil)
	_ config.PooledProjectFS = (*LocalSudoLease)(nil)
)

// ProjectFSPoolEntry reports the underlying sudo proxy entry and whether its
// transport remains live so config.ProjectStore treats sibling leases over the
// same pooled proxy as identical without re-reading project settings.
func (l *LocalSudoLease) ProjectFSPoolEntry() (any, bool) {
	if l == nil || l.pool == nil || l.entry == nil {
		return nil, false
	}
	l.pool.mu.Lock()
	inactive := l.entry.evicted || l.entry.refs <= 0
	l.pool.mu.Unlock()
	if inactive || l.entry.isReadyAndDead() {
		return nil, false
	}
	return l.entry, true
}

// Release decrements the pool reference count and shuts down the underlying
// proxy when the last lease on (root, runAsUser) releases.
func (l *LocalSudoLease) Release() {
	if l == nil || l.pool == nil || l.entry == nil {
		return
	}
	l.releaseOnce.Do(func() {
		l.pool.releaseEntry(l.entry)
	})
}

// HostDone returns a channel that closes when the underlying proxy stream
// terminates.
func (l *LocalSudoLease) HostDone() <-chan struct{} {
	if l == nil || l.host == nil {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	return l.host.Done()
}

func (l *LocalSudoLease) activeHost() (*RemoteHost, error) {
	if l == nil || l.host == nil {
		return nil, ErrHostUnavailable
	}
	return l.host, nil
}

func (l *LocalSudoLease) Info(ctx context.Context) (tools.HostInfo, error) {
	h, err := l.activeHost()
	if err != nil {
		return tools.HostInfo{}, err
	}
	return h.Info(ctx)
}

func (l *LocalSudoLease) Env(ctx context.Context) ([]string, error) {
	h, err := l.activeHost()
	if err != nil {
		return nil, err
	}
	return h.Env(ctx)
}

func (l *LocalSudoLease) LookPath(env []string, name string) (string, error) {
	h, err := l.activeHost()
	if err != nil {
		return "", err
	}
	return h.LookPath(env, name)
}

func (l *LocalSudoLease) ReadFile(path string) ([]byte, error) {
	h, err := l.activeHost()
	if err != nil {
		return nil, err
	}
	return h.ReadFile(path)
}

func (l *LocalSudoLease) ReadFileRange(path string, offset int64, length int) ([]byte, error) {
	h, err := l.activeHost()
	if err != nil {
		return nil, err
	}
	return h.ReadFileRange(path, offset, length)
}

func (l *LocalSudoLease) WriteFile(path string, data []byte, perm fs.FileMode) error {
	h, err := l.activeHost()
	if err != nil {
		return err
	}
	return h.WriteFile(path, data, perm)
}

func (l *LocalSudoLease) BeginStagedWrite(ctx context.Context, path string, perm fs.FileMode) (tools.StagedUpload, error) {
	h, err := l.activeHost()
	if err != nil {
		return nil, err
	}
	return h.BeginStagedWrite(ctx, path, perm)
}

func (l *LocalSudoLease) Stat(path string) (fs.FileInfo, error) {
	h, err := l.activeHost()
	if err != nil {
		return nil, err
	}
	return h.Stat(path)
}

func (l *LocalSudoLease) Lstat(path string) (fs.FileInfo, error) {
	h, err := l.activeHost()
	if err != nil {
		return nil, err
	}
	return h.Lstat(path)
}

func (l *LocalSudoLease) ReadDir(path string) ([]fs.DirEntry, error) {
	h, err := l.activeHost()
	if err != nil {
		return nil, err
	}
	return h.ReadDir(path)
}

func (l *LocalSudoLease) MkdirAll(path string, perm fs.FileMode) error {
	h, err := l.activeHost()
	if err != nil {
		return err
	}
	return h.MkdirAll(path, perm)
}

func (l *LocalSudoLease) Remove(path string) error {
	h, err := l.activeHost()
	if err != nil {
		return err
	}
	return h.Remove(path)
}

func (l *LocalSudoLease) Rename(oldPath, newPath string) error {
	h, err := l.activeHost()
	if err != nil {
		return err
	}
	return h.Rename(oldPath, newPath)
}

func (l *LocalSudoLease) EvalSymlinks(path string) (string, error) {
	h, err := l.activeHost()
	if err != nil {
		return "", err
	}
	return h.EvalSymlinks(path)
}

func (l *LocalSudoLease) WalkFiles(ctx context.Context, root string, skipDirs map[string]bool, maxEntries int) ([]string, error) {
	h, err := l.activeHost()
	if err != nil {
		return nil, err
	}
	return h.WalkFiles(ctx, root, skipDirs, maxEntries)
}

func (l *LocalSudoLease) FindSymbols(ctx context.Context, searchPath, symbolQuery, kind string, maxResults int) (int, []symbols.Tag, bool, error) {
	h, err := l.activeHost()
	if err != nil {
		return 0, nil, false, err
	}
	return h.FindSymbols(ctx, searchPath, symbolQuery, kind, maxResults)
}

func (l *LocalSudoLease) ProcessAlive(pid int) bool {
	h, err := l.activeHost()
	if err != nil {
		return false
	}
	return h.ProcessAlive(pid)
}

func (l *LocalSudoLease) KillProcess(pid, pgid int) error {
	h, err := l.activeHost()
	if err != nil {
		return err
	}
	return h.KillProcess(pid, pgid)
}

func (l *LocalSudoLease) Command(ctx context.Context, spec tools.ProcessSpec) (tools.Process, error) {
	h, err := l.activeHost()
	if err != nil {
		return nil, err
	}
	return h.Command(ctx, spec)
}

func (l *LocalSudoLease) StartPTY(ctx context.Context, spec tools.ProcessSpec) (tools.PTYProcess, error) {
	h, err := l.activeHost()
	if err != nil {
		return nil, err
	}
	return h.StartPTY(ctx, spec)
}

// SupportsFSWatch reports whether the elevated local proxy supports host/fs.watch.
func (l *LocalSudoLease) SupportsFSWatch() bool {
	h, err := l.activeHost()
	if err != nil {
		return false
	}
	return h.SupportsFSWatch()
}

// WatchFS configures workspace-confined fsnotify targets on the elevated local proxy.
func (l *LocalSudoLease) WatchFS(ctx context.Context, params protocol.HostFSWatchParams) (protocol.HostFSWatchResult, error) {
	h, err := l.activeHost()
	if err != nil {
		return protocol.HostFSWatchResult{}, err
	}
	return h.WatchFS(ctx, params)
}

// UnwatchFS clears active fsnotify targets on the elevated local proxy.
func (l *LocalSudoLease) UnwatchFS(ctx context.Context) error {
	h, err := l.activeHost()
	if err != nil {
		return err
	}
	return h.UnwatchFS(ctx)
}

// SetFSWatchHandler registers or clears the callback receiving host/fs.changed events.
func (l *LocalSudoLease) SetFSWatchHandler(fn func(protocol.HostEvent)) {
	h, err := l.activeHost()
	if err != nil {
		return
	}
	h.SetFSWatchHandler(fn)
}
