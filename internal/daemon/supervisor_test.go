package daemon_test

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/daemon"
	"github.com/undeadindustries/sagittarius/internal/protocol"
	"github.com/undeadindustries/sagittarius/internal/protocol/jsonrpc"
)

func seedDaemonSettings(t *testing.T, home string) {
	t.Helper()
	sagDir := filepath.Join(home, ".sagittarius")
	if err := os.MkdirAll(sagDir, 0o700); err != nil {
		t.Fatal(err)
	}
	settings := `{
  "providers": {
    "active": "local",
    "custom": {
      "local": {
        "displayName": "Local",
        "baseUrl": "http://127.0.0.1:9/v1",
        "apiKeyEnvVar": "DAEMON_TEST_KEY",
        "wireFormat": "openai-chat",
        "defaultModel": "test-model"
      }
    }
  }
}`
	if err := os.WriteFile(filepath.Join(sagDir, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
}

func dialInMemoryServer(t *testing.T, ctx context.Context, srv *daemon.Server) *jsonrpc.Conn {
	t.Helper()
	c1, c2 := net.Pipe()
	go srv.ServeStream(ctx, c1)
	peer := jsonrpc.New(c2)
	go func() { _ = peer.Serve(ctx) }()
	t.Cleanup(func() {
		_ = peer.Close()
		_ = c1.Close()
	})
	return peer
}

func TestRefcountedProjectLSPPoolAndVersionSkewRestart(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")
	seedDaemonSettings(t, home)

	var skewed atomic.Bool
	restarted := make(chan struct{}, 1)

	srv, err := daemon.NewServer(daemon.ServerOptions{
		SkipLoginShellEnv: true,
		CoalesceWindow:    5 * time.Millisecond,
		SkewCheckFunc:     func() bool { return skewed.Load() },
		OnIdleRestart: func() {
			select {
			case restarted <- struct{}{}:
			default:
			}
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	client := dialInMemoryServer(t, ctx, srv)

	var initRes protocol.InitializeResult
	if err := client.Call(ctx, protocol.MethodInitialize, protocol.InitializeParams{
		ProtocolVersions: []int{protocol.ProtocolVersion},
		Client:           protocol.PeerInfo{Name: "test", Version: "1"},
	}, &initRes); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if initRes.ProtocolVersion != protocol.ProtocolVersion {
		t.Fatalf("ProtocolVersion = %d, want %d", initRes.ProtocolVersion, protocol.ProtocolVersion)
	}

	sharedRepo := t.TempDir()
	var s1, s2 protocol.SessionHandle
	if err := client.Call(ctx, protocol.MethodSessionNew, protocol.SessionNewParams{Root: sharedRepo}, &s1); err != nil {
		t.Fatalf("SessionNew 1: %v", err)
	}
	if err := client.Call(ctx, protocol.MethodSessionNew, protocol.SessionNewParams{Root: sharedRepo}, &s2); err != nil {
		t.Fatalf("SessionNew 2: %v", err)
	}

	if got := srv.ActiveLSPPoolCount(); got != 1 {
		t.Fatalf("ActiveLSPPoolCount with 2 sessions on 1 repo = %d, want 1", got)
	}

	// Closing session 1 leaves the shared pool alive for session 2.
	var okMap map[string]bool
	if err := client.Call(ctx, protocol.MethodSessionClose, protocol.SessionIDParams{SessionID: s1.SessionID}, &okMap); err != nil {
		t.Fatalf("SessionClose 1: %v", err)
	}
	if got := srv.ActiveLSPPoolCount(); got != 1 {
		t.Fatalf("ActiveLSPPoolCount after closing 1 of 2 = %d, want 1", got)
	}

	// Closing session 2 drops the refcount to 0 and releases the pool.
	if err := client.Call(ctx, protocol.MethodSessionClose, protocol.SessionIDParams{SessionID: s2.SessionID}, &okMap); err != nil {
		t.Fatalf("SessionClose 2: %v", err)
	}
	if got := srv.ActiveLSPPoolCount(); got != 0 {
		t.Fatalf("ActiveLSPPoolCount after closing last session = %d, want 0", got)
	}

	// Trigger binary version skew while idle -> daemon/info triggers OnIdleRestart.
	skewed.Store(true)
	var desc protocol.DaemonDescriptor
	if err := client.Call(ctx, protocol.MethodDaemonInfo, json.RawMessage(`{}`), &desc); err != nil {
		t.Fatalf("DaemonInfo: %v", err)
	}
	select {
	case <-restarted:
	case <-time.After(2 * time.Second):
		t.Fatal("expected OnIdleRestart to fire when binary skew detected while idle")
	}
}
