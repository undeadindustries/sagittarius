package daemon

import (
	"path/filepath"
	"sync"

	"github.com/undeadindustries/sagittarius/internal/lsp"
	"github.com/undeadindustries/sagittarius/internal/storage"
)

type refcountedPool struct {
	pool *lsp.Pool
	refs int
}

// projectLSPPools shares one *lsp.Pool across all live sessions bound to the
// same workspace root, closing the pool when its last session releases it.
type projectLSPPools struct {
	mu    sync.Mutex
	pools map[string]*refcountedPool
}

func newProjectLSPPools() *projectLSPPools {
	return &projectLSPPools{
		pools: make(map[string]*refcountedPool),
	}
}

func (m *projectLSPPools) Acquire(root string, env []string) (*lsp.Pool, func()) {
	clean := root
	if !storage.IsRemoteWorkspaceKey(root) {
		clean = filepath.Clean(root)
	}
	m.mu.Lock()
	entry, ok := m.pools[clean]
	if !ok {
		entry = &refcountedPool{pool: lsp.NewPoolWithEnv(env)}
		m.pools[clean] = entry
	}
	entry.refs++
	pool := entry.pool
	m.mu.Unlock()

	var once sync.Once
	release := func() {
		once.Do(func() {
			var toClose *lsp.Pool
			m.mu.Lock()
			if cur, exists := m.pools[clean]; exists && cur == entry {
				cur.refs--
				if cur.refs <= 0 {
					delete(m.pools, clean)
					toClose = cur.pool
				}
			}
			m.mu.Unlock()
			if toClose != nil {
				toClose.Close()
			}
		})
	}
	return pool, release
}

func (m *projectLSPPools) ActiveCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.pools)
}

func (m *projectLSPPools) CloseAll() {
	m.mu.Lock()
	var list []*lsp.Pool
	for k, e := range m.pools {
		delete(m.pools, k)
		if e.pool != nil {
			list = append(list, e.pool)
		}
	}
	m.mu.Unlock()
	for _, p := range list {
		p.Close()
	}
}
