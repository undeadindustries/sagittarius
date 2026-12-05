package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestE2E_MockDesktopAppBootstrapHandOff verifies that when the compiled desktop
// binary is present alongside bin/sagittarius, `sagittarius --gui -y` spawns
// the daemon, creates a yolo session in the working directory, and the real
// desktop binary attaches to that session and loads slash operations over
// Protocol v2.
func TestE2E_MockDesktopAppBootstrapHandOff(t *testing.T) {
	skipUnlessMock(t)
	if runtime.GOOS != "darwin" {
		t.Skip("macOS Sagittarius.app smoke test runs on darwin only")
	}

	cliBin := sagittariusBin(t)
	desktopExe := requireDesktopBundle(t, cliBin)

	srv := mockChatServer(t, mockModel, "gui-smoke.txt", "ok")
	home := mockHome(t, srv.URL, mockModel)
	work := t.TempDir()

	sockDir, err := os.MkdirTemp("", "sag-gui-e2e-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "daemon.sock")

	smokeOut := filepath.Join(t.TempDir(), "smoke.json")
	wrapper := filepath.Join(t.TempDir(), "desktop-smoke-wrapper")
	script := "#!/bin/sh\nexec \"" + desktopExe + "\" \"$@\" --smoke-bootstrap > \"" + smokeOut + "\" 2>&1\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	env := append(mockEnv(home, ""),
		"SAGITTARIUS_DAEMON_SOCKET="+sockPath,
		"SAGITTARIUS_DESKTOP_BIN="+wrapper,
		"SAGITTARIUS_ASSUME_DISPLAY=1",
		"SSH_CONNECTION=",
		"SSH_TTY=",
		"SSH_CLIENT=",
	)

	// Register the stop before launching: --gui can spawn the daemon and
	// still fail afterwards, and a detached daemon outlives the test.
	t.Cleanup(func() {
		if r := invoke(t, cliBin, work, env, "daemon", "stop", "--socket", sockPath); r.exitCode != 0 {
			t.Logf("daemon stop: exit=%d stderr=%s", r.exitCode, r.stderr)
		}
	})
	guiRun := invoke(t, cliBin, work, env, "--gui", "-y")
	if guiRun.exitCode != 0 {
		t.Fatalf("sagittarius --gui -y failed: exit=%d stderr=%s", guiRun.exitCode, guiRun.stderr)
	}

	var raw []byte
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		b, rErr := os.ReadFile(smokeOut)
		if rErr == nil && strings.Contains(string(b), "\n") {
			raw = b
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if len(raw) == 0 {
		b, _ := os.ReadFile(smokeOut)
		t.Fatalf("desktop --smoke-bootstrap produced no output: %q", string(b))
	}

	var parsed struct {
		ProtocolVersion int    `json:"protocolVersion"`
		AttachedSession string `json:"attachedSession"`
		Yolo            bool   `json:"yolo"`
		OpsCount        int    `json:"opsCount"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal smoke output %q: %v", string(raw), err)
	}
	if parsed.ProtocolVersion != 2 || parsed.AttachedSession == "" || !parsed.Yolo || parsed.OpsCount == 0 {
		t.Fatalf("unexpected desktop smoke summary: %+v", parsed)
	}
}
