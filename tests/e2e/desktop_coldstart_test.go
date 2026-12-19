package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	// requireDesktopEnv turns a missing Sagittarius.app bundle from a skip
	// into a failure, so CI and pre-commit runs cannot silently pass the
	// desktop regressions by forgetting `make desktop-app`.
	requireDesktopEnv = "SAGITTARIUS_E2E_REQUIRE_DESKTOP"

	// coldStartTimeout bounds the whole desktop --smoke-bootstrap run,
	// including the daemon auto-spawn and the --daemon-protocol probe.
	coldStartTimeout = 20 * time.Second

	// coldStartSettle is how long the process table keeps being sampled
	// after the smoke run exits. A self-spawn storm re-executes within
	// milliseconds, so a short window is enough to catch one.
	coldStartSettle = 2 * time.Second

	// processSampleInterval is the ps polling cadence during the run.
	processSampleInterval = 100 * time.Millisecond

	// bundleHelperDaemon is the only command shape allowed to own the test
	// socket besides the smoke process itself: the bundled CLI helper
	// serving `daemon --socket`.
	bundleHelperDaemon = "/Contents/Helpers/sagittarius daemon"
)

// requireDesktopBundle returns the Sagittarius.app GUI executable next to
// cliBin. It skips when the bundle is absent unless requireDesktopEnv=1,
// in which case the absence is a test failure.
func requireDesktopBundle(t *testing.T, cliBin string) string {
	t.Helper()
	desktopExe := filepath.Join(filepath.Dir(cliBin), "Sagittarius.app", "Contents", "MacOS", "Sagittarius")
	if _, err := os.Stat(desktopExe); err != nil {
		if os.Getenv(requireDesktopEnv) == "1" {
			t.Fatalf("desktop app bundle not built at %s (%s=1; run make desktop-app): %v", desktopExe, requireDesktopEnv, err)
		}
		t.Skipf("desktop app bundle not built at %s (run make desktop-app)", desktopExe)
	}
	return desktopExe
}

// withoutEnv returns env minus every entry for key. The cold-start test
// strips SAGITTARIUS_BIN so the GUI must find its bundled helper exactly as
// it does when launched from Finder.
func withoutEnv(env []string, key string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if !strings.HasPrefix(kv, prefix) {
			out = append(out, kv)
		}
	}
	return out
}

// socketOwner is one process whose command line mentions the test socket.
type socketOwner struct {
	pid     int
	command string
}

// processesMentioning lists processes whose command line contains needle.
// The unique per-test socket path is the needle, so the user's own running
// Sagittarius.app (same bundle path) never pollutes the count.
func processesMentioning(t *testing.T, needle string) []socketOwner {
	t.Helper()
	out, err := exec.Command("ps", "-axo", "pid=,command=").Output()
	if err != nil {
		t.Fatalf("ps: %v", err)
	}
	var owners []socketOwner
	for line := range strings.SplitSeq(string(out), "\n") {
		line = strings.TrimSpace(line)
		if !strings.Contains(line, needle) {
			continue
		}
		pidField, command, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		pid, convErr := strconv.Atoi(pidField)
		if convErr != nil {
			continue
		}
		owners = append(owners, socketOwner{pid: pid, command: strings.TrimSpace(command)})
	}
	return owners
}

// TestE2E_MockDesktopColdStartSpawnsOneDaemon is the regression test for
// the Sagittarius.app self-spawn storm (AD-212). On case-insensitive APFS
// the GUI used to resolve Contents/MacOS/sagittarius to itself and re-exec
// as a "daemon" that booted another GUI, without bound. A cold start with no
// daemon running must spawn exactly one process for the socket: the bundled
// Contents/Helpers/sagittarius daemon. Any extra GUI or daemon is a failure.
func TestE2E_MockDesktopColdStartSpawnsOneDaemon(t *testing.T) {
	skipUnlessMock(t)
	if runtime.GOOS != "darwin" {
		t.Skip("macOS Sagittarius.app cold-start test runs on darwin only")
	}

	cliBin := sagittariusBin(t)
	desktopExe := requireDesktopBundle(t, cliBin)

	home := t.TempDir()
	work := t.TempDir()
	// Unix socket paths are length-limited; t.TempDir() can exceed it.
	sockDir, err := os.MkdirTemp("", "sag-cold-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "daemon.sock")

	env := withoutEnv(mockEnv(home, ""), "SAGITTARIUS_BIN")
	t.Cleanup(func() {
		if r := invoke(t, cliBin, work, env, "daemon", "stop", "--socket", sockPath); r.exitCode != 0 {
			t.Logf("daemon stop: exit=%d stderr=%s", r.exitCode, r.stderr)
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), coldStartTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, desktopExe, "--socket", sockPath, "--smoke-bootstrap")
	cmd.Dir = work
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start desktop smoke: %v", err)
	}
	smokePID := cmd.Process.Pid
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	others := map[int]string{}
	sample := func() {
		for _, p := range processesMentioning(t, sockPath) {
			if p.pid != smokePID {
				others[p.pid] = p.command
			}
		}
	}

	var waitErr error
	ticker := time.NewTicker(processSampleInterval)
	defer ticker.Stop()
running:
	for {
		select {
		case waitErr = <-done:
			break running
		case <-ticker.C:
			sample()
		}
	}
	if waitErr != nil {
		t.Fatalf("desktop --smoke-bootstrap failed: %v\nstdout=%s\nstderr=%s", waitErr, stdout.String(), stderr.String())
	}
	for settle := time.Now().Add(coldStartSettle); time.Now().Before(settle); {
		sample()
		time.Sleep(processSampleInterval)
	}

	var summary struct {
		ProtocolVersion int `json:"protocolVersion"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
		t.Fatalf("unmarshal smoke output %q: %v (stderr=%s)", stdout.String(), err, stderr.String())
	}
	if summary.ProtocolVersion != 2 {
		t.Fatalf("protocolVersion = %d, want 2", summary.ProtocolVersion)
	}

	if len(others) != 1 {
		t.Fatalf("cold start spawned %d processes for the socket, want exactly 1 daemon: %v", len(others), others)
	}
	for pid, command := range others {
		if !strings.Contains(command, bundleHelperDaemon) {
			t.Fatalf("socket owned by pid %d %q, want the bundled helper (%s)", pid, command, bundleHelperDaemon)
		}
	}
}
