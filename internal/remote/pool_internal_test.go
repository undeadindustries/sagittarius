package remote

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/toolhost"
)

func TestHostSnapshotDeterministicPriorityAndTieBreak(t *testing.T) {
	p := NewPool(PoolOptions{})
	p.entries[poolKey("spark1", "/home/rob", "")] = &poolEntry{
		pool:   p,
		hostID: "spark1",
		root:   "/home/rob",
		state:  StateReady,
	}
	p.entries[poolKey("spark1", "/home/rob/src", "")] = &poolEntry{
		pool:    p,
		hostID:  "spark1",
		root:    "/home/rob/src",
		state:   StateDown,
		lastErr: "connection refused",
	}
	p.entries[poolKey("5090s", "/srv/b", "")] = &poolEntry{
		pool:    p,
		hostID:  "5090s",
		root:    "/srv/b",
		state:   StateDown,
		lastErr: "err-b",
	}
	p.entries[poolKey("5090s", "/srv/a", "")] = &poolEntry{
		pool:    p,
		hostID:  "5090s",
		root:    "/srv/a",
		state:   StateDown,
		lastErr: "err-a",
	}

	// Run repeatedly to exercise randomized Go map iteration order.
	for i := range 50 {
		snap := p.HostSnapshot()
		if got := snap["spark1"]; got.State != StateDown || got.LastError != "connection refused" {
			t.Fatalf("iter %d: spark1 snapshot = %+v, want StateDown", i, got)
		}
		if got := snap["5090s"]; got.Root != "/srv/a" || got.LastError != "err-a" {
			t.Fatalf("iter %d: 5090s tie-break snapshot = %+v, want /srv/a", i, got)
		}
	}
}

func TestPoolCloseWakesSleepingReconnectLoopPromptly(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var dials atomic.Int32
		p := NewPool(PoolOptions{
			BatchMode:             true,
			InitialReconnectDelay: 30 * time.Second,
			MaxReconnectDelay:     30 * time.Second,
			MaxReconnectAttempts:  5,
		})
		p.dialFunc = func(context.Context, *poolEntry) (*toolhost.RemoteHost, *SSHStream, error) {
			dials.Add(1)
			return nil, nil, errors.New("exit 255")
		}
		t.Cleanup(func() { _ = p.Close() })

		e := &poolEntry{
			pool:     p,
			key:      poolKey("spark1", "/home/rob/src", ""),
			hostID:   "spark1",
			root:     "/home/rob/src",
			profile:  config.RemoteHostProfile{SSH: "rob@spark1", ControlMaster: new(false)},
			state:    StateReconnecting,
			closedCh: make(chan struct{}),
			refs:     1,
		}
		e.cond = sync.NewCond(&e.mu)
		p.entries[e.key] = e

		loopDone := make(chan struct{})
		e.mu.Lock()
		e.wg.Go(func() {
			defer close(loopDone)
			e.reconnectLoop()
		})
		e.mu.Unlock()

		// Let attempt 1 fail and block on the 30s backoff timer select.
		synctest.Wait()
		if got := dials.Load(); got != 1 {
			t.Fatalf("dial count before Close = %d, want 1", got)
		}

		start := time.Now()
		if err := p.Close(); err != nil {
			t.Fatalf("Pool.Close: %v", err)
		}
		select {
		case <-loopDone:
			if elapsed := time.Since(start); elapsed != 0 {
				t.Fatalf("Pool.Close advanced clock by %v waiting for sleeping reconnectLoop", elapsed)
			}
		default:
			t.Fatal("reconnectLoop did not exit before Pool.Close returned")
		}
	})
}

func TestReleaseEntryClosesClosedChAndWakesReconnectLoop(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var dials atomic.Int32
		p := NewPool(PoolOptions{
			BatchMode:             true,
			InitialReconnectDelay: 30 * time.Second,
			MaxReconnectDelay:     30 * time.Second,
			MaxReconnectAttempts:  5,
		})
		p.dialFunc = func(context.Context, *poolEntry) (*toolhost.RemoteHost, *SSHStream, error) {
			dials.Add(1)
			return nil, nil, errors.New("exit 255")
		}
		t.Cleanup(func() { _ = p.Close() })

		e := &poolEntry{
			pool:     p,
			key:      poolKey("spark1", "/home/rob/src", ""),
			hostID:   "spark1",
			root:     "/home/rob/src",
			profile:  config.RemoteHostProfile{SSH: "rob@spark1", ControlMaster: new(false)},
			state:    StateReconnecting,
			closedCh: make(chan struct{}),
			refs:     1,
		}
		e.cond = sync.NewCond(&e.mu)
		p.entries[e.key] = e

		loopDone := make(chan struct{})
		e.mu.Lock()
		e.wg.Go(func() {
			defer close(loopDone)
			e.reconnectLoop()
		})
		e.mu.Unlock()

		synctest.Wait()
		if got := dials.Load(); got != 1 {
			t.Fatalf("dial count before releaseEntry = %d, want 1", got)
		}

		start := time.Now()
		p.releaseEntry(e)

		select {
		case <-e.closedCh:
		default:
			t.Fatal("closedCh was not closed by releaseEntry")
		}
		select {
		case <-loopDone:
			if elapsed := time.Since(start); elapsed != 0 {
				t.Fatalf("releaseEntry advanced clock by %v waiting for reconnectLoop", elapsed)
			}
		default:
			t.Fatal("reconnectLoop did not exit before releaseEntry returned")
		}
	})
}

func TestTryReconnectHostRecoversFromStateDown(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var (
			mu     sync.Mutex
			states []ConnState
		)
		p := NewPool(PoolOptions{
			BatchMode:             true,
			InitialReconnectDelay: 10 * time.Millisecond,
			MaxReconnectDelay:     20 * time.Millisecond,
			MaxReconnectAttempts:  2,
			OnStateChange: func(ev StateEvent) {
				mu.Lock()
				states = append(states, ev.State)
				mu.Unlock()
			},
		})
		p.dialFunc = func(context.Context, *poolEntry) (*toolhost.RemoteHost, *SSHStream, error) {
			return nil, nil, errors.New("exit 255")
		}
		t.Cleanup(func() { _ = p.Close() })

		_, err := p.Acquire(t.Context(), AcquireRequest{
			HostID:  "spark1",
			Root:    "/home/rob/src",
			Profile: config.RemoteHostProfile{SSH: "rob@spark1", ControlMaster: new(false)},
		})
		if err == nil {
			t.Fatal("expected initial Acquire with failing dial to error")
		}

		// Simulate an already-acquired entry that fell into StateDown after drop.
		e := &poolEntry{
			pool:     p,
			key:      poolKey("spark1", "/home/rob/src", ""),
			hostID:   "spark1",
			root:     "/home/rob/src",
			profile:  config.RemoteHostProfile{SSH: "rob@spark1", ControlMaster: new(false)},
			state:    StateDown,
			closedCh: make(chan struct{}),
			refs:     1,
		}
		e.cond = sync.NewCond(&e.mu)
		p.mu.Lock()
		p.entries[e.key] = e
		p.mu.Unlock()

		mu.Lock()
		states = nil
		mu.Unlock()

		p.TryReconnectHost("spark1")
		synctest.Wait()

		mu.Lock()
		gotStates := append([]ConnState(nil), states...)
		mu.Unlock()
		if len(gotStates) < 2 || gotStates[0] != StateReconnecting || gotStates[len(gotStates)-1] != StateDown {
			t.Fatalf("TryReconnectHost transitions = %v, want [reconnecting ... down]", gotStates)
		}
	})
}

func TestEnsureConnectedEmitsReconnectingAndWakesSleepingLoop(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var (
			mu     sync.Mutex
			states []ConnState
		)
		p := NewPool(PoolOptions{
			BatchMode:             true,
			InitialReconnectDelay: 30 * time.Second,
			MaxReconnectDelay:     30 * time.Second,
			MaxReconnectAttempts:  2,
			OnStateChange: func(ev StateEvent) {
				mu.Lock()
				states = append(states, ev.State)
				mu.Unlock()
			},
		})
		p.dialFunc = func(context.Context, *poolEntry) (*toolhost.RemoteHost, *SSHStream, error) {
			return nil, nil, errors.New("connection refused")
		}
		t.Cleanup(func() { _ = p.Close() })

		e := &poolEntry{
			pool:         p,
			key:          poolKey("devbox", "/srv/repo", ""),
			hostID:       "devbox",
			root:         "/srv/repo",
			profile:      config.RemoteHostProfile{SSH: "dev@devbox", ControlMaster: new(false)},
			state:        StateDown,
			hasConnected: true,
			closedCh:     make(chan struct{}),
			wakeCh:       make(chan struct{}, 1),
			refs:         1,
		}
		e.cond = sync.NewCond(&e.mu)
		lease := &Lease{entry: e}
		t.Cleanup(func() { e.shutdown() })

		// 1. EnsureConnected from StateDown emits StateReconnecting (not StateConnecting)
		// before returning the dial error and settling in StateDown.
		err := lease.EnsureConnected(t.Context())
		if err == nil {
			t.Fatal("expected EnsureConnected with failing dial to error")
		}
		mu.Lock()
		gotStates := append([]ConnState(nil), states...)
		mu.Unlock()
		if len(gotStates) < 2 || gotStates[0] != StateReconnecting || gotStates[len(gotStates)-1] != StateDown {
			t.Fatalf("EnsureConnected from StateDown states = %v, want [reconnecting ... down]", gotStates)
		}

		// 2. While reconnectLoop is sleeping in a 30s backoff, EnsureConnected wakes it
		// immediately instead of blocking for 30 seconds.
		loopDone := make(chan struct{})
		e.mu.Lock()
		e.reconnecting = true
		e.state = StateReconnecting
		e.wg.Go(func() {
			defer close(loopDone)
			e.reconnectLoop()
		})
		e.mu.Unlock()

		// Let attempt 1 fail and enter the 30s timer select.
		synctest.Wait()

		start := time.Now()
		if err := lease.EnsureConnected(t.Context()); err == nil {
			t.Fatal("expected EnsureConnected to return error when dial still fails")
		}
		if elapsed := time.Since(start); elapsed != 0 {
			t.Fatalf("EnsureConnected advanced clock by %v; did not wake sleeping reconnectLoop promptly", elapsed)
		}
		synctest.Wait()
		select {
		case <-loopDone:
		default:
			t.Fatal("reconnectLoop did not finish after wake")
		}

		// 3. Context cancellation while waiting on an in-flight reconnect unblocks via AfterFunc.
		dialStarted := make(chan struct{})
		releaseDial := make(chan struct{})
		p.dialFunc = func(ctx context.Context, _ *poolEntry) (*toolhost.RemoteHost, *SSHStream, error) {
			close(dialStarted)
			select {
			case <-releaseDial:
			case <-ctx.Done():
			}
			return nil, nil, errors.New("canceled")
		}
		e.mu.Lock()
		e.reconnecting = true
		e.state = StateReconnecting
		e.lastErr = "previous failure"
		e.wg.Go(e.reconnectOnceFromDown)
		e.mu.Unlock()
		<-dialStarted

		waitCtx, cancelWait := context.WithCancel(t.Context())
		errCh := make(chan error, 1)
		go func() {
			errCh <- lease.EnsureConnected(waitCtx)
		}()
		synctest.Wait()
		cancelWait()
		synctest.Wait()
		select {
		case waitErr := <-errCh:
			if !errors.Is(waitErr, context.Canceled) {
				t.Fatalf("EnsureConnected canceled err = %v, want context.Canceled", waitErr)
			}
		default:
			t.Fatal("EnsureConnected did not wake on context cancellation")
		}
		close(releaseDial)
		synctest.Wait()
	})
}

func TestPoolKeyAndEvictWorkspace(t *testing.T) {
	t.Parallel()

	kDefault := poolKey("devbox", "/srv/app/", "")
	kClean := poolKey("devbox", "/srv/app", "")
	kUserA := poolKey("devbox", "/srv/app", "appuser")
	kUserB := poolKey("devbox", "/srv/app", "root")
	kOther := poolKey("devbox", "/srv/other", "appuser")

	if kDefault != kClean {
		t.Fatalf("poolKey trailing slash mismatch: %q vs %q", kDefault, kClean)
	}
	if kDefault == kUserA || kUserA == kUserB {
		t.Fatalf("poolKey did not isolate runAsUser: default=%q userA=%q userB=%q", kDefault, kUserA, kUserB)
	}

	p := NewPool(PoolOptions{})
	mkEntry := func(key, hostID, root, user string) *poolEntry {
		e := &poolEntry{
			pool:      p,
			key:       key,
			hostID:    hostID,
			root:      CleanRemotePath(root),
			runAsUser: user,
			state:     StateReady,
			closedCh:  make(chan struct{}),
			refs:      1,
		}
		e.cond = sync.NewCond(&e.mu)
		p.entries[key] = e
		return e
	}

	eDefault := mkEntry(kDefault, "devbox", "/srv/app", "")
	eUserA := mkEntry(kUserA, "devbox", "/srv/app", "appuser")
	eOther := mkEntry(kOther, "devbox", "/srv/other", "appuser")

	p.EvictWorkspace("devbox", "/srv/app/")

	if !eDefault.isClosed() || !eUserA.isClosed() {
		t.Fatal("expected EvictWorkspace to close all entries for (devbox, /srv/app)")
	}
	if eOther.isClosed() {
		t.Fatal("EvictWorkspace must not close unrelated workspace /srv/other")
	}
	p.mu.Lock()
	remaining := len(p.entries)
	p.mu.Unlock()
	if remaining != 1 {
		t.Fatalf("remaining pool entries = %d, want 1", remaining)
	}
}

func TestSSHStreamFormatError_SudoHint(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		runAsUser string
		stderr    string
		wantHint  bool
	}{
		{
			name:      "password required",
			runAsUser: "www-data",
			stderr:    "sudo: a password is required",
			wantHint:  true,
		},
		{
			name:      "not allowed to execute",
			runAsUser: "appuser",
			stderr:    "Sorry, user bob is not allowed to execute '/usr/local/bin/sagittarius proxy --root /srv' as appuser",
			wantHint:  true,
		},
		{
			name:      "ordinary ssh error without runAsUser",
			runAsUser: "",
			stderr:    "sudo: a password is required",
			wantHint:  false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rb := newRingBuffer(1024)
			_, _ = rb.Write([]byte(tc.stderr))
			st := &SSHStream{
				stderr:    rb,
				dest:      "bob@devbox",
				runAsUser: tc.runAsUser,
			}
			formatted := st.FormatError(os.ErrClosed)
			msg := formatted.Error()
			hasHint := strings.Contains(msg, "NOPASSWD") && strings.Contains(msg, "ALL=("+tc.runAsUser+")")
			if tc.wantHint && !hasHint {
				t.Fatalf("FormatError = %q, want NOPASSWD sudoers hint", msg)
			}
			if !tc.wantHint && strings.Contains(msg, "NOPASSWD") {
				t.Fatalf("FormatError = %q, unexpected NOPASSWD hint", msg)
			}
		})
	}
}
