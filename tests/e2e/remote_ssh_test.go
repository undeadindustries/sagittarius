package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/remote"
	"github.com/undeadindustries/sagittarius/internal/toolhost"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func writeE2EFakeSSH(t *testing.T, dir, remoteHome, envDumpPath string) string {
	t.Helper()
	scriptPath := filepath.Join(dir, "fake-ssh")
	// Strip OpenSSH flags up to `-- <dest> <remoteCmd...>` and run remoteCmd
	// under an isolated HOME without `sagittarius` on PATH unless provisioned in
	// $HOME/.sagittarius/bin/sagittarius.
	body := fmt.Sprintf(`#!/bin/sh
set -eu
if [ -n %q ]; then
  env > %q
fi
while [ "$#" -gt 0 ]; do
  if [ "$1" = "--" ]; then
    shift
    break
  fi
  shift
done
if [ "$#" -lt 2 ]; then
  echo "fake-ssh: missing destination or remote command" >&2
  exit 255
fi
shift
export HOME=%q
export PATH="/usr/bin:/bin:/usr/sbin:/sbin"
exec /bin/sh -c "$*"
`, envDumpPath, envDumpPath, remoteHome)
	if err := os.WriteFile(scriptPath, []byte(body), 0o755); err != nil {
		t.Fatalf("write fake-ssh: %v", err)
	}
	return scriptPath
}

func startRemoteE2EMockServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/models") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"object": "list",
				"data":   []map[string]any{{"id": mockModel, "object": "model"}},
			})
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}

		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Messages []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(raw, &req)

		toolCount := 0
		lastUser := ""
		lastTool := ""
		for i := len(req.Messages) - 1; i >= 0; i-- {
			if req.Messages[i].Role == "user" {
				lastUser = string(req.Messages[i].Content)
				for j := i + 1; j < len(req.Messages); j++ {
					if req.Messages[j].Role == "tool" {
						toolCount++
						lastTool = string(req.Messages[j].Content)
					}
				}
				break
			}
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		emitTool := func(id, name string, args map[string]any) {
			argBytes, _ := json.Marshal(args)
			emitSSE(w, map[string]any{
				"id":     "m-" + id,
				"object": "chat.completion.chunk",
				"choices": []map[string]any{{
					"index": 0,
					"delta": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{{
							"index": 0,
							"id":    id,
							"type":  "function",
							"function": map[string]any{
								"name":      name,
								"arguments": string(argBytes),
							},
						}},
					},
					"finish_reason": "tool_calls",
				}},
			})
		}

		switch {
		case strings.Contains(lastUser, "REMOTE_FULL_TURN"):
			switch toolCount {
			case 0:
				emitTool("c1", "write_file", map[string]any{
					"file_path": "hello-remote.txt",
					"content":   "alpha line\n",
				})
			case 1:
				emitTool("c2", "edit", map[string]any{
					"file_path":  "hello-remote.txt",
					"old_string": "alpha line",
					"new_string": "beta remote line",
				})
			case 2:
				emitTool("c3", "run_shell_command", map[string]any{
					"command": "cat hello-remote.txt && pwd",
				})
			default:
				emitSSE(w, map[string]any{
					"id":     "m-done",
					"object": "chat.completion.chunk",
					"choices": []map[string]any{{
						"index":         0,
						"delta":         map[string]any{"role": "assistant", "content": "REMOTE_OK: " + lastTool},
						"finish_reason": "stop",
					}},
				})
			}
		case strings.Contains(lastUser, "ATTEMPT_SYMLINK_ESCAPE"):
			if toolCount == 0 {
				emitTool("esc1", "write_file", map[string]any{
					"file_path": "outside-link/escaped.txt",
					"content":   "blocked\n",
				})
			} else {
				emitSSE(w, map[string]any{
					"id":     "m-esc-done",
					"object": "chat.completion.chunk",
					"choices": []map[string]any{{
						"index":         0,
						"delta":         map[string]any{"role": "assistant", "content": "DENIED_AS_EXPECTED"},
						"finish_reason": "stop",
					}},
				})
			}
		default:
			emitSSE(w, map[string]any{
				"id":     "m-plain",
				"object": "chat.completion.chunk",
				"choices": []map[string]any{{
					"index":         0,
					"delta":         map[string]any{"role": "assistant", "content": "ok"},
					"finish_reason": "stop",
				}},
			})
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestE2E_MockRemoteSSH_ProvisionTurnDiffUndoConfinementAndConsent(t *testing.T) {
	skipUnlessMock(t)
	bin := sagittariusBin(t)
	srv := startRemoteE2EMockServer(t)

	clientHome := mockHome(t, srv.URL, mockModel)
	remoteHome := t.TempDir()
	remoteRepo := filepath.Join(remoteHome, "projects", "demo")
	if err := os.MkdirAll(remoteRepo, 0o755); err != nil {
		t.Fatalf("mkdir remoteRepo: %v", err)
	}

	envDump := filepath.Join(t.TempDir(), "ssh-env.txt")
	fakeSSH := writeE2EFakeSSH(t, t.TempDir(), remoteHome, envDump)

	baseEnv := append(mockEnv(clientHome, ""),
		remote.SSHBinEnv+"="+fakeSSH,
		"OPENAI_API_KEY=sk-laptop-secret-must-never-leak",
	)
	localCwd := t.TempDir()

	// 1. Add profile, verify `remote test` detects missing binary, refuse
	// unconfirmed non-TTY provision, then provision with `--yes --proxy-binary`.
	res := invoke(t, bin, localCwd, baseEnv, "remote", "add", "devbox", "alice@devbox.internal", "--default-root", remoteRepo)
	if res.exitCode != 0 {
		t.Fatalf("remote add failed (%d): %s %s", res.exitCode, res.stdout, res.stderr)
	}

	probeBefore := invoke(t, bin, localCwd, baseEnv, "remote", "test", "devbox", "--json")
	if probeBefore.exitCode != 0 {
		t.Fatalf("remote test before provision failed (%d): %s %s", probeBefore.exitCode, probeBefore.stdout, probeBefore.stderr)
	}
	var trBefore protocol.RemoteTestResult
	if err := json.Unmarshal([]byte(probeBefore.stdout), &trBefore); err != nil {
		t.Fatalf("decode remote test JSON: %v\nraw: %s", err, probeBefore.stdout)
	}
	if !trBefore.OK || !trBefore.NeedsProvision || trBefore.RemoteBinaryPath != "" {
		t.Fatalf("expected NeedsProvision=true before install, got %+v", trBefore)
	}

	// Non-interactive provision without --yes must refuse.
	refusedProv := invoke(t, bin, localCwd, baseEnv, "remote", "provision", "devbox", "--proxy-binary", bin)
	if refusedProv.exitCode == 0 {
		t.Fatalf("expected non-TTY provision without --yes to fail")
	}

	okProv := invoke(t, bin, localCwd, baseEnv, "remote", "provision", "devbox", "--yes", "--proxy-binary", bin)
	if okProv.exitCode != 0 {
		t.Fatalf("remote provision --yes failed (%d): %s %s", okProv.exitCode, okProv.stdout, okProv.stderr)
	}
	installedBin := filepath.Join(remoteHome, ".sagittarius", "bin", "sagittarius")
	if fi, err := os.Stat(installedBin); err != nil || fi.Mode().Perm()&0o111 == 0 {
		t.Fatalf("expected executable installed binary at %s, stat err=%v", installedBin, err)
	}

	// 2. Full remote turn (write_file + edit + run_shell_command) + scrubbed env check + /diff + /undo.
	sessEnv := append(mockEnv(clientHome, "remote-e2e-sess-1"),
		remote.SSHBinEnv+"="+fakeSSH,
		"OPENAI_API_KEY=sk-laptop-secret-must-never-leak",
	)
	turnRes := invoke(t, bin, localCwd, sessEnv, "--ssh", "devbox", "-y", "-p", "REMOTE_FULL_TURN")
	if turnRes.exitCode != 0 {
		t.Fatalf("remote headless turn failed (%d):\nstdout: %s\nstderr: %s", turnRes.exitCode, turnRes.stdout, turnRes.stderr)
	}
	if !strings.Contains(turnRes.stdout, "REMOTE_OK:") {
		t.Fatalf("unexpected remote turn stdout: %q", turnRes.stdout)
	}
	gotContent, err := os.ReadFile(filepath.Join(remoteRepo, "hello-remote.txt"))
	if err != nil {
		t.Fatalf("read remote hello-remote.txt: %v", err)
	}
	if string(gotContent) != "beta remote line\n" {
		t.Fatalf("unexpected hello-remote.txt content: %q", string(gotContent))
	}

	// Verify SSH child environment never saw OPENAI_API_KEY.
	dumpedEnv, err := os.ReadFile(envDump)
	if err != nil {
		t.Fatalf("read ssh env dump: %v", err)
	}
	if strings.Contains(string(dumpedEnv), "OPENAI_API_KEY") || strings.Contains(string(dumpedEnv), "sk-laptop-secret") {
		t.Fatalf("API key leaked into ssh subprocess environment:\n%s", string(dumpedEnv))
	}

	diffRes := invoke(t, bin, localCwd, sessEnv, "--ssh", "devbox", "--slash", "/diff")
	if diffRes.exitCode != 0 {
		t.Fatalf("remote /diff failed (%d): %s %s", diffRes.exitCode, diffRes.stdout, diffRes.stderr)
	}
	if !strings.Contains(diffRes.stdout, "hello-remote.txt") || !strings.Contains(diffRes.stdout, "+beta remote line") {
		t.Fatalf("expected unified diff for hello-remote.txt, got:\n%s", diffRes.stdout)
	}

	// Single /undo reverts the edit back to "alpha line\n"; a second /undo removes the created file.
	undo1 := invoke(t, bin, localCwd, sessEnv, "--ssh", "devbox", "--slash", "/undo 2")
	if undo1.exitCode != 0 {
		t.Fatalf("remote /undo 2 failed (%d): %s %s", undo1.exitCode, undo1.stdout, undo1.stderr)
	}
	if _, err := os.Stat(filepath.Join(remoteRepo, "hello-remote.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected hello-remote.txt to be removed after /undo 2, stat err=%v", err)
	}

	// 3. Host-side confinement: symlink escape via CLI turn AND direct wire bypass
	// against the real `sagittarius proxy` binary must both fail with -32009.
	outsideDir := t.TempDir()
	if err := os.Symlink(outsideDir, filepath.Join(remoteRepo, "outside-link")); err != nil {
		t.Fatalf("symlink outsideDir: %v", err)
	}
	escRes := invoke(t, bin, localCwd, baseEnv, "--ssh", "devbox", "-y", "-p", "ATTEMPT_SYMLINK_ESCAPE")
	if escRes.exitCode != 0 {
		t.Fatalf("escape turn exited %d: %s %s", escRes.exitCode, escRes.stdout, escRes.stderr)
	}
	if _, err := os.Stat(filepath.Join(outsideDir, "escaped.txt")); !os.IsNotExist(err) {
		t.Fatalf("symlink escape wrote outside confined workspace!")
	}

	verifyHostWireConfinementAndPTYOrphans(t, fakeSSH, remoteRepo, outsideDir)

	// 4. Brain-remote without consent must exit non-zero without invoking ssh.
	_ = os.Remove(envDump)
	addBR := invoke(t, bin, localCwd, baseEnv, "remote", "add", "brbox", "alice@brbox.internal", "--default-root", remoteRepo, "--brain-remote")
	if addBR.exitCode != 0 {
		t.Fatalf("remote add --brain-remote failed (%d): %s %s", addBR.exitCode, addBR.stdout, addBR.stderr)
	}
	brTurn := invoke(t, bin, localCwd, baseEnv, "--ssh", "brbox", "-y", "-p", "hello")
	if brTurn.exitCode == 0 {
		t.Fatalf("expected unconsented brain-remote CLI invocation to fail")
	}
	if !strings.Contains(brTurn.stderr, "consent") {
		t.Fatalf("expected consent error message on stderr, got: %q", brTurn.stderr)
	}
	if _, err := os.Stat(envDump); !os.IsNotExist(err) {
		t.Fatalf("expected ssh NOT to run when brain-remote lacks consent")
	}
}

func verifyHostWireConfinementAndPTYOrphans(t *testing.T, fakeSSH, remoteRepo, outsideDir string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	remoteCmd, err := remote.BuildRemoteProxyCommand("", remoteRepo)
	if err != nil {
		t.Fatalf("BuildRemoteProxyCommand: %v", err)
	}
	stream, err := remote.StartSSH(ctx, remote.SSHDialOptions{
		Destination:   "alice@devbox.internal",
		RemoteCommand: remoteCmd,
		BatchMode:     true,
		ControlMaster: false,
		SSHBinary:     fakeSSH,
	})
	if err != nil {
		t.Fatalf("StartSSH(proxy): %v", err)
	}
	defer func() { _ = stream.Close() }()

	rh, err := toolhost.Connect(ctx, stream, toolhost.RemoteOptions{
		HostID: "devbox",
		Policy: protocol.HostPolicy{BoundaryEnforced: true},
	})
	if err != nil {
		t.Fatalf("toolhost.Connect: %v", err)
	}

	// Bypass client-side Scheduler checks completely and send raw traversal +
	// symlink escape + protected .git/hooks write directly over the wire.
	for _, badPath := range []string{
		filepath.Join(remoteRepo, "..", "escape.txt"),
		filepath.Join(remoteRepo, "outside-link", "escape.txt"),
		filepath.Join(remoteRepo, ".git", "hooks", "pre-commit"),
	} {
		err := rh.WriteFile(badPath, []byte("nope"), 0o755)
		if !errors.Is(err, os.ErrPermission) {
			t.Fatalf("WriteFile(%q): expected os.ErrPermission (-32009), got %v", badPath, err)
		}
	}
	if _, err := os.Stat(filepath.Join(outsideDir, "escape.txt")); !os.IsNotExist(err) {
		t.Fatalf("wire symlink escape bypassed os.Root confinement!")
	}

	// Start an interactive PTY process that spawns a background child, send
	// resize + stdin, then abruptly close the SSH stream and verify the child
	// process group is reaped with zero orphans.
	proc, err := rh.StartPTY(ctx, tools.ProcessSpec{
		Path: "/bin/sh",
		Args: []string{"-c", "sleep 60 &\necho BG_PID=$!\nread line\necho GOT:$line\nwait"},
		Dir:  remoteRepo,
		Cols: 80,
		Rows: 24,
	})
	if err != nil {
		t.Fatalf("StartPTY: %v", err)
	}
	if resizer, ok := proc.(tools.PTYResizer); ok {
		if err := resizer.Resize(40, 120); err != nil {
			t.Fatalf("PTY Resize: %v", err)
		}
	}
	if _, err := proc.Write([]byte("ping-pty\n")); err != nil {
		t.Fatalf("PTY Write: %v", err)
	}

	var outBuf strings.Builder
	bgPID := 0
	buf := make([]byte, 1024)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		n, rErr := proc.Read(buf)
		if n > 0 {
			outBuf.Write(buf[:n])
			all := outBuf.String()
			if bgPID == 0 {
				if idx := strings.Index(all, "BG_PID="); idx >= 0 {
					rest := all[idx+len("BG_PID="):]
					if nl := strings.IndexAny(rest, "\r\n"); nl > 0 {
						bgPID, _ = strconv.Atoi(strings.TrimSpace(rest[:nl]))
					}
				}
			}
			if bgPID > 0 && strings.Contains(all, "GOT:ping-pty") {
				break
			}
		}
		if rErr != nil {
			break
		}
	}
	if bgPID <= 0 || !strings.Contains(outBuf.String(), "GOT:ping-pty") {
		t.Fatalf("did not observe PTY BG_PID and echoed input; output=%q", outBuf.String())
	}

	// Abruptly sever the SSH stream; remote `sagittarius proxy` sees stdin EOF
	// and must kill every process group it spawned.
	_ = stream.Close()

	killDeadline := time.Now().Add(5 * time.Second)
	for {
		err := syscall.Kill(bgPID, 0)
		if errors.Is(err, syscall.ESRCH) {
			break
		}
		if time.Now().After(killDeadline) {
			_ = syscall.Kill(bgPID, syscall.SIGKILL)
			t.Fatalf("orphan PTY child process %d survived SSH disconnect (err=%v)", bgPID, err)
		}
		time.Sleep(30 * time.Millisecond)
	}
}

func TestE2E_LiveSSH(t *testing.T) {
	sshDest := strings.TrimSpace(os.Getenv("SAGITTARIUS_E2E_SSH"))
	if sshDest == "" {
		t.Skip("live SSH E2E requires SAGITTARIUS_E2E_SSH=<user@host-or-alias>")
	}
	bin := sagittariusBin(t)
	srv := startRemoteE2EMockServer(t)
	clientHome := mockHome(t, srv.URL, mockModel)

	// Create a temporary remote workspace via system ssh and clean it up on exit.
	mkCmd := exec.Command("ssh", "-o", "BatchMode=yes", "--", sshDest, "mktemp -d /tmp/sag-e2e-ssh.XXXXXX")
	out, err := mkCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ssh mktemp on %s: %v (%s)", sshDest, err, strings.TrimSpace(string(out)))
	}
	remoteTmp := strings.TrimSpace(string(out))
	t.Cleanup(func() {
		if strings.HasPrefix(remoteTmp, "/tmp/sag-e2e-ssh.") {
			_ = exec.Command("ssh", "-o", "BatchMode=yes", "--", sshDest, "rm -rf "+remoteTmp).Run()
		}
	})

	env := mockEnv(clientHome, "live-ssh-sess-1")
	localCwd := t.TempDir()

	// 1. Test connectivity probe over real OpenSSH.
	testRes := invoke(t, bin, localCwd, env, "remote", "test", sshDest, "--json")
	if testRes.exitCode != 0 {
		t.Fatalf("remote test %s failed (%d): %s %s", sshDest, testRes.exitCode, testRes.stdout, testRes.stderr)
	}
	var probe protocol.RemoteTestResult
	if err := json.Unmarshal([]byte(testRes.stdout), &probe); err != nil || !probe.OK {
		t.Fatalf("unexpected remote test result: %s (err=%v)", testRes.stdout, err)
	}

	// 2. Ensure a matching proxy binary is available on the remote host (prefer
	// SAGITTARIUS_E2E_PROXY_BIN, then the locally built binary on matching OS/arch,
	// or an already-installed remote binary).
	proxyBin := strings.TrimSpace(os.Getenv("SAGITTARIUS_E2E_PROXY_BIN"))
	if proxyBin == "" && probe.OS == runtime.GOOS && probe.Arch == runtime.GOARCH {
		proxyBin = bin
	}
	if probe.RemoteBinaryPath == "" && proxyBin == "" {
		t.Skipf("remote host %s (%s/%s) has no sagittarius binary and SAGITTARIUS_E2E_PROXY_BIN is unset", sshDest, probe.OS, probe.Arch)
	}
	if proxyBin != "" {
		provRes := invoke(t, bin, localCwd, env, "remote", "provision", sshDest, "--yes", "--proxy-binary", proxyBin)
		if provRes.exitCode != 0 {
			t.Fatalf("remote provision %s failed (%d): %s %s", sshDest, provRes.exitCode, provRes.stdout, provRes.stderr)
		}
	}

	// 3. Full headless turn over real OpenSSH: write, read, and shell execution
	// must run inside remoteTmp on the remote host, never in localCwd.
	sshSpec := sshDest + ":" + remoteTmp
	turnRes := invoke(t, bin, localCwd, env, "--ssh", sshSpec, "--yolo", "-p", "REMOTE_FULL_TURN")
	if turnRes.exitCode != 0 {
		t.Fatalf("live SSH REMOTE_FULL_TURN failed (%d):\nstdout:\n%s\nstderr:\n%s", turnRes.exitCode, turnRes.stdout, turnRes.stderr)
	}
	if _, err := os.Stat(filepath.Join(localCwd, "remote-note.txt")); !os.IsNotExist(err) {
		t.Fatalf("remote-note.txt leaked into localCwd")
	}
	verifyCmd := exec.Command("ssh", "-o", "BatchMode=yes", "--", sshDest, "cat "+remoteTmp+"/remote-note.txt")
	gotRemote, err := verifyCmd.CombinedOutput()
	if err != nil || !strings.Contains(string(gotRemote), "hello-from-remote-e2e") {
		t.Fatalf("expected remote-note.txt on %s, err=%v out=%q", sshDest, err, string(gotRemote))
	}

	// 4. Host-side confinement check over real OpenSSH: symlink escape must be denied.
	if out, err := exec.Command("ssh", "-o", "BatchMode=yes", "--", sshDest, "ln -s /etc "+remoteTmp+"/escape").CombinedOutput(); err != nil {
		t.Fatalf("create remote escape symlink: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	escRes := invoke(t, bin, localCwd, env, "--ssh", sshSpec, "--yolo", "-p", "REMOTE_SYMLINK_ESCAPE")
	if escRes.exitCode != 0 {
		t.Fatalf("live SSH REMOTE_SYMLINK_ESCAPE failed (%d): %s %s", escRes.exitCode, escRes.stdout, escRes.stderr)
	}

	// 5. Brain-remote consent gate over real OpenSSH: unconsented profile must fail closed.
	_ = invoke(t, bin, localCwd, env, "remote", "add", "live-unconsented", sshDest, "--default-root", remoteTmp)
	unconsentedRes := invoke(t, bin, localCwd, env, "--ssh", "live-unconsented", "--brain-remote", "-p", "hello")
	if unconsentedRes.exitCode == 0 {
		t.Fatalf("expected --brain-remote without consent to fail closed, stdout=%q stderr=%q", unconsentedRes.stdout, unconsentedRes.stderr)
	}
}
