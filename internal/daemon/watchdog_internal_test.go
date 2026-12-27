package daemon

import (
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

type stubListener struct{}

func (stubListener) Accept() (net.Conn, error) { return nil, net.ErrClosed }
func (stubListener) Close() error              { return nil }
func (stubListener) Addr() net.Addr            { return &net.TCPAddr{} }

func newLifecycleTestServer(opts ServerOptions) *Server {
	return &Server{
		opts:            opts,
		logger:          slog.New(slog.DiscardHandler),
		conns:           make(map[*jsonrpc.Conn]struct{}),
		sessions:        make(map[string]*managedSession),
		proxiedSessions: make(map[string]*proxiedRemoteSession),
	}
}

func TestCheckLifecycleIdleProgression(t *testing.T) {
	t.Parallel()

	const idleAfter = 5 * time.Minute
	t0 := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	dl := &daemonListener{}

	t.Run("disabled when IdleExitAfter is zero", func(t *testing.T) {
		t.Parallel()
		s := newLifecycleTestServer(ServerOptions{})
		var idleSince time.Time
		if reason, evict := s.checkLifecycle(dl, t0, &idleSince); reason != "" || evict {
			t.Fatalf("checkLifecycle = (%q, %v), want empty/false", reason, evict)
		}
		if !idleSince.IsZero() {
			t.Fatalf("idleSince = %v, want zero", idleSince)
		}
	})

	t.Run("fires once idle threshold elapses and resets on client activity", func(t *testing.T) {
		t.Parallel()
		s := newLifecycleTestServer(ServerOptions{
			IdleExitAfter:    idleAfter,
			IdleExitExplicit: true,
		})
		var idleSince time.Time

		// First idle tick arms idleSince.
		if reason, evict := s.checkLifecycle(dl, t0, &idleSince); reason != "" || evict {
			t.Fatalf("arm tick = (%q, %v), want empty/false", reason, evict)
		}
		if !idleSince.Equal(t0) {
			t.Fatalf("idleSince = %v, want %v", idleSince, t0)
		}

		// Just before the threshold: still alive.
		if reason, evict := s.checkLifecycle(dl, t0.Add(idleAfter-time.Nanosecond), &idleSince); reason != "" || evict {
			t.Fatalf("before threshold = (%q, %v), want empty/false", reason, evict)
		}

		// Client connects: clears idleSince.
		fakeConn := &jsonrpc.Conn{}
		s.conns[fakeConn] = struct{}{}
		if reason, evict := s.checkLifecycle(dl, t0.Add(idleAfter), &idleSince); reason != "" || evict {
			t.Fatalf("with active client = (%q, %v), want empty/false", reason, evict)
		}
		if !idleSince.IsZero() {
			t.Fatalf("idleSince with active client = %v, want zero", idleSince)
		}

		// Client leaves: timer restarts from the next idle observation.
		delete(s.conns, fakeConn)
		t1 := t0.Add(idleAfter + time.Second)
		if reason, evict := s.checkLifecycle(dl, t1, &idleSince); reason != "" || evict {
			t.Fatalf("re-arm tick = (%q, %v), want empty/false", reason, evict)
		}
		if !idleSince.Equal(t1) {
			t.Fatalf("re-armed idleSince = %v, want %v", idleSince, t1)
		}
		if reason, evict := s.checkLifecycle(dl, t1.Add(idleAfter/2), &idleSince); reason != "" || evict {
			t.Fatalf("halfway after re-arm = (%q, %v), want empty/false", reason, evict)
		}
		if reason, evict := s.checkLifecycle(dl, t1.Add(idleAfter), &idleSince); reason == "" || !evict {
			t.Fatalf("at threshold = (%q, %v), want non-empty reason and evict=true", reason, evict)
		}
	})

	t.Run("active turn resets idle timer", func(t *testing.T) {
		t.Parallel()
		s := newLifecycleTestServer(ServerOptions{
			IdleExitAfter:    idleAfter,
			IdleExitExplicit: true,
		})
		ms := &managedSession{activeTurnID: "turn-1"}
		s.sessions["s1"] = ms
		idleSince := t0

		if reason, evict := s.checkLifecycle(dl, t0.Add(2*idleAfter), &idleSince); reason != "" || evict {
			t.Fatalf("with active turn = (%q, %v), want empty/false", reason, evict)
		}
		if !idleSince.IsZero() {
			t.Fatalf("idleSince with active turn = %v, want zero", idleSince)
		}
	})

	t.Run("implicit idle exit skips active TCP listener while explicit honors it", func(t *testing.T) {
		t.Parallel()
		implicit := newLifecycleTestServer(ServerOptions{
			IdleExitAfter:    idleAfter,
			IdleExitExplicit: false,
		})
		implicit.tcpLn = stubListener{}
		idleSince := t0
		if reason, evict := implicit.checkLifecycle(dl, t0.Add(2*idleAfter), &idleSince); reason != "" || evict {
			t.Fatalf("implicit with TCP listener = (%q, %v), want empty/false", reason, evict)
		}
		if !idleSince.IsZero() {
			t.Fatalf("implicit idleSince with TCP listener = %v, want zero", idleSince)
		}

		explicit := newLifecycleTestServer(ServerOptions{
			IdleExitAfter:    idleAfter,
			IdleExitExplicit: true,
		})
		explicit.tcpLn = stubListener{}
		idleSince = t0
		if reason, evict := explicit.checkLifecycle(dl, t0.Add(idleAfter), &idleSince); reason == "" || !evict {
			t.Fatalf("explicit with TCP listener = (%q, %v), want exit", reason, evict)
		}
	})

	t.Run("active Google Chat bridged session prevents idle exit", func(t *testing.T) {
		t.Parallel()
		s := newLifecycleTestServer(ServerOptions{
			IdleExitAfter:    idleAfter,
			IdleExitExplicit: true,
		})
		s.gchat = &googleChatSupervisor{
			srv:              s,
			bridgedSessionID: "sess-gchat-1",
		}
		idleSince := t0
		if reason, evict := s.checkLifecycle(dl, t0.Add(2*idleAfter), &idleSince); reason != "" || evict {
			t.Fatalf("bridged Google Chat session = (%q, %v), want empty/false", reason, evict)
		}
		if !idleSince.IsZero() {
			t.Fatalf("idleSince with bridged Google Chat session = %v, want zero", idleSince)
		}
	})
}

func TestCheckLifecycleSocketReplacement(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	sockPath := filepath.Join(dir, "daemon.sock")
	if err := os.WriteFile(sockPath, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	bs, err := newBoundSocket(sockPath)
	if err != nil {
		t.Fatalf("newBoundSocket: %v", err)
	}
	if !bs.checkIdentity {
		t.Skip("platform does not support os.SameFile identity checks")
	}

	s := newLifecycleTestServer(ServerOptions{})
	dl := &daemonListener{path: sockPath, sock: bs}
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	var idleSince time.Time

	if reason, evict := s.checkLifecycle(dl, now, &idleSince); reason != "" || evict {
		t.Fatalf("unchanged socket = (%q, %v), want empty/false", reason, evict)
	}

	// Replace the file at sockPath with a fresh inode by creating the
	// replacement before unlinking the original so the OS cannot reuse the
	// freed inode number.
	replacementPath := sockPath + ".new"
	if err := os.WriteFile(replacementPath, []byte("second"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacementPath, sockPath); err != nil {
		t.Fatal(err)
	}
	if reason, evict := s.checkLifecycle(dl, now, &idleSince); reason == "" || !evict {
		t.Fatalf("replaced socket = (%q, %v), want eviction reason", reason, evict)
	}
}
