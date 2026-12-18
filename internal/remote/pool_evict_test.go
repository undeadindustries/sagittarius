package remote

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
)

func TestPoolEvictHostClosesMatchingEntriesAndStopsReconnectLoop(t *testing.T) {
	// Safe no-ops on nil pool or blank host ID.
	var nilPool *Pool
	nilPool.EvictHost("host-a")

	p := NewPool(PoolOptions{})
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

	if runtime.GOOS == "windows" {
		return
	}

	// Verify EvictHost promptly terminates an active reconnectLoop and prevents
	// subsequent redials.
	tmp := t.TempDir()
	dialCountFile := filepath.Join(tmp, "dials.log")
	fakeSSH := filepath.Join(tmp, "fail-ssh")
	script := "#!/bin/sh\necho dial >> " + dialCountFile + "\nexit 255\n"
	if err := os.WriteFile(fakeSSH, []byte(script), 0o755); err != nil {
		t.Fatalf("write fail-ssh: %v", err)
	}

	p2 := NewPool(PoolOptions{
		BatchMode:             true,
		SSHBinary:             fakeSSH,
		InitialReconnectDelay: 30 * time.Second,
		MaxReconnectDelay:     30 * time.Second,
		MaxReconnectAttempts:  5,
	})
	defer func() { _ = p2.Close() }()

	noCM := false
	reconnEntry := &poolEntry{
		pool:         p2,
		key:          poolKey("iap-host", "/srv/repo", ""),
		hostID:       "iap-host",
		root:         "/srv/repo",
		profile:      config.RemoteHostProfile{SSH: "dev@iap-host", ControlMaster: &noCM},
		state:        StateReconnecting,
		reconnecting: true,
		closedCh:     make(chan struct{}),
		wakeCh:       make(chan struct{}, 1),
		refs:         1,
	}
	reconnEntry.cond = sync.NewCond(&reconnEntry.mu)
	p2.entries[reconnEntry.key] = reconnEntry

	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		reconnEntry.reconnectLoop()
	}()

	// Wait until attempt 1 has actually dialed once before evicting.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(dialCountFile); err == nil && len(b) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	start := time.Now()
	p2.EvictHost("iap-host")

	select {
	case <-loopDone:
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("EvictHost took %v to stop reconnectLoop", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("reconnectLoop did not exit promptly after EvictHost")
	}

	afterEvict, err := os.ReadFile(dialCountFile)
	if err != nil {
		t.Fatalf("read dial log: %v", err)
	}
	dials := 0
	for _, b := range afterEvict {
		if b == '\n' {
			dials++
		}
	}
	if dials != 1 {
		t.Fatalf("dial count = %d, want 1 (must not redial after EvictHost)", dials)
	}
}
