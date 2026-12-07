package bridge_test

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/desktop/internal/bridge"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// pipeClient returns a served client and the peer end; closing the peer ends
// the client's read loop (Done closes), simulating a daemon exit.
func pipeClient(t *testing.T) (*client.Client, net.Conn) {
	t.Helper()
	peer, local := net.Pipe()
	cli := client.New(local)
	go func() { _ = cli.Serve(context.Background()) }()
	t.Cleanup(func() {
		_ = cli.Close()
		_ = peer.Close()
	})
	return cli, peer
}

// fakeClock is a manually advanced clock for backoff tests.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func TestEnsureClientSingleflightDialsOnce(t *testing.T) {
	t.Parallel()

	cli, _ := pipeClient(t)
	gate := make(chan struct{})
	var dials atomic.Int32
	svc := bridge.New(bridge.LaunchFlags{}, "test")
	svc.SetDialForTest(func(context.Context, client.DialOptions) (*client.Client, *protocol.InitializeResult, error) {
		dials.Add(1)
		<-gate
		return cli, &protocol.InitializeResult{ProtocolVersion: protocol.ProtocolVersion}, nil
	}, nil)

	const callers = 16
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	got := make([]*client.Client, callers)
	errs := make([]error, callers)
	for i := range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i], errs[i] = svc.EnsureClientForTest(ctx)
		}()
	}
	// Let every caller pile up behind the in-flight dial before releasing it.
	deadline := time.Now().Add(2 * time.Second)
	for dials.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	close(gate)
	wg.Wait()

	if n := dials.Load(); n != 1 {
		t.Fatalf("dial count = %d, want 1 for %d concurrent callers", n, callers)
	}
	for i := range callers {
		if errs[i] != nil || got[i] != cli {
			t.Fatalf("caller %d: client=%p err=%v, want shared client", i, got[i], errs[i])
		}
	}
}

func TestEnsureClientBacksOffAfterFailure(t *testing.T) {
	t.Parallel()

	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	dialErr := errors.New("no daemon CLI")
	var dials atomic.Int32
	svc := bridge.New(bridge.LaunchFlags{}, "test")
	svc.SetDialForTest(func(context.Context, client.DialOptions) (*client.Client, *protocol.InitializeResult, error) {
		dials.Add(1)
		return nil, nil, dialErr
	}, clock.Now)
	ctx := context.Background()

	steps := []struct {
		name      string
		advance   time.Duration
		wantDials int32
		wantRetry bool // error comes from the cached backoff, not a new dial
	}{
		{"first dial fails", 0, 1, false},
		{"inside 1s window", 500 * time.Millisecond, 1, true},
		{"window elapsed", 600 * time.Millisecond, 2, false},
		{"inside doubled 2s window", 1500 * time.Millisecond, 2, true},
		{"doubled window elapsed", 600 * time.Millisecond, 3, false},
	}
	for _, st := range steps {
		clock.Advance(st.advance)
		_, err := svc.EnsureClientForTest(ctx)
		if !errors.Is(err, dialErr) {
			t.Fatalf("%s: err = %v, want wrapping %v", st.name, err, dialErr)
		}
		if got := dials.Load(); got != st.wantDials {
			t.Fatalf("%s: dials = %d, want %d", st.name, got, st.wantDials)
		}
		if isRetry := strings.Contains(err.Error(), "retrying in"); isRetry != st.wantRetry {
			t.Fatalf("%s: err %q retry=%v, want %v", st.name, err, isRetry, st.wantRetry)
		}
	}
}

func TestEnsureClientRedialsDeadConnectionAndSignalsReconnect(t *testing.T) {
	t.Parallel()

	first, firstPeer := pipeClient(t)
	second, _ := pipeClient(t)
	var dials atomic.Int32
	svc := bridge.New(bridge.LaunchFlags{}, "test")
	host := &mockHost{}
	bridge.BindShell(svc).AttachHost(host)
	svc.SetDialForTest(func(context.Context, client.DialOptions) (*client.Client, *protocol.InitializeResult, error) {
		n := dials.Add(1)
		init := &protocol.InitializeResult{
			ProtocolVersion: protocol.ProtocolVersion,
			Daemon:          protocol.DaemonDescriptor{Version: "v0.30.0", PID: int(1000 + n)},
		}
		if n == 1 {
			return first, init, nil
		}
		return second, init, nil
	}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	got, err := svc.EnsureClientForTest(ctx)
	if err != nil || got != first {
		t.Fatalf("initial ensure = %p, %v; want first client", got, err)
	}
	if got, _ := svc.EnsureClientForTest(ctx); got != first || dials.Load() != 1 {
		t.Fatalf("live client must be reused without a dial; got %p dials=%d", got, dials.Load())
	}

	_ = firstPeer.Close() // daemon went away
	select {
	case <-first.Done():
	case <-ctx.Done():
		t.Fatal("first client Done never closed")
	}

	got, err = svc.EnsureClientForTest(ctx)
	if err != nil || got != second {
		t.Fatalf("ensure after disconnect = %p, %v; want second client", got, err)
	}
	host.mu.Lock()
	events := append([]string(nil), host.events...)
	payloads := append([]any(nil), host.eventPayloads...)
	host.mu.Unlock()
	if len(events) != 1 || events[0] != bridge.EventDaemonReconnected {
		t.Fatalf("host events = %v, want exactly one %q", events, bridge.EventDaemonReconnected)
	}
	initPayload, ok := payloads[0].(*protocol.InitializeResult)
	if !ok || initPayload == nil || initPayload.Daemon.PID != 1002 {
		t.Fatalf("reconnect event payload = %#v, want InitializeResult with PID 1002", payloads[0])
	}
}

func TestEnsureClientForwardsPreserveLiveSessionDuringHandOff(t *testing.T) {
	t.Parallel()

	cli, _ := pipeClient(t)
	var gotOpts client.DialOptions
	svc := bridge.New(bridge.LaunchFlags{SessionID: "sess-handoff"}, "v0.30.0")
	svc.SetDialForTest(func(_ context.Context, opts client.DialOptions) (*client.Client, *protocol.InitializeResult, error) {
		gotOpts = opts
		return cli, &protocol.InitializeResult{ProtocolVersion: protocol.ProtocolVersion}, nil
	}, nil)

	if _, err := svc.EnsureClientForTest(context.Background()); err != nil {
		t.Fatalf("EnsureClientForTest: %v", err)
	}
	if !gotOpts.PreserveLiveSession {
		t.Fatal("expected PreserveLiveSession=true when LaunchFlags.SessionID is set")
	}
}

func TestEnsureClientAfterCloseFails(t *testing.T) {
	t.Parallel()

	var dials atomic.Int32
	svc := bridge.New(bridge.LaunchFlags{}, "test")
	svc.SetDialForTest(func(context.Context, client.DialOptions) (*client.Client, *protocol.InitializeResult, error) {
		dials.Add(1)
		return nil, nil, errors.New("unexpected dial")
	}, nil)
	if err := bridge.BindShell(svc).Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := svc.EnsureClientForTest(context.Background()); err == nil {
		t.Fatal("ensureClient after Close succeeded, want error")
	}
	if dials.Load() != 0 {
		t.Fatalf("dials after Close = %d, want 0", dials.Load())
	}
}

func TestSecondInstanceSocketChangeResetsBackoffAndRedirectsDial(t *testing.T) {
	t.Parallel()

	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	cli, _ := pipeClient(t)
	var sockets []string
	var mu sync.Mutex
	svc := bridge.New(bridge.LaunchFlags{SocketPath: "/tmp/old.sock"}, "test")
	shell := bridge.BindShell(svc)
	shell.AttachHost(&mockHost{})
	svc.SetDialForTest(func(_ context.Context, opts client.DialOptions) (*client.Client, *protocol.InitializeResult, error) {
		mu.Lock()
		sockets = append(sockets, opts.SocketPath)
		mu.Unlock()
		if opts.SocketPath == "/tmp/old.sock" {
			return nil, nil, errors.New("old socket dead")
		}
		return cli, &protocol.InitializeResult{ProtocolVersion: protocol.ProtocolVersion}, nil
	}, clock.Now)
	ctx := context.Background()

	if _, err := svc.EnsureClientForTest(ctx); err == nil {
		t.Fatal("dial to old socket succeeded, want error")
	}
	shell.HandleSecondInstance(bridge.LaunchFlags{SocketPath: "/tmp/new.sock"})
	// No clock advance: the socket change must clear the backoff window.
	got, err := svc.EnsureClientForTest(ctx)
	if err != nil || got != cli {
		t.Fatalf("ensure after socket change = %p, %v", got, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sockets) != 2 || sockets[1] != "/tmp/new.sock" {
		t.Fatalf("dialed sockets = %v, want [old new]", sockets)
	}
}
