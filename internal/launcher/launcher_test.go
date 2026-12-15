package launcher_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/daemon"
	"github.com/undeadindustries/sagittarius/internal/launcher"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// startTestDaemon serves a daemon on a short temp socket and returns its path.
func startTestDaemon(t *testing.T) string {
	t.Helper()
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	sockDir, err := os.MkdirTemp("", "sag-launch-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "daemon.sock")

	srv, err := daemon.NewServer(daemon.ServerOptions{SocketPath: sockPath, SkipLoginShellEnv: true})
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
	return sockPath
}

func liveSessionIDs(t *testing.T, ctx context.Context, cli *client.Client, root string) map[string]bool {
	t.Helper()
	res, err := cli.SessionList(ctx, root, "")
	if err != nil {
		t.Fatalf("SessionList: %v", err)
	}
	out := map[string]bool{}
	for _, s := range res.Sessions {
		if s.Live {
			out[s.SessionID] = true
		}
	}
	return out
}

// TestLaunchDesktopStartFailureClosesOnlyOwnedSession verifies a desktop
// binary that fails to start does not leave a session it created running in
// the daemon, while a session that was already live (shared with another
// client) stays open.
func TestLaunchDesktopStartFailureClosesOnlyOwnedSession(t *testing.T) {
	sockPath := startTestDaemon(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cli, err := client.Dial(ctx, sockPath)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = cli.Close() }()
	if _, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "launcher-test", Version: "1"}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	root := t.TempDir()
	missingBinary := filepath.Join(t.TempDir(), "sagittarius-desktop-missing")

	_, err = launcher.LaunchDesktop(ctx, launcher.HandOffRequest{
		DesktopBinary: missingBinary,
		SocketPath:    sockPath,
		WorkDir:       root,
	})
	if err == nil || !strings.Contains(err.Error(), "launch desktop app") {
		t.Fatalf("LaunchDesktop(new) error = %v, want launch failure", err)
	}
	if live := liveSessionIDs(t, ctx, cli, root); len(live) != 0 {
		t.Fatalf("created session left running after failed launch: %v", live)
	}

	shared, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: root})
	if err != nil {
		t.Fatalf("SessionNew(shared): %v", err)
	}
	_, err = launcher.LaunchDesktop(ctx, launcher.HandOffRequest{
		DesktopBinary: missingBinary,
		SocketPath:    sockPath,
		WorkDir:       root,
		Resume:        shared.SessionID,
	})
	if err == nil {
		t.Fatal("LaunchDesktop(resume) succeeded with a missing binary")
	}
	if live := liveSessionIDs(t, ctx, cli, root); !live[shared.SessionID] {
		t.Fatalf("shared session %s was closed by a failed launch; live = %v", shared.SessionID, live)
	}
}

func TestResolveSurfaceMatrix(t *testing.T) {
	t.Parallel()

	guiReady := launcher.EnvProbe{
		IsSSH:         false,
		HasDisplay:    true,
		DesktopBinary: "/Applications/Sagittarius.app/Contents/MacOS/Sagittarius",
	}
	sshSession := launcher.EnvProbe{
		IsSSH:         true,
		HasDisplay:    true,
		DesktopBinary: "/usr/local/bin/sagittarius-desktop",
	}
	noGUIInstalled := launcher.EnvProbe{
		IsSSH:         false,
		HasDisplay:    true,
		DesktopBinary: "",
	}
	headlessHost := launcher.EnvProbe{
		IsSSH:         false,
		HasDisplay:    false,
		DesktopBinary: "/usr/local/bin/sagittarius-desktop",
	}

	cases := []struct {
		name        string
		tui         bool
		gui         bool
		envUI       string
		cfgLaunch   string
		probe       launcher.EnvProbe
		want        launcher.Surface
		errContains string
	}{
		{name: "auto prefers GUI when ready", probe: guiReady, want: launcher.SurfaceGUI},
		{name: "auto falls back to TUI over SSH", probe: sshSession, want: launcher.SurfaceTUI},
		{name: "auto falls back to TUI when no GUI binary", probe: noGUIInstalled, want: launcher.SurfaceTUI},
		{name: "auto falls back to TUI without display", probe: headlessHost, want: launcher.SurfaceTUI},
		{name: "--tui overrides ready GUI", tui: true, probe: guiReady, want: launcher.SurfaceTUI},
		{name: "SAGITTARIUS_UI=tui overrides ready GUI", envUI: "tui", probe: guiReady, want: launcher.SurfaceTUI},
		{name: "ui.launch=tui overrides ready GUI", cfgLaunch: "tui", probe: guiReady, want: launcher.SurfaceTUI},
		{name: "--gui succeeds when ready", gui: true, probe: guiReady, want: launcher.SurfaceGUI},
		{name: "--gui errors with install hint when missing", gui: true, probe: noGUIInstalled, errContains: "not installed"},
		{name: "--gui errors over SSH", gui: true, probe: sshSession, errContains: "SSH"},
		{name: "--gui errors without display", gui: true, probe: headlessHost, errContains: "display"},
		{name: "--tui and --gui conflict", tui: true, gui: true, probe: guiReady, errContains: "cannot use both"},
		{name: "invalid SAGITTARIUS_UI rejected", envUI: "ncurses", probe: guiReady, errContains: "SAGITTARIUS_UI"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := launcher.ResolveSurface(tc.tui, tc.gui, tc.envUI, tc.cfgLaunch, tc.probe)
			if tc.errContains != "" {
				if err == nil || !strings.Contains(err.Error(), tc.errContains) {
					t.Fatalf("ResolveSurface error = %v, want substring %q", err, tc.errContains)
				}
				if strings.Contains(err.Error(), "brew install --cask") {
					t.Fatalf("ResolveSurface error referenced nonexistent Homebrew cask: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ResolveSurface unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("ResolveSurface = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestBuildDesktopArgs(t *testing.T) {
	t.Parallel()
	handle := &protocol.SessionHandle{SessionID: "sess-1", Root: "/repo/a"}

	t.Run("default main window", func(t *testing.T) {
		got := launcher.BuildDesktopArgs("/tmp/d.sock", handle, launcher.HandOffRequest{})
		want := []string{"--socket", "/tmp/d.sock", "--session", "sess-1", "--cwd", "/repo/a"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("default main window with ssh host omits --host for older desktop compatibility", func(t *testing.T) {
		got := launcher.BuildDesktopArgs("/tmp/d.sock", &protocol.SessionHandle{
			SessionID: "sess-1",
			Root:      "/repo/a",
			HostID:    "remote-box",
		}, launcher.HandOffRequest{HostID: "remote-box"})
		want := []string{"--socket", "/tmp/d.sock", "--session", "sess-1", "--cwd", "/repo/a"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("new project window with ssh host", func(t *testing.T) {
		got := launcher.BuildDesktopArgs("/tmp/d.sock", handle, launcher.HandOffRequest{
			HostID:    "remote-box",
			NewWindow: true,
		})
		want := []string{
			"--socket", "/tmp/d.sock",
			"--session", "sess-1",
			"--cwd", "/repo/a",
			"--host", "remote-box",
			"--new-window",
			"--window-kind", "project",
		}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("new chat window with resume", func(t *testing.T) {
		got := launcher.BuildDesktopArgs("/tmp/d.sock", handle, launcher.HandOffRequest{
			Resume:    "sess-1",
			NewWindow: true,
		})
		want := []string{
			"--socket", "/tmp/d.sock",
			"--session", "sess-1",
			"--cwd", "/repo/a",
			"--new-window",
			"--window-kind", "chat",
		}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})
}

func TestResolveSurfaceMissingGUIGuidance(t *testing.T) {
	t.Parallel()

	_, err := launcher.ResolveSurface(false, true, "", "", launcher.EnvProbe{
		IsSSH:         false,
		HasDisplay:    true,
		DesktopBinary: "",
	})
	if err == nil {
		t.Fatal("expected error when --gui is requested without desktop binary")
	}
	msg := err.Error()
	if strings.Contains(msg, "brew install --cask") {
		t.Fatalf("unexpected Homebrew cask instruction in error: %q", msg)
	}
	if !strings.Contains(msg, "--tui") {
		t.Fatalf("expected --tui fallback hint in error: %q", msg)
	}
	if runtime.GOOS == "darwin" && (!strings.Contains(msg, "Sagittarius.app") || !strings.Contains(msg, "make desktop-app")) {
		t.Fatalf("expected Sagittarius.app / make desktop-app hint on darwin, got: %q", msg)
	}
}
