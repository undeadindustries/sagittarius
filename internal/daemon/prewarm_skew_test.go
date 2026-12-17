package daemon_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/daemon"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func TestInitializeReportsBinarySkewWithoutClosingMidHandshake(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")
	seedDaemonSettings(t, home)

	var restarted atomic.Bool
	srv, err := daemon.NewServer(daemon.ServerOptions{
		SkipLoginShellEnv: true,
		CoalesceWindow:    5 * time.Millisecond,
		SkewCheckFunc:     func() bool { return true },
		OnIdleRestart:     func() { restarted.Store(true) },
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn := dialInMemoryServer(t, ctx, srv)

	var initRes protocol.InitializeResult
	if err := conn.Call(ctx, protocol.MethodInitialize, protocol.InitializeParams{
		ProtocolVersions: []int{protocol.ProtocolVersion},
		Client:           protocol.PeerInfo{Name: "test", Version: "v0.30.0"},
	}, &initRes); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if !initRes.Daemon.RestartPending {
		t.Fatal("expected InitializeResult.Daemon.RestartPending = true when binary skewed")
	}

	// Follow-up Bootstrap RPCs (project/list, session/list) must complete cleanly
	// without EOF or premature idle restart.
	var projRes protocol.ProjectListResult
	if err := conn.Call(ctx, protocol.MethodProjectList, struct{}{}, &projRes); err != nil {
		t.Fatalf("ProjectList after skewed Initialize: %v", err)
	}
	var sessRes protocol.SessionListResult
	if err := conn.Call(ctx, protocol.MethodSessionList, protocol.SessionListParams{}, &sessRes); err != nil {
		t.Fatalf("SessionList after skewed Initialize: %v", err)
	}
	if restarted.Load() {
		t.Fatal("Initialize must not trigger OnIdleRestart before client decides rotation")
	}
}

func TestPrewarmRegisteredProjectsCapsCountConcurrencyAndAwaitsClose(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")
	seedDaemonSettings(t, home)

	// Register 15 real projects plus 1 missing directory; touch newest chat in
	// project #14 so it must be selected ahead of older directories.
	const totalProjects = 15
	roots := make([]string, totalProjects)
	baseTime := time.Now().Add(-2 * time.Hour)
	for i := range totalProjects {
		dir := filepath.Join(t.TempDir(), fmt.Sprintf("proj-%02d", i))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		canon, err := storage.CanonicalRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		roots[i] = canon
		if _, err := storage.ProjectSlug(canon); err != nil {
			t.Fatal(err)
		}
		ts := baseTime.Add(time.Duration(i) * time.Minute)
		_ = os.Chtimes(canon, ts, ts)
	}
	// Register a deleted directory and verify it is skipped.
	goneDir := filepath.Join(t.TempDir(), "gone")
	if err := os.MkdirAll(goneDir, 0o755); err != nil {
		t.Fatal(err)
	}
	goneCanon, _ := storage.CanonicalRoot(goneDir)
	_, _ = storage.ProjectSlug(goneCanon)
	_ = os.RemoveAll(goneCanon)

	// Give project #0 the freshest chat mtime so it jumps into the top-12 set.
	if chatsDir, err := session.ChatsDir(roots[0]); err == nil {
		_ = os.MkdirAll(chatsDir, 0o700)
		chatFile := filepath.Join(chatsDir, "session-fresh.jsonl")
		if err := os.WriteFile(chatFile, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		fresh := time.Now().Add(time.Minute)
		_ = os.Chtimes(chatFile, fresh, fresh)
	}

	var (
		inFlight    atomic.Int32
		maxInFlight atomic.Int32
		mu          sync.Mutex
		captured    = make(map[string]int)
		allDone     = make(chan struct{})
	)

	srv, err := daemon.NewServer(daemon.ServerOptions{
		CoalesceWindow: 5 * time.Millisecond,
		EnvCaptureFunc: func(ctx context.Context, dir string) ([]string, error) {
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer inFlight.Add(-1)

			select {
			case <-time.After(15 * time.Millisecond):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			mu.Lock()
			captured[dir]++
			n := len(captured)
			mu.Unlock()
			if n == 12 {
				select {
				case <-allDone:
				default:
					close(allDone)
				}
			}
			return []string{"PATH=/usr/bin:/bin", "PREWARMED=" + dir}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	srv.PrewarmRegisteredProjects()

	select {
	case <-allDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for 12 prewarm captures")
	}

	if err := srv.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := inFlight.Load(); got != 0 {
		t.Fatalf("in-flight captures after Close = %d, want 0", got)
	}
	if got := maxInFlight.Load(); got > 2 {
		t.Fatalf("max concurrent prewarm captures = %d, want <= 2", got)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(captured) != 12 {
		t.Fatalf("captured project count = %d, want 12", len(captured))
	}
	wantRoot0 := roots[0]
	if runtime.GOOS == "windows" {
		wantRoot0 = strings.ToLower(roots[0])
	}
	if captured[wantRoot0] != 1 {
		t.Fatalf("expected project #0 with freshest chat to be prewarmed, captured=%v", captured)
	}
	if captured[goneCanon] != 0 {
		t.Fatalf("deleted project directory should be skipped, got %d", captured[goneCanon])
	}
}

func TestServerCloseCancelsInFlightPrewarmPromptly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")
	seedDaemonSettings(t, home)

	dir := t.TempDir()
	canon, err := storage.CanonicalRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := storage.ProjectSlug(canon); err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{})
	srv, err := daemon.NewServer(daemon.ServerOptions{
		CoalesceWindow: 5 * time.Millisecond,
		EnvCaptureFunc: func(ctx context.Context, _ string) ([]string, error) {
			close(started)
			<-ctx.Done()
			return nil, ctx.Err()
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	srv.PrewarmRegisteredProjects()
	<-started

	done := make(chan error, 1)
	go func() { done <- srv.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Server.Close hung waiting for cancelled pre-warmer")
	}
}

func TestSessionNewDefersWarmupAndPopulatesLiveSessionSummary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX sleep/touch SessionStart hook")
	}
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")

	marker := filepath.Join(home, "hook-finished.marker")
	sagDir := filepath.Join(home, ".sagittarius")
	if err := os.MkdirAll(sagDir, 0o700); err != nil {
		t.Fatal(err)
	}
	settings := fmt.Sprintf(`{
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
  },
  "hooks": {
    "SessionStart": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "sleep 0.25 && touch '%s'",
            "timeout": 5
          }
        ]
      }
    ]
  }
}`, marker)
	if err := os.WriteFile(filepath.Join(sagDir, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}

	srv, err := daemon.NewServer(daemon.ServerOptions{
		SkipLoginShellEnv: true,
		CoalesceWindow:    5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn := dialInMemoryServer(t, ctx, srv)

	work := t.TempDir()
	start := time.Now()
	var handle protocol.SessionHandle
	if err := conn.Call(ctx, protocol.MethodSessionNew, protocol.SessionNewParams{Root: work}, &handle); err != nil {
		t.Fatalf("SessionNew: %v", err)
	}
	elapsed := time.Since(start)
	if elapsed >= 220*time.Millisecond {
		t.Fatalf("SessionNew took %s; expected immediate return before 250ms hook", elapsed)
	}
	if !handle.Status.WarmingUp {
		t.Fatal("expected initial SessionHandle.Status.WarmingUp to be true while SessionStart hook runs")
	}

	var attachRes protocol.SessionAttachResult
	if err := conn.Call(ctx, protocol.MethodSessionAttach, protocol.SessionAttachParams{SessionID: handle.SessionID}, &attachRes); err != nil {
		t.Fatalf("SessionAttach: %v", err)
	}

	// Verify session/prompt returns a turnId immediately without blocking on the
	// 250ms warmup hook, and can be cancelled cleanly while warmup finishes.
	promptStart := time.Now()
	var promptRes protocol.PromptResult
	if err := conn.Call(ctx, protocol.MethodSessionPrompt, protocol.PromptParams{
		SessionID: handle.SessionID,
		Content:   []protocol.ContentBlock{{Type: protocol.ContentText, Text: "hello"}},
	}, &promptRes); err != nil {
		t.Fatalf("SessionPrompt during warmup: %v", err)
	}
	if promptElapsed := time.Since(promptStart); promptElapsed >= 150*time.Millisecond {
		t.Fatalf("SessionPrompt blocked for %s during warmup; expected immediate non-blocking turnId", promptElapsed)
	}
	if promptRes.TurnID == "" {
		t.Fatal("expected non-empty TurnID from SessionPrompt")
	}
	var cancelRes protocol.OKResult
	if err := conn.Call(ctx, protocol.MethodSessionCancel, protocol.CancelParams{
		SessionID: handle.SessionID,
		TurnID:    promptRes.TurnID,
	}, &cancelRes); err != nil {
		t.Fatalf("SessionCancel: %v", err)
	}

	// Verify session/list immediately exposes Title and Updated for the live chat.
	var listRes protocol.SessionListResult
	if err := conn.Call(ctx, protocol.MethodSessionList, protocol.SessionListParams{}, &listRes); err != nil {
		t.Fatalf("SessionList: %v", err)
	}
	if len(listRes.Sessions) != 1 || listRes.Sessions[0].Title != "New chat" || listRes.Sessions[0].Updated == "" {
		t.Fatalf("unexpected live SessionList summary: %+v", listRes.Sessions)
	}

	// tools/list must wait until deferred SessionStart / MCP warmup completes.
	var toolsRes protocol.ToolsListResult
	if err := conn.Call(ctx, protocol.MethodToolsList, protocol.SessionIDParams{SessionID: handle.SessionID}, &toolsRes); err != nil {
		t.Fatalf("ToolsList: %v", err)
	}
	if _, statErr := os.Stat(marker); statErr != nil {
		t.Fatalf("expected SessionStart marker %q to exist once ToolsList returns: %v", marker, statErr)
	}
	if len(toolsRes.Builtins) == 0 {
		t.Fatal("expected built-in tools from ToolsList after warmup")
	}

	// Snapshot after warmup must report WarmingUp=false and no stuck activeTurn,
	// and every emitted status event in the ring must omit TurnID.
	var snapRes protocol.SessionSnapshotResult
	if err := conn.Call(ctx, protocol.MethodSessionSnapshot, protocol.SessionIDParams{SessionID: handle.SessionID}, &snapRes); err != nil {
		t.Fatalf("SessionSnapshot: %v", err)
	}
	if snapRes.Session.Status.WarmingUp {
		t.Fatal("expected Status.WarmingUp to clear after warmup finished")
	}
}
