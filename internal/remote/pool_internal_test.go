package remote

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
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
	if runtime.GOOS == "windows" {
		t.Skip("shell fake-ssh helper uses POSIX sh")
	}
	tmp := t.TempDir()
	fakeSSH := filepath.Join(tmp, "fail-ssh")
	if err := os.WriteFile(fakeSSH, []byte("#!/bin/sh\nexit 255\n"), 0o755); err != nil {
		t.Fatalf("write fail-ssh: %v", err)
	}

	p := NewPool(PoolOptions{
		BatchMode:             true,
		SSHBinary:             fakeSSH,
		InitialReconnectDelay: 30 * time.Second,
		MaxReconnectDelay:     30 * time.Second,
		MaxReconnectAttempts:  5,
	})

	f := false
	e := &poolEntry{
		pool:     p,
		key:      poolKey("spark1", "/home/rob/src", ""),
		hostID:   "spark1",
		root:     "/home/rob/src",
		profile:  config.RemoteHostProfile{SSH: "rob@spark1", ControlMaster: &f},
		state:    StateReconnecting,
		closedCh: make(chan struct{}),
		refs:     1,
	}
	e.cond = sync.NewCond(&e.mu)
	p.entries[e.key] = e

	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		e.reconnectLoop()
	}()

	// Give attempt 1 time to fail and enter the 30s timer select.
	time.Sleep(80 * time.Millisecond)

	start := time.Now()
	if err := p.Close(); err != nil {
		t.Fatalf("Pool.Close: %v", err)
	}
	select {
	case <-loopDone:
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("Pool.Close took %v to stop sleeping reconnectLoop", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("reconnectLoop did not exit promptly after Pool.Close")
	}
}

func TestReleaseEntryClosesClosedChAndWakesReconnectLoop(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fake-ssh helper uses POSIX sh")
	}
	tmp := t.TempDir()
	fakeSSH := filepath.Join(tmp, "fail-ssh")
	if err := os.WriteFile(fakeSSH, []byte("#!/bin/sh\nexit 255\n"), 0o755); err != nil {
		t.Fatalf("write fail-ssh: %v", err)
	}

	p := NewPool(PoolOptions{
		BatchMode:             true,
		SSHBinary:             fakeSSH,
		InitialReconnectDelay: 30 * time.Second,
		MaxReconnectDelay:     30 * time.Second,
		MaxReconnectAttempts:  5,
	})
	defer func() { _ = p.Close() }()

	f := false
	e := &poolEntry{
		pool:     p,
		key:      poolKey("spark1", "/home/rob/src", ""),
		hostID:   "spark1",
		root:     "/home/rob/src",
		profile:  config.RemoteHostProfile{SSH: "rob@spark1", ControlMaster: &f},
		state:    StateReconnecting,
		closedCh: make(chan struct{}),
		refs:     1,
	}
	e.cond = sync.NewCond(&e.mu)
	p.entries[e.key] = e

	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		e.reconnectLoop()
	}()

	time.Sleep(80 * time.Millisecond)

	p.releaseEntry(e)

	select {
	case <-e.closedCh:
	case <-time.After(time.Second):
		t.Fatal("closedCh was not closed by releaseEntry")
	}
	select {
	case <-loopDone:
	case <-time.After(2 * time.Second):
		t.Fatal("reconnectLoop did not exit promptly after releaseEntry")
	}
}

func TestTryReconnectHostRecoversFromStateDown(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fake-ssh helper uses POSIX sh")
	}
	// Delegate to an existing sagging-down entry whose fake-ssh starts failing,
	// reaches StateDown, and then TryReconnectHost transitions it out of StateDown.
	tmp := t.TempDir()
	fakeSSH := filepath.Join(tmp, "fail-ssh")
	if err := os.WriteFile(fakeSSH, []byte("#!/bin/sh\nexit 255\n"), 0o755); err != nil {
		t.Fatalf("write fail-ssh: %v", err)
	}

	var (
		mu     sync.Mutex
		states []ConnState
	)
	p := NewPool(PoolOptions{
		BatchMode:             true,
		SSHBinary:             fakeSSH,
		InitialReconnectDelay: 10 * time.Millisecond,
		MaxReconnectDelay:     20 * time.Millisecond,
		MaxReconnectAttempts:  2,
		OnStateChange: func(ev StateEvent) {
			mu.Lock()
			states = append(states, ev.State)
			mu.Unlock()
		},
	})
	defer func() { _ = p.Close() }()

	f := false
	_, err := p.Acquire(context.Background(), AcquireRequest{
		HostID:  "spark1",
		Root:    "/home/rob/src",
		Profile: config.RemoteHostProfile{SSH: "rob@spark1", ControlMaster: &f},
	})
	if err == nil {
		t.Fatal("expected initial Acquire with failing ssh to error")
	}

	// Simulate an already-acquired entry that fell into StateDown after drop.
	e := &poolEntry{
		pool:     p,
		key:      poolKey("spark1", "/home/rob/src", ""),
		hostID:   "spark1",
		root:     "/home/rob/src",
		profile:  config.RemoteHostProfile{SSH: "rob@spark1", ControlMaster: &f},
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

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(states)
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	mu.Lock()
	gotStates := append([]ConnState(nil), states...)
	mu.Unlock()
	if len(gotStates) < 2 || gotStates[0] != StateReconnecting || gotStates[len(gotStates)-1] != StateDown {
		t.Fatalf("TryReconnectHost transitions = %v, want [reconnecting ... down]", gotStates)
	}
}

func TestEnsureConnectedEmitsReconnectingAndWakesSleepingLoop(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fake-ssh helper uses POSIX sh")
	}
	tmp := t.TempDir()
	fakeSSH := filepath.Join(tmp, "fail-ssh")
	if err := os.WriteFile(fakeSSH, []byte("#!/bin/sh\necho 'connection refused' >&2\nexit 255\n"), 0o755); err != nil {
		t.Fatalf("write fail-ssh: %v", err)
	}

	var (
		mu     sync.Mutex
		states []ConnState
	)
	p := NewPool(PoolOptions{
		BatchMode:             true,
		SSHBinary:             fakeSSH,
		InitialReconnectDelay: 30 * time.Second,
		MaxReconnectDelay:     30 * time.Second,
		MaxReconnectAttempts:  2,
		OnStateChange: func(ev StateEvent) {
			mu.Lock()
			states = append(states, ev.State)
			mu.Unlock()
		},
	})
	defer func() { _ = p.Close() }()

	f := false
	e := &poolEntry{
		pool:         p,
		key:          poolKey("devbox", "/srv/repo", ""),
		hostID:       "devbox",
		root:         "/srv/repo",
		profile:      config.RemoteHostProfile{SSH: "dev@devbox", ControlMaster: &f},
		state:        StateDown,
		hasConnected: true,
		closedCh:     make(chan struct{}),
		wakeCh:       make(chan struct{}, 1),
		refs:         1,
	}
	e.cond = sync.NewCond(&e.mu)
	lease := &Lease{entry: e}

	// 1. EnsureConnected from StateDown emits StateReconnecting (not StateConnecting)
	// before returning the dial error and settling in StateDown.
	err := lease.EnsureConnected(context.Background())
	if err == nil {
		t.Fatal("expected EnsureConnected with failing ssh to error")
	}
	mu.Lock()
	gotStates := append([]ConnState(nil), states...)
	mu.Unlock()
	if len(gotStates) < 2 || gotStates[0] != StateReconnecting || gotStates[len(gotStates)-1] != StateDown {
		t.Fatalf("EnsureConnected from StateDown states = %v, want [reconnecting ... down]", gotStates)
	}

	// 2. While reconnectLoop is sleeping in a 30s backoff, EnsureConnected wakes it
	// immediately instead of blocking for 30 seconds.
	e.mu.Lock()
	e.reconnecting = true
	e.state = StateReconnecting
	e.mu.Unlock()

	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		e.reconnectLoop()
	}()
	// Let attempt 1 fail and enter the 30s timer select.
	time.Sleep(80 * time.Millisecond)

	start := time.Now()
	if err := lease.EnsureConnected(context.Background()); err == nil {
		t.Fatal("expected EnsureConnected to return error when ssh still fails")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("EnsureConnected took %v; did not wake sleeping reconnectLoop promptly", elapsed)
	}
	select {
	case <-loopDone:
	case <-time.After(2 * time.Second):
		t.Fatal("reconnectLoop did not finish after wake")
	}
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
