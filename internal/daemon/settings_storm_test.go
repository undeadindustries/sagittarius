package daemon_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/daemon"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// TestRemoteSettingsGetDoesNotEmitSettingsChangedStorm verifies that repeated
// read-only settings/get RPCs against an active remote SSH workspace reuse the
// pooled ProjectFS identity and never trigger spurious EventSettingsChanged
// broadcasts (which previously caused a desktop refreshUIPrefs feedback storm
// and reset slash autocomplete selection every ~200ms).
func TestRemoteSettingsGetDoesNotEmitSettingsChangedStorm(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX remote workspace test")
	}

	clientHome := t.TempDir()
	remoteHome := filepath.Join(t.TempDir(), "remote-home")
	if err := os.MkdirAll(remoteHome, 0o755); err != nil {
		t.Fatal(err)
	}
	sshBin := installDaemonFakeSSH(t, t.TempDir(), remoteHome, "")

	t.Setenv("SAGITTARIUS_HOME", clientHome)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	sockDir, err := os.MkdirTemp("", "sag-storm-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "d.sock")

	srv, err := daemon.NewServer(daemon.ServerOptions{
		SocketPath:        sockPath,
		SkipLoginShellEnv: true,
		SSHBinary:         sshBin,
		SSHBaseEnv: []string{
			"HOME=" + clientHome,
			"PATH=" + os.Getenv("PATH"),
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ln, err := daemon.Listen(sockPath)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.ServeListener(ctx, ln)
	}()
	t.Cleanup(func() {
		cancel()
		_ = srv.Close()
		<-done
	})

	cli, _, err := client.DialOrStartDaemon(ctx, client.DialOptions{
		SocketPath:    sockPath,
		ClientName:    "storm-test",
		ClientVersion: "dev",
	})
	if err != nil {
		t.Fatalf("DialOrStartDaemon: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })

	if _, err := cli.RemoteSave(ctx, protocol.RemoteSaveParams{
		ID:    "stormbox",
		SSH:   "alice@stormbox",
		Label: "Storm Test Host",
	}); err != nil {
		t.Fatalf("RemoteSave: %v", err)
	}

	remoteProjInput := filepath.Join(remoteHome, "workspace", "app")
	createdProj, err := cli.ProjectCreateWithHost(ctx, "stormbox", remoteProjInput, false)
	if err != nil {
		t.Fatalf("ProjectCreateWithHost: %v", err)
	}

	// Open an active remote session so a long-lived remote.Lease is attached to
	// the workspace's ProjectStore while subsequent settings/get RPCs acquire
	// sibling leases from the same pool entry.
	handle, err := cli.SessionNew(ctx, protocol.SessionNewParams{
		Root:   createdProj.Root,
		HostID: "stormbox",
	})
	if err != nil {
		t.Fatalf("SessionNew(remote): %v", err)
	}
	if _, err := cli.SessionAttach(ctx, handle.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach: %v", err)
	}

	// Prime once and drain any startup notifications before counting.
	firstProj, err := cli.SettingsGetWithHost(ctx, "project", "stormbox", createdProj.Root)
	if err != nil {
		t.Fatalf("initial project SettingsGetWithHost: %v", err)
	}
	time.Sleep(50 * time.Millisecond)

	var settingsEvents atomic.Int64
	eventCh := make(chan protocol.Event, 16)
	unsub := cli.OnEvent(func(ev protocol.Event) {
		if ev.Type == protocol.EventSettingsChanged {
			settingsEvents.Add(1)
			select {
			case eventCh <- ev:
			default:
			}
		}
	})
	defer unsub()

	// 1. Repeated read-only settings/get (both global-with-root and project scopes)
	// when no .sagittarius/settings.json exists must emit zero settings_changed events.
	for i := range 5 {
		if _, err := cli.SettingsGetWithHost(ctx, "global", "stormbox", createdProj.Root); err != nil {
			t.Fatalf("global SettingsGetWithHost[%d]: %v", i, err)
		}
		gotProj, err := cli.SettingsGetWithHost(ctx, "project", "stormbox", createdProj.Root)
		if err != nil {
			t.Fatalf("project SettingsGetWithHost[%d]: %v", i, err)
		}
		if gotProj.Version != firstProj.Version {
			t.Fatalf("read-only project settings/get[%d] bumped version %d -> %d", i, firstProj.Version, gotProj.Version)
		}
	}
	time.Sleep(50 * time.Millisecond)
	if got := settingsEvents.Load(); got != 0 {
		t.Fatalf("read-only remote settings/get emitted %d settings_changed events, want 0", got)
	}

	// 2. Writing a real project setting must still emit settings_changed once.
	writeRes, err := cli.SettingsSet(ctx, protocol.SettingsSetParams{
		Scope:  "project",
		HostID: "stormbox",
		Root:   createdProj.Root,
		Key:    "sagittarius.defaultMode",
		Value:  "plan",
	})
	if err != nil {
		t.Fatalf("SettingsSet(project): %v", err)
	}
	select {
	case ev := <-eventCh:
		if ev.Scope != "project" {
			t.Fatalf("settings_changed scope = %q, want project", ev.Scope)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for EventSettingsChanged after project SettingsSet")
	}

	// Drain any duplicate notification for the same write, then verify subsequent
	// read-only settings/get calls against the now-existing remote settings.json
	// emit zero additional settings_changed events.
	time.Sleep(50 * time.Millisecond)
	afterWriteEvents := settingsEvents.Load()
	for i := range 5 {
		if _, err := cli.SettingsGetWithHost(ctx, "global", "stormbox", createdProj.Root); err != nil {
			t.Fatalf("post-write global SettingsGetWithHost[%d]: %v", i, err)
		}
		gotProj, err := cli.SettingsGetWithHost(ctx, "project", "stormbox", createdProj.Root)
		if err != nil {
			t.Fatalf("post-write project SettingsGetWithHost[%d]: %v", i, err)
		}
		if gotProj.Version != writeRes.Version {
			t.Fatalf("post-write read-only settings/get[%d] bumped version %d -> %d", i, writeRes.Version, gotProj.Version)
		}
	}
	time.Sleep(50 * time.Millisecond)
	if got := settingsEvents.Load(); got != afterWriteEvents {
		t.Fatalf("post-write read-only settings/get emitted %d extra settings_changed events, want 0", got-afterWriteEvents)
	}
}
