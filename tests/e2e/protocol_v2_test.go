package e2e

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/pkg/client"
)

func TestE2E_MockDaemonAutoSpawnStatusLauncherAndStop(t *testing.T) {
	skipUnlessMock(t)
	bin := sagittariusBin(t)
	srv := mockChatServer(t, mockModel, "daemon-e2e.txt", "ok")
	home := mockHome(t, srv.URL, mockModel)
	work := t.TempDir()

	sockDir, err := os.MkdirTemp("", "sag-e2e-d-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "daemon.sock")

	argsLog := filepath.Join(t.TempDir(), "desktop-args.txt")
	fakeDesktop := filepath.Join(t.TempDir(), "sagittarius-desktop")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsLog + "\n"
	if err := os.WriteFile(fakeDesktop, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	env := append(mockEnv(home, ""),
		"SAGITTARIUS_DAEMON_SOCKET="+sockPath,
		"SAGITTARIUS_DESKTOP_BIN="+fakeDesktop,
		"SAGITTARIUS_ASSUME_DISPLAY=1",
		"SSH_CONNECTION=",
		"SSH_TTY=",
		"SSH_CLIENT=",
	)

	// 1. Before any launch, `sagittarius daemon status` exits 1 (stopped).
	stStopped := invoke(t, bin, work, env, "daemon", "status", "--socket", sockPath)
	if stStopped.exitCode != 1 || !strings.Contains(stStopped.stdout, "stopped") {
		t.Fatalf("expected stopped status, got exit=%d stdout=%q stderr=%q",
			stStopped.exitCode, stStopped.stdout, stStopped.stderr)
	}

	// 2. Launching `sagittarius --gui -y` auto-spawns the daemon, creates a yolo
	// session in `work`, and hands `--socket` + `--session` + `--cwd` to the
	// desktop binary.
	// Register the stop before launching: --gui can spawn the daemon and
	// still fail afterwards, and a detached daemon outlives the test. The
	// explicit stop below makes this a no-op on the happy path.
	t.Cleanup(func() {
		if r := invoke(t, bin, work, env, "daemon", "stop", "--socket", sockPath); r.exitCode != 0 {
			t.Logf("daemon stop: exit=%d stderr=%s", r.exitCode, r.stderr)
		}
	})
	guiRun := invoke(t, bin, work, env, "--gui", "-y")
	if guiRun.exitCode != 0 {
		t.Fatalf("sagittarius --gui -y failed: exit=%d stderr=%s", guiRun.exitCode, guiRun.stderr)
	}

	// Wait briefly for the detached fake desktop script to flush argsLog.
	var desktopArgs string
	for range 20 {
		if raw, rErr := os.ReadFile(argsLog); rErr == nil && len(raw) > 0 {
			desktopArgs = string(raw)
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !strings.Contains(desktopArgs, "--session") || !strings.Contains(desktopArgs, work) {
		t.Fatalf("desktop binary did not receive session hand-off args: %q", desktopArgs)
	}

	// 3. `sagittarius daemon status` now reports running with sessions=1.
	stRunning := invoke(t, bin, work, env, "daemon", "status", "--socket", sockPath)
	if stRunning.exitCode != 0 || !strings.Contains(stRunning.stdout, "running") || !strings.Contains(stRunning.stdout, "sessions=1") {
		t.Fatalf("expected running daemon with 1 session, got exit=%d stdout=%q stderr=%q",
			stRunning.exitCode, stRunning.stdout, stRunning.stderr)
	}

	// 4. Connect with Protocol v2 Go client and verify the handed-off session has
	// Yolo=true and Root=work.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cli, err := client.Dial(ctx, sockPath)
	if err != nil {
		t.Fatalf("client.Dial: %v", err)
	}
	listRes, err := cli.SessionList(ctx, work, "")
	if err != nil || len(listRes.Sessions) != 1 {
		_ = cli.Close()
		t.Fatalf("SessionList = %+v, err=%v", listRes, err)
	}
	snap, err := cli.SessionSnapshot(ctx, listRes.Sessions[0].SessionID)
	_ = cli.Close()
	if err != nil {
		t.Fatalf("SessionSnapshot: %v", err)
	}
	if !snap.Session.Yolo {
		t.Fatalf("handed-off session Yolo = false, want true (-y flag forwarded)")
	}

	// 5. `sagittarius daemon stop` cleanly shuts down the background daemon.
	stopRes := invoke(t, bin, work, env, "daemon", "stop", "--socket", sockPath)
	if stopRes.exitCode != 0 {
		t.Fatalf("daemon stop failed: exit=%d stderr=%s", stopRes.exitCode, stopRes.stderr)
	}
}
