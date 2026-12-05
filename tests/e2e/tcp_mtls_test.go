package e2e

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/pkg/client"
)

func TestE2E_MockDaemonTCPmTLSEnrollPromptAndRevoke(t *testing.T) {
	skipUnlessMock(t)
	bin := sagittariusBin(t)
	srv := mockChatServer(t, mockModel, "tcp-e2e.txt", "ok")
	home := mockHome(t, srv.URL, mockModel)
	work := t.TempDir()

	// Enable TCP+mTLS on an ephemeral loopback port in global settings.json.
	settingsPath := filepath.Join(home, ".sagittarius", "settings.json")
	rawSettings, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read mock settings.json: %v", err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(rawSettings, &cfg); err != nil {
		t.Fatalf("decode mock settings.json: %v", err)
	}
	cfg["daemon"] = map[string]any{
		"tcp": map[string]any{
			"enabled": true,
			"listen":  "127.0.0.1:0",
		},
	}
	updated, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatalf("encode settings.json: %v", err)
	}
	if err := os.WriteFile(settingsPath, updated, 0o600); err != nil {
		t.Fatalf("write settings.json: %v", err)
	}

	sockDir, err := os.MkdirTemp("", "sag-e2e-tls-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "daemon.sock")

	env := append(mockEnv(home, ""),
		"SAGITTARIUS_DAEMON_SOCKET="+sockPath,
		"SAGITTARIUS_FORCE_FILE_STORAGE=true",
	)

	// 1. Initialize daemon CA and enroll a prompt-capable client via bundle export.
	if res := invoke(t, bin, work, env, "daemon", "tls", "init", "--san", "127.0.0.1,localhost"); res.exitCode != 0 {
		t.Fatalf("daemon tls init failed: exit=%d stderr=%s", res.exitCode, res.stderr)
	}
	bundlePath := filepath.Join(t.TempDir(), "client-bundle.pem")
	if res := invoke(t, bin, work, env, "daemon", "tls", "enroll", "--name", "e2e-laptop", "--cap", "prompt", "--out", bundlePath); res.exitCode != 0 {
		t.Fatalf("daemon tls enroll failed: exit=%d stderr=%s", res.exitCode, res.stderr)
	}
	if res := invoke(t, bin, work, env, "tls", "import", "--name", "e2e-laptop", "--bundle", bundlePath); res.exitCode != 0 {
		t.Fatalf("tls import failed: exit=%d stderr=%s", res.exitCode, res.stderr)
	}

	// 2. Start daemon in background and wait for Unix + TCP listeners to come up.
	daemonCtx, daemonCancel := context.WithCancel(context.Background())
	daemonCmd := exec.CommandContext(daemonCtx, bin, "daemon", "run", "--socket", sockPath)
	daemonCmd.Dir = work
	daemonCmd.Env = env
	if err := daemonCmd.Start(); err != nil {
		daemonCancel()
		t.Fatalf("start daemon: %v", err)
	}
	t.Cleanup(func() {
		_ = invoke(t, bin, work, env, "daemon", "stop", "--socket", sockPath)
		daemonCancel()
		_ = daemonCmd.Wait()
	})

	var tcpAddr string
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		cli, dErr := client.Dial(ctx, sockPath)
		if dErr == nil {
			info, iErr := cli.DaemonInfo(ctx)
			_ = cli.Close()
			cancel()
			if iErr == nil && info.TCP != nil && info.TCP.Active && info.TCP.Listen != "" {
				tcpAddr = info.TCP.Listen
				break
			}
		} else {
			cancel()
		}
		time.Sleep(50 * time.Millisecond)
	}
	if tcpAddr == "" {
		t.Fatal("daemon TCP+mTLS listener did not become active in time")
	}

	// 3. Verify `daemon status` shows active TCP listener.
	st := invoke(t, bin, work, env, "daemon", "status", "--socket", sockPath)
	if st.exitCode != 0 || !strings.Contains(st.stdout, "tcp=active") || !strings.Contains(st.stdout, tcpAddr) {
		t.Fatalf("expected tcp=active in daemon status, got exit=%d stdout=%q stderr=%q", st.exitCode, st.stdout, st.stderr)
	}

	// 4. Send a one-shot prompt over TCP+mTLS with `sagittarius attach --tls`.
	promptRes := invoke(t, bin, work, env, "attach", "--tls", tcpAddr, "--identity", "e2e-laptop", "--root", work, "-p", "hello over mtls")
	if promptRes.exitCode != 0 || strings.TrimSpace(promptRes.stdout) == "" {
		t.Fatalf("attach --tls prompt failed: exit=%d stdout=%q stderr=%q", promptRes.exitCode, promptRes.stdout, promptRes.stderr)
	}

	// 5. Verify prompt-only cert is refused when requesting --yolo.
	yoloRes := invoke(t, bin, work, env, "attach", "--tls", tcpAddr, "--identity", "e2e-laptop", "--root", work, "--yolo", "-p", "hello")
	if yoloRes.exitCode == 0 {
		t.Fatalf("expected prompt-only cert with --yolo to be denied, got exit 0 stdout=%q", yoloRes.stdout)
	}

	// 6. Revoke cert and verify subsequent reconnect is denied.
	if rev := invoke(t, bin, work, env, "daemon", "tls", "revoke", "e2e-laptop", "--socket", sockPath); rev.exitCode != 0 {
		t.Fatalf("daemon tls revoke failed: exit=%d stderr=%s", rev.exitCode, rev.stderr)
	}
	afterRevoke := invoke(t, bin, work, env, "attach", "--tls", tcpAddr, "--identity", "e2e-laptop", "--root", work, "-p", "should fail")
	if afterRevoke.exitCode == 0 {
		t.Fatalf("expected revoked cert attach --tls to fail, got exit 0 stdout=%q", afterRevoke.stdout)
	}
}
