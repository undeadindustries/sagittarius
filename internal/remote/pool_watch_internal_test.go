package remote

import (
	"context"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/toolhost"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// newInProcessWatchEntry builds a ready poolEntry backed by a real in-process
// `sagittarius proxy` ToolHost over net.Pipe, so the fs.watch serialization
// tests exercise the genuine RPC path without SSH.
func newInProcessWatchEntry(t *testing.T) (*poolEntry, *toolhost.RemoteHost) {
	t.Helper()
	root := t.TempDir()
	srv, err := toolhost.NewServer(toolhost.ServerOptions{
		Root:        root,
		HomeDir:     t.TempDir(),
		BaseEnv:     []string{"PATH=/usr/bin:/bin"},
		HostVersion: "v2.0.0-test",
	})
	if err != nil {
		t.Fatalf("toolhost.NewServer: %v", err)
	}
	serverSide, clientSide := net.Pipe()
	serveCtx, cancelServe := context.WithCancel(context.Background())
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		// Serve returns when the pipe closes at cleanup; its error is
		// irrelevant to these tests.
		_ = srv.Serve(serveCtx, serverSide)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rh, err := toolhost.Connect(ctx, clientSide, toolhost.RemoteOptions{HostID: "spark1", ClientVersion: "v2.0.0-test"})
	if err != nil {
		cancelServe()
		t.Fatalf("toolhost.Connect: %v", err)
	}
	if !rh.SupportsFSWatch() {
		cancelServe()
		t.Skip("in-process proxy does not advertise fs.watch")
	}
	t.Cleanup(func() {
		_ = rh.Close()
		cancelServe()
		_ = serverSide.Close()
		<-serveDone
		_ = srv.Close()
	})

	p := NewPool(PoolOptions{})
	e := &poolEntry{
		pool:     p,
		key:      poolKey("spark1", root, ""),
		hostID:   "spark1",
		root:     root,
		state:    StateReady,
		host:     rh,
		closedCh: make(chan struct{}),
		refs:     1,
	}
	e.cond = sync.NewCond(&e.mu)
	return e, rh
}

func (e *poolEntry) snapshotWatchTargets() *protocol.HostFSWatchParams {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.watchTargets == nil {
		return nil
	}
	cp := cloneHostFSWatchParams(*e.watchTargets)
	return &cp
}

// TestReapplyFSWatchHonoursCurrentTargets verifies the reconnect re-apply only
// fires for the live host with non-nil remembered targets.
func TestReapplyFSWatchHonoursCurrentTargets(t *testing.T) {
	tests := []struct {
		name         string
		setup        func(t *testing.T, l *Lease)
		staleHost    bool
		wantOverflow bool
	}{
		{
			name: "targets set reapplies",
			setup: func(t *testing.T, l *Lease) {
				if _, err := l.WatchFS(context.Background(), protocol.HostFSWatchParams{Dirs: []string{""}}); err != nil {
					t.Fatalf("WatchFS: %v", err)
				}
			},
			wantOverflow: true,
		},
		{
			name: "unwatched skips",
			setup: func(t *testing.T, l *Lease) {
				if _, err := l.WatchFS(context.Background(), protocol.HostFSWatchParams{Dirs: []string{""}}); err != nil {
					t.Fatalf("WatchFS: %v", err)
				}
				if err := l.UnwatchFS(context.Background()); err != nil {
					t.Fatalf("UnwatchFS: %v", err)
				}
			},
		},
		{
			name: "superseded host skips",
			setup: func(t *testing.T, l *Lease) {
				if _, err := l.WatchFS(context.Background(), protocol.HostFSWatchParams{Dirs: []string{""}}); err != nil {
					t.Fatalf("WatchFS: %v", err)
				}
			},
			staleHost: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e, rh := newInProcessWatchEntry(t)
			l := &Lease{entry: e}
			tc.setup(t, l)

			var overflows atomic.Int32
			unsub := l.SubscribeFSWatch(func(ev protocol.HostEvent) {
				if ev.Overflow {
					overflows.Add(1)
				}
			})
			defer unsub()

			target := rh
			if tc.staleHost {
				e.mu.Lock()
				e.host = nil // a newer reconnect replaced rh
				e.mu.Unlock()
			}
			e.reapplyFSWatchAfterReconnect(target)

			if got := overflows.Load() > 0; got != tc.wantOverflow {
				t.Fatalf("catch-up overflow dispatched = %v, want %v", got, tc.wantOverflow)
			}
		})
	}
}

// TestWatchFSSerializesWithReconnectReapply hammers Lease.WatchFS, UnwatchFS,
// and the reconnect re-apply concurrently (run with -race) and checks the
// remembered targets end up equal to the last caller-issued set.
func TestWatchFSSerializesWithReconnectReapply(t *testing.T) {
	e, rh := newInProcessWatchEntry(t)
	l := &Lease{entry: e}

	const workers = 4
	const iterations = 10
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range iterations {
				switch (w + i) % 3 {
				case 0:
					_, err := l.WatchFS(context.Background(), protocol.HostFSWatchParams{Dirs: []string{""}, WatchGit: i%2 == 0})
					if err != nil {
						t.Errorf("WatchFS: %v", err)
						return
					}
				case 1:
					if err := l.UnwatchFS(context.Background()); err != nil {
						t.Errorf("UnwatchFS: %v", err)
						return
					}
				default:
					e.reapplyFSWatchAfterReconnect(rh)
				}
			}
		}()
	}
	wg.Wait()

	final := protocol.HostFSWatchParams{Dirs: []string{"", "sub"}, Files: []string{"a.go"}, WatchGit: true}
	if _, err := l.WatchFS(context.Background(), final); err != nil {
		t.Fatalf("final WatchFS: %v", err)
	}
	e.reapplyFSWatchAfterReconnect(rh)
	got := e.snapshotWatchTargets()
	if got == nil || !slices.Equal(got.Dirs, final.Dirs) || !slices.Equal(got.Files, final.Files) || got.WatchGit != final.WatchGit {
		t.Fatalf("watchTargets = %+v, want %+v", got, final)
	}
}
