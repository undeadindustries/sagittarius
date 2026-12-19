package remote

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/toolhost"
)

func TestPoolEvictHostClosesMatchingEntriesAndStopsReconnectLoop(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		// Safe no-ops on nil pool or blank host ID.
		var nilPool *Pool
		nilPool.EvictHost("host-a")

		p := NewPool(PoolOptions{})
		t.Cleanup(func() { _ = p.Close() })
		p.EvictHost("")
		p.EvictHost("   ")

		mkEntry := func(hostID, root, user string) *poolEntry {
			key := poolKey(hostID, root, user)
			e := &poolEntry{
				pool:      p,
				key:       key,
				hostID:    hostID,
				root:      CleanRemotePath(root),
				runAsUser: user,
				state:     StateReady,
				closedCh:  make(chan struct{}),
				wakeCh:    make(chan struct{}, 1),
				refs:      1,
			}
			e.cond = sync.NewCond(&e.mu)
			p.entries[key] = e
			return e
		}

		eA1 := mkEntry("host-a", "/srv/app1", "")
		eA2 := mkEntry("host-a", "/srv/app2", "appuser")
		eB := mkEntry("host-b", "/srv/app1", "")

		p.EvictHost("host-a")

		if !eA1.isClosed() || !eA2.isClosed() {
			t.Fatal("expected EvictHost(host-a) to close every entry for host-a")
		}
		if eB.isClosed() {
			t.Fatal("EvictHost(host-a) must not close unrelated host-b")
		}
		p.mu.Lock()
		remaining := len(p.entries)
		_, hasB := p.entries[eB.key]
		p.mu.Unlock()
		if remaining != 1 || !hasB {
			t.Fatalf("remaining entries = %d (hasB=%v), want 1 with host-b intact", remaining, hasB)
		}

		// Verify EvictHost promptly terminates an active reconnectLoop and prevents
		// subsequent redials.
		var dials atomic.Int32
		p2 := NewPool(PoolOptions{
			BatchMode:             true,
			InitialReconnectDelay: 30 * time.Second,
			MaxReconnectDelay:     30 * time.Second,
			MaxReconnectAttempts:  5,
		})
		p2.dialFunc = func(context.Context, *poolEntry) (*toolhost.RemoteHost, *SSHStream, error) {
			dials.Add(1)
			return nil, nil, errors.New("exit 255")
		}
		t.Cleanup(func() { _ = p2.Close() })

		reconnEntry := &poolEntry{
			pool:         p2,
			key:          poolKey("iap-host", "/srv/repo", ""),
			hostID:       "iap-host",
			root:         "/srv/repo",
			profile:      config.RemoteHostProfile{SSH: "dev@iap-host", ControlMaster: new(false)},
			state:        StateReconnecting,
			reconnecting: true,
			closedCh:     make(chan struct{}),
			wakeCh:       make(chan struct{}, 1),
			refs:         1,
		}
		reconnEntry.cond = sync.NewCond(&reconnEntry.mu)
		p2.entries[reconnEntry.key] = reconnEntry

		loopDone := make(chan struct{})
		reconnEntry.mu.Lock()
		reconnEntry.wg.Go(func() {
			defer close(loopDone)
			reconnEntry.reconnectLoop()
		})
		reconnEntry.mu.Unlock()

		// Wait until attempt 1 has failed and entered the 30s backoff select.
		synctest.Wait()
		if got := dials.Load(); got != 1 {
			t.Fatalf("dial count before EvictHost = %d, want 1", got)
		}

		start := time.Now()
		p2.EvictHost("iap-host")

		select {
		case <-loopDone:
			if elapsed := time.Since(start); elapsed != 0 {
				t.Fatalf("EvictHost advanced clock by %v waiting for reconnectLoop", elapsed)
			}
		default:
			t.Fatal("reconnectLoop did not exit before EvictHost returned")
		}

		if got := dials.Load(); got != 1 {
			t.Fatalf("dial count = %d, want 1 (must not redial after EvictHost)", got)
		}
	})
}
