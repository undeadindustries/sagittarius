package daemon_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/daemon"
	"github.com/undeadindustries/sagittarius/internal/remote"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func shortTempSocketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sag-br-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestBrainRemote_ConsentEnforcementAndEndToEndDaemonBridge(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX remote workspace test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Mock LLM server shared over loopback, recording the Authorization header
	// sent by whichever daemon actually executes the turn.
	var authMu sync.Mutex
	var authHeaders []string
	blockDisconnect := make(chan struct{})
	enteredBlockingTurn := make(chan struct{})
	var enteredOnce sync.Once

	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawReq, _ := io.ReadAll(r.Body)
		authMu.Lock()
		authHeaders = append(authHeaders, r.Header.Get("Authorization"))
		authMu.Unlock()

		var body struct {
			Messages []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(rawReq, &body)

		sawTool := false
		lastUser := ""
		for i := len(body.Messages) - 1; i >= 0; i-- {
			if body.Messages[i].Role == "user" {
				lastUser = string(body.Messages[i].Content)
				for j := i + 1; j < len(body.Messages); j++ {
					if body.Messages[j].Role == "tool" {
						sawTool = true
					}
				}
				break
			}
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		emit := func(chunk map[string]any) {
			b, _ := json.Marshal(chunk)
			_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
		}

		switch {
		case !sawTool && strings.Contains(lastUser, "WRITE_BRAIN_REMOTE"):
			args, _ := json.Marshal(map[string]string{
				"file_path": "brain-remote.txt",
				"content":   "executed-by-remote-daemon\n",
			})
			emit(toolCallChunk("call_br1", "write_file", string(args)))
		case !sawTool && strings.Contains(lastUser, "SURVIVE_DISCONNECT"):
			enteredOnce.Do(func() { close(enteredBlockingTurn) })
			<-blockDisconnect
			args, _ := json.Marshal(map[string]string{
				"file_path": "survived.txt",
				"content":   "remote-daemon-finished-after-laptop-disconnect\n",
			})
			emit(toolCallChunk("call_br2", "write_file", string(args)))
		default:
			emit(map[string]any{
				"id":     "m-br-done",
				"object": "chat.completion.chunk",
				"choices": []map[string]any{{
					"index":         0,
					"delta":         map[string]any{"role": "assistant", "content": "brain-remote done"},
					"finish_reason": "stop",
				}},
			})
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer llm.Close()

	// 1. Set up isolated remote host home + running remote `daemon.Server` subprocess.
	remoteHome := t.TempDir()
	remoteWorkspace := filepath.Join(remoteHome, "work", "repo")
	if err := os.MkdirAll(remoteWorkspace, 0o755); err != nil {
		t.Fatalf("mkdir remote workspace: %v", err)
	}
	remoteSagDir := filepath.Join(remoteHome, ".sagittarius")
	if err := os.MkdirAll(remoteSagDir, 0o700); err != nil {
		t.Fatalf("mkdir remote .sagittarius: %v", err)
	}
	remoteSettings := fmt.Sprintf(`{
  "sagittarius": {
    "sessions": { "autoTitle": "off" },
    "verify": { "autoCheckAfterWrite": false }
  },
  "providers": {
    "active": "remote-prov",
    "custom": {
      "remote-prov": {
        "displayName": "Remote vLLM",
        "wireFormat": "openai-chat",
        "baseUrl": %q,
        "apiKeyEnvVar": "REMOTE_ONLY_API_KEY",
        "defaultModel": "qwen3-coder"
      }
    }
  }
}`, llm.URL+"/v1")
	if err := os.WriteFile(filepath.Join(remoteSagDir, "settings.json"), []byte(remoteSettings), 0o600); err != nil {
		t.Fatalf("write remote settings.json: %v", err)
	}

	sockDir := shortTempSocketDir(t)
	remoteSock := filepath.Join(sockDir, "rem.sock")
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	remCmd := exec.CommandContext(ctx, exe, "--socket", remoteSock)
	remCmd.Env = append(os.Environ(),
		"SAGITTARIUS_DAEMON_TEST_ROLE=fake-remote-daemon",
		"HOME="+remoteHome,
		"SAGITTARIUS_HOME="+remoteHome,
		"SAGITTARIUS_FORCE_FILE_STORAGE=true",
		"REMOTE_ONLY_API_KEY=sk-remote-host-only",
	)
	remCmd.Stderr = os.Stderr
	if err := remCmd.Start(); err != nil {
		t.Fatalf("start remote daemon subprocess: %v", err)
	}
	t.Cleanup(func() {
		_ = remCmd.Process.Kill()
		_ = remCmd.Wait()
	})
	waitForUnixSocket(t, remoteSock, 5*time.Second)

	// 2. Set up laptop client home + fake-ssh shim + laptop `daemon.Server`.
	clientHome := t.TempDir()
	t.Setenv("HOME", clientHome)
	t.Setenv("SAGITTARIUS_HOME", clientHome)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("CLIENT_LAPTOP_API_KEY", "sk-client-laptop-never-crosses-wire")

	clientSagDir := filepath.Join(clientHome, ".sagittarius")
	if err := os.MkdirAll(clientSagDir, 0o700); err != nil {
		t.Fatalf("mkdir client .sagittarius: %v", err)
	}
	clientSettings := fmt.Sprintf(`{
  "sagittarius": {
    "sessions": { "autoTitle": "off" },
    "verify": { "autoCheckAfterWrite": false }
  },
  "providers": {
    "active": "laptop-only-prov",
    "custom": {
      "laptop-only-prov": {
        "displayName": "Laptop Provider",
        "wireFormat": "openai-chat",
        "baseUrl": %q,
        "apiKeyEnvVar": "CLIENT_LAPTOP_API_KEY",
        "defaultModel": "laptop-model"
      }
    }
  }
}`, llm.URL+"/v1")
	if err := os.WriteFile(filepath.Join(clientSagDir, "settings.json"), []byte(clientSettings), 0o600); err != nil {
		t.Fatalf("write client settings.json: %v", err)
	}

	envDump := filepath.Join(t.TempDir(), "ssh_env.json")
	sshScript := installDaemonFakeSSH(t, t.TempDir(), remoteHome, envDump)

	localSock := filepath.Join(sockDir, "loc.sock")
	localSrv, err := daemon.NewServer(daemon.ServerOptions{
		SocketPath:        localSock,
		SkipLoginShellEnv: true,
		SSHBinary:         sshScript,
		SSHBaseEnv: append(os.Environ(),
			"CLIENT_LAPTOP_API_KEY=sk-client-laptop-never-crosses-wire",
		),
		BrainExtraArgs: []string{"--socket", remoteSock},
	})
	if err != nil {
		t.Fatalf("NewServer(local): %v", err)
	}
	srvCtx, srvCancel := context.WithCancel(ctx)
	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		_ = localSrv.ListenAndServe(srvCtx)
	}()
	t.Cleanup(func() {
		srvCancel()
		_ = localSrv.Close()
		<-srvDone
	})
	waitForUnixSocket(t, localSock, 5*time.Second)

	cli, _, err := client.DialOrStartDaemon(ctx, client.DialOptions{
		SocketPath:    localSock,
		ClientName:    "brain-remote-test",
		ClientVersion: "dev",
	})
	if err != nil {
		t.Fatalf("DialOrStartDaemon(local): %v", err)
	}
	defer func() { _ = cli.Close() }()

	// 3. Direct DialBrainRemote without consent refuses with ErrBrainConsentRequired.
	_, _, _, directErr := remote.DialBrainRemote(ctx, remote.BrainDialOptions{
		HostID: "devbox",
		Profile: config.RemoteHostProfile{
			SSH:         "alice@buildbox",
			BrainRemote: config.BrainRemoteConfig{Enabled: true},
		},
		SSHBinary: sshScript,
	})
	if !errors.Is(directErr, remote.ErrBrainConsentRequired) {
		t.Fatalf("expected ErrBrainConsentRequired, got %v", directErr)
	}

	// 4. Save brain-remote host WITHOUT consent; daemon must refuse with -32012
	// before spawning ssh.
	brTrue := true
	if _, err := cli.RemoteSave(ctx, protocol.RemoteSaveParams{
		ID:                 "devbox",
		SSH:                "alice@buildbox",
		BrainRemoteEnabled: &brTrue,
		GrantBrainConsent:  false,
	}); err != nil {
		t.Fatalf("RemoteSave(unconsented): %v", err)
	}

	_, openErr := cli.SessionNew(ctx, protocol.SessionNewParams{
		HostID: "devbox",
		Root:   remoteWorkspace,
		Yolo:   true,
	})
	if !client.IsRPCErrorCode(openErr, protocol.ErrCodeConsentRequired) {
		t.Fatalf("expected ErrCodeConsentRequired (-32012), got %v", openErr)
	}
	if _, statErr := os.Stat(envDump); !os.IsNotExist(statErr) {
		t.Fatalf("expected ssh NOT to be invoked when brain-remote lacks consent")
	}

	// 5. Record explicit per-host consent and open a brain-remote session.
	if _, err := cli.RemoteSave(ctx, protocol.RemoteSaveParams{
		ID:                 "devbox",
		SSH:                "alice@buildbox",
		BrainRemoteEnabled: &brTrue,
		GrantBrainConsent:  true,
	}); err != nil {
		t.Fatalf("RemoteSave(consented): %v", err)
	}

	handle, err := cli.SessionNew(ctx, protocol.SessionNewParams{
		HostID: "devbox",
		Root:   remoteWorkspace,
		Yolo:   true,
	})
	if err != nil {
		t.Fatalf("SessionNew(brain-remote): %v", err)
	}
	if handle.HostID != "devbox" || !handle.Status.BrainRemote || handle.Status.HostID != "devbox" {
		t.Fatalf("unexpected SessionHandle stamping: %+v", handle)
	}

	// 6. Verify SSH child environment is scrubbed of laptop secrets.
	envRaw, err := os.ReadFile(envDump)
	if err != nil {
		t.Fatalf("read ssh env dump: %v", err)
	}
	if strings.Contains(string(envRaw), "CLIENT_LAPTOP_API_KEY") || strings.Contains(string(envRaw), "sk-client-laptop") {
		t.Fatalf("client secret leaked into brain-remote ssh env: %s", string(envRaw))
	}

	// 7. Verify overlays (`providers/list`) reflect the REMOTE daemon's providers,
	// never the laptop client's providers.
	rawProv, err := cli.CallRaw(ctx, protocol.MethodProvidersList, protocol.SessionIDParams{SessionID: handle.SessionID})
	if err != nil {
		t.Fatalf("providers/list: %v", err)
	}
	var provList protocol.ProvidersListResult
	if err := json.Unmarshal(rawProv, &provList); err != nil {
		t.Fatalf("unmarshal providers/list: %v", err)
	}
	if provList.ActiveProviderID != "remote-prov" {
		t.Fatalf("expected activeProviderId remote-prov, got %q", provList.ActiveProviderID)
	}
	for _, p := range provList.Providers {
		if p.ID == "laptop-only-prov" {
			t.Fatalf("unexpected laptop provider %q in brain-remote providers/list", p.ID)
		}
	}

	// 8. Run a full turn on the remote daemon and verify remote key + remote file write.
	doneTurn1 := make(chan struct{}, 1)
	unsub := cli.SubscribeSession(handle.SessionID, func(ev protocol.Event) {
		if ev.Type == protocol.EventTurnDone {
			select {
			case doneTurn1 <- struct{}{}:
			default:
			}
		}
	})
	defer unsub()

	if _, err := cli.SessionAttach(ctx, handle.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach: %v", err)
	}
	if _, err := cli.Prompt(ctx, handle.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "WRITE_BRAIN_REMOTE",
	}}); err != nil {
		t.Fatalf("Prompt(1): %v", err)
	}
	select {
	case <-doneTurn1:
	case <-ctx.Done():
		t.Fatalf("timed out waiting for brain-remote turn 1")
	}

	gotBytes, err := os.ReadFile(filepath.Join(remoteWorkspace, "brain-remote.txt"))
	if err != nil {
		t.Fatalf("read brain-remote.txt: %v", err)
	}
	if string(gotBytes) != "executed-by-remote-daemon\n" {
		t.Fatalf("unexpected brain-remote.txt content: %q", string(gotBytes))
	}

	authMu.Lock()
	if len(authHeaders) == 0 || authHeaders[0] != "Bearer sk-remote-host-only" {
		t.Fatalf("expected remote daemon API key header, got %v", authHeaders)
	}
	authMu.Unlock()

	// 8b. Fork a /btw Side Question on brain-remote and promote it to a standalone
	// conversation; MethodSessionPromote must stamp HostID/BrainRemote and update
	// the proxied handle so SideQuestion becomes false.
	forked, err := cli.SessionFork(ctx, protocol.SessionForkParams{
		ParentSessionID: handle.SessionID,
		SideQuestion:    true,
		Title:           "brain-remote btw",
	})
	if err != nil {
		t.Fatalf("SessionFork(brain-remote): %v", err)
	}
	if !forked.Session.SideQuestion || forked.Session.HostID != "devbox" || !forked.Session.Status.BrainRemote {
		t.Fatalf("unexpected forked brain-remote handle: %+v", forked.Session)
	}
	promoted, err := cli.SessionPromote(ctx, forked.Session.SessionID)
	if err != nil {
		t.Fatalf("SessionPromote(brain-remote): %v", err)
	}
	if promoted.Session.SideQuestion {
		t.Fatalf("promoted brain-remote session still marked SideQuestion=true: %+v", promoted.Session)
	}
	if promoted.Session.HostID != "devbox" || promoted.Session.Status.HostID != "devbox" || !promoted.Session.Status.BrainRemote {
		t.Fatalf("promoted brain-remote session missing host stamping: %+v", promoted.Session)
	}
	attachAfterPromote, err := cli.SessionAttach(ctx, forked.Session.SessionID, 0)
	if err != nil {
		t.Fatalf("SessionAttach(promoted): %v", err)
	}
	if attachAfterPromote.Session.SideQuestion || attachAfterPromote.Session.HostID != "devbox" {
		t.Fatalf("cached proxied handle not updated after promote: %+v", attachAfterPromote.Session)
	}

	// 9. Start a second turn, disconnect the laptop client + laptop daemon
	// mid-turn, and verify the remote daemon finishes the turn autonomously.
	if _, err := cli.Prompt(ctx, handle.SessionID, []protocol.ContentBlock{{
		Type: protocol.ContentText,
		Text: "SURVIVE_DISCONNECT",
	}}); err != nil {
		t.Fatalf("Prompt(2): %v", err)
	}
	select {
	case <-enteredBlockingTurn:
	case <-ctx.Done():
		t.Fatalf("timed out waiting for turn 2 to enter remote LLM")
	}

	// While the proxied turn is in flight, whenIdle shutdown puts the local
	// daemon into draining; both plan/respond and ops/invoke [proceed] on the
	// proxied session must be rejected locally with ErrCodeDaemonDraining.
	sd, sdErr := cli.DaemonShutdown(ctx, true)
	if sdErr != nil {
		t.Fatalf("DaemonShutdown(whenIdle): %v", sdErr)
	}
	if !sd.RestartPending {
		t.Fatalf("DaemonShutdown(whenIdle) = %+v, want RestartPending=true", sd)
	}
	if _, pErr := cli.PlanRespond(ctx, protocol.PlanRespondParams{
		SessionID: handle.SessionID,
		Path:      "docs/plans/x.md",
		Action:    "proceed",
	}); !client.IsRPCErrorCode(pErr, protocol.ErrCodeDaemonDraining) {
		t.Fatalf("proxied PlanRespond while draining err = %v, want ErrCodeDaemonDraining", pErr)
	}
	if _, oErr := cli.OpsInvoke(ctx, protocol.OpsInvokeParams{
		SessionID: handle.SessionID,
		Path:      []string{"proceed"},
		Args:      "docs/plans/x.md",
	}); !client.IsRPCErrorCode(oErr, protocol.ErrCodeDaemonDraining) {
		t.Fatalf("proxied OpsInvoke(/proceed) while draining err = %v, want ErrCodeDaemonDraining", oErr)
	}

	// Sever the laptop client and laptop daemon completely.
	_ = cli.Close()
	srvCancel()
	_ = localSrv.Close()
	<-srvDone

	// Release the remote turn and verify the remote daemon writes survived.txt.
	close(blockDisconnect)

	survivedPath := filepath.Join(remoteWorkspace, "survived.txt")
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, rErr := os.ReadFile(survivedPath)
		if rErr == nil && string(data) == "remote-daemon-finished-after-laptop-disconnect\n" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("remote turn did not finish after laptop disconnect (last err: %v)", rErr)
		}
		time.Sleep(30 * time.Millisecond)
	}
}

func waitForUnixSocket(t *testing.T, sockPath string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		c, err := net.DialTimeout("unix", sockPath, 100*time.Millisecond)
		if err == nil {
			_ = c.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for socket %s: %v", sockPath, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
