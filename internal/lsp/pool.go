package lsp

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/undeadindustries/sagittarius/internal/diagnostics"
)

// PoolOptions configures an LSP client Pool.
type PoolOptions struct {
	Env          []string
	StartProcess StartProcessFunc
	ReadFile     ReadFileFunc
	MaxClients   int
}

// Pool manages a collection of LSP clients, keyed by root directory and command.
type Pool struct {
	mu           sync.Mutex
	closed       bool
	closeWg      sync.WaitGroup
	clients      map[string]*poolEntry
	env          []string
	startProcess StartProcessFunc
	readFile     ReadFileFunc

	// MaxClients limits how many language servers we keep alive.
	MaxClients int
}

// poolEntry tracks one pooled client's lifecycle. ready is closed once client
// (and possibly err) have been set, so concurrent callers requesting the same
// key can wait for the in-flight Start instead of racing to start their own.
type poolEntry struct {
	client *Client
	err    error
	ready  chan struct{}
	last   time.Time
}

// NewPool creates a new LSP client pool.
func NewPool() *Pool {
	return NewPoolWithEnv(nil)
}

// NewPoolWithEnv creates an LSP client pool whose spawned language servers
// inherit env (or os.Environ() when env is nil).
func NewPoolWithEnv(env []string) *Pool {
	return NewPoolWithOptions(PoolOptions{Env: env})
}

// NewPoolWithOptions creates an LSP client pool with custom process and file hooks.
func NewPoolWithOptions(opts PoolOptions) *Pool {
	maxClients := opts.MaxClients
	if maxClients <= 0 {
		maxClients = 3
	}
	return &Pool{
		clients:      make(map[string]*poolEntry),
		env:          slices.Clone(opts.Env),
		startProcess: opts.StartProcess,
		readFile:     opts.ReadFile,
		MaxClients:   maxClients,
	}
}

// GetOrCreate returns an existing client or starts a new one. The server
// process is started off the pool mutex so a slow `initialize` handshake for
// one language never blocks lookups/starts for another.
func (p *Pool) GetOrCreate(ctx context.Context, rootDir string, spec *diagnostics.ServerSpec) (*Client, error) {
	if spec == nil || spec.Command == "" {
		return nil, fmt.Errorf("invalid server spec")
	}

	key := fmt.Sprintf("%s:%s", spec.Command, rootDir)

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, ErrServerClosed
	}
	if entry, ok := p.clients[key]; ok {
		entry.last = time.Now()
		p.mu.Unlock()
		select {
		case <-entry.ready:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if entry.err == nil && entry.client != nil && entry.client.Alive() {
			return entry.client, nil
		}
		// Evict a dead or failed pooled server so the next attempt respawns cleanly.
		var evicted *Client
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return nil, ErrServerClosed
		}
		if p.clients[key] == entry {
			delete(p.clients, key)
			evicted = entry.client
		}
		if evicted != nil {
			p.closeWg.Go(func() {
				if err := evicted.Close(); err != nil {
					slog.Debug("lsp pool: close evicted dead client", slog.String("key", key), slog.Any("error", err))
				}
			})
		}
	}

	if len(p.clients) >= p.MaxClients {
		p.evictOldestReadyLocked()
	}

	entry := &poolEntry{ready: make(chan struct{}), last: time.Now()}
	p.clients[key] = entry
	cOpts := ClientOptions{
		Env:          p.env,
		StartProcess: p.startProcess,
		ReadFile:     p.readFile,
	}
	p.mu.Unlock()

	client, err := StartWithOptions(ctx, rootDir, cOpts, spec.Command, spec.Args...)
	entry.client, entry.err = client, err
	close(entry.ready)

	if err != nil {
		p.mu.Lock()
		if p.clients[key] == entry {
			delete(p.clients, key)
		}
		p.mu.Unlock()
		return nil, err
	}

	p.mu.Lock()
	if p.closed {
		delete(p.clients, key)
		p.mu.Unlock()
		_ = client.Close()
		return nil, ErrServerClosed
	}
	p.mu.Unlock()

	return client, nil
}

// evictOldestReadyLocked closes and removes the least-recently-used client
// that has finished starting, to stay under MaxClients. Entries still
// starting are skipped so eviction never races a concurrent Start. p.mu must
// be held by the caller.
func (p *Pool) evictOldestReadyLocked() {
	var oldestKey string
	var oldestTime time.Time
	first := true
	for k, v := range p.clients {
		select {
		case <-v.ready:
		default:
			continue // still starting; never evict
		}
		if first || v.last.Before(oldestTime) {
			oldestKey = k
			oldestTime = v.last
			first = false
		}
	}
	if oldestKey != "" {
		old := p.clients[oldestKey].client
		delete(p.clients, oldestKey)
		if old != nil {
			p.closeWg.Go(func() {
				if err := old.Close(); err != nil {
					slog.Debug("lsp: close evicted client", "error", err)
				}
			})
		}
	}
}

// Close shuts down all managed clients and waits for in-flight shutdowns to finish.
func (p *Pool) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	entries := make([]*poolEntry, 0, len(p.clients))
	for k, entry := range p.clients {
		entries = append(entries, entry)
		delete(p.clients, k)
	}
	for _, entry := range entries {
		p.closeWg.Go(func() {
			<-entry.ready
			if entry.client != nil {
				if err := entry.client.Close(); err != nil {
					slog.Debug("lsp: close pooled client", "error", err)
				}
			}
		})
	}
	p.mu.Unlock()
	p.closeWg.Wait()
}

// PoolDiagnoser implements diagnostics.Diagnoser by resolving the correct
// server from the pool for each file's language during the collection run. It
// allows the collector to abstract away LSP client lifecycles while still
// having the pool start and query the right servers.
type PoolDiagnoser struct {
	pool *Pool
}

// NewPoolDiagnoser builds a PoolDiagnoser backed by pool. The workspace/module
// root is supplied per call to Diagnostics, not fixed at construction, so one
// PoolDiagnoser can serve a Collect run spanning multiple nested modules.
func NewPoolDiagnoser(pool *Pool) *PoolDiagnoser {
	return &PoolDiagnoser{pool: pool}
}

// Diagnostics implements diagnostics.Diagnoser.
func (p *PoolDiagnoser) Diagnostics(ctx context.Context, root string, absPaths []string) ([]diagnostics.Finding, error) {
	// First group paths by language so we can query the right server.
	type serverGroup struct {
		spec  *diagnostics.ServerSpec
		paths []string
	}

	groups := make(map[string]*serverGroup)

	for _, path := range absPaths {
		lang := diagnostics.FindLanguage(path)
		if lang == nil || lang.Server == nil {
			continue
		}

		key := lang.Server.Command
		if g, ok := groups[key]; ok {
			g.paths = append(g.paths, path)
		} else {
			groups[key] = &serverGroup{
				spec:  lang.Server,
				paths: []string{path},
			}
		}
	}

	var allFindings []diagnostics.Finding
	var firstErr error

	for _, g := range groups {
		client, err := p.pool.GetOrCreate(ctx, root, g.spec)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}

		findings, err := client.Diagnostics(ctx, g.paths)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}

		allFindings = append(allFindings, findings...)
	}

	return allFindings, firstErr
}
