package remote_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/remote"
	"github.com/undeadindustries/sagittarius/internal/toolhost"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// TestMain intercepts synthetic fake-ssh and fake-sagittarius-proxy invocations
// when the test binary re-executes itself.
func TestMain(m *testing.M) {
	switch os.Getenv("SAGITTARIUS_TEST_ROLE") {
	case "fake-ssh":
		os.Exit(runFakeSSHHelper(os.Args[1:]))
	case "fake-proxy":
		os.Exit(runFakeProxyHelper(os.Args[1:]))
	}
	os.Exit(m.Run())
}

func runFakeSSHHelper(args []string) int {
	// Parse ssh flags until `--`, then `<dest>` and `<remoteCmd>`.
	idx := slices.Index(args, "--")
	if idx < 0 || idx+2 >= len(args) {
		fmt.Fprintf(os.Stderr, "fake-ssh: malformed args %v\n", args)
		return 255
	}
	dest := args[idx+1]
	remoteCmd := strings.Join(args[idx+2:], " ")

	if pidLog := os.Getenv("FAKE_SSH_PID_LOG"); pidLog != "" {
		f, err := os.OpenFile(pidLog, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = fmt.Fprintf(f, "%d %s\n", os.Getpid(), dest)
			_ = f.Close()
		}
	}
	if envDump := os.Getenv("FAKE_SSH_ENV_JSON"); envDump != "" {
		b, _ := json.Marshal(os.Environ())
		_ = os.WriteFile(envDump, b, 0o600)
	}

	remoteHome := os.Getenv("FAKE_SSH_REMOTE_HOME")
	cmd := exec.Command("sh", "-c", remoteCmd)
	env := os.Environ()
	if remoteHome != "" {
		env = append(env, "HOME="+remoteHome)
	}
	// Re-arm helper role so `$HOME/.sagittarius/bin/sagittarius` runs fake-proxy.
	env = append(env, "SAGITTARIUS_TEST_ROLE=fake-proxy")
	cmd.Env = env
	cmd.Stderr = os.Stderr

	// Relay stdin/stdout through fake-ssh pipes (rather than sharing parent pipe
	// FDs directly) so killing fake-ssh severs both ends like a real SSH socket.
	childIn, err := cmd.StdinPipe()
	if err != nil {
		return 1
	}
	childOut, err := cmd.StdoutPipe()
	if err != nil {
		return 1
	}
	if err := cmd.Start(); err != nil {
		return 1
	}
	go func() {
		_, _ = io.Copy(childIn, os.Stdin)
		_ = childIn.Close()
	}()
	_, _ = io.Copy(os.Stdout, childOut)
	if err := cmd.Wait(); err != nil {
		if cmd.ProcessState != nil {
			return cmd.ProcessState.ExitCode()
		}
		return 1
	}
	return 0
}

func runFakeProxyHelper(args []string) int {
	if len(args) == 0 || args[0] != "proxy" {
		fmt.Fprintf(os.Stderr, "fake-proxy: expected 'proxy', got %v\n", args)
		return 2
	}
	var root string
	for i := 1; i < len(args); i++ {
		if args[i] == "--root" && i+1 < len(args) {
			root = args[i+1]
			i++
		}
	}
	if root == "" {
		fmt.Fprintln(os.Stderr, "fake-proxy: missing --root")
		return 2
	}
	srv, err := toolhost.NewServer(toolhost.ServerOptions{
		Root:        root,
		HomeDir:     os.Getenv("HOME"),
		BaseEnv:     os.Environ(),
		HostVersion: "v2.0.0-fake",
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake-proxy:", err)
		return 1
	}
	defer func() { _ = srv.Close() }()
	rw := struct {
		*os.File
	}{os.Stdin}
	_ = rw
	if err := srv.Serve(context.Background(), stdioPair{r: os.Stdin, w: os.Stdout}); err != nil {
		return 1
	}
	return 0
}

type stdioPair struct {
	r *os.File
	w *os.File
}

func (s stdioPair) Read(p []byte) (int, error)  { return s.r.Read(p) }
func (s stdioPair) Write(p []byte) (int, error) { return s.w.Write(p) }
func (s stdioPair) Close() error                { return s.w.Close() }

func writeFakeSSHWrapper(t *testing.T, scriptPath, remoteHome, pidLog, envDump string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	script := fmt.Sprintf(`#!/bin/sh
export SAGITTARIUS_TEST_ROLE=fake-ssh
export FAKE_SSH_REMOTE_HOME=%q
export FAKE_SSH_PID_LOG=%q
export FAKE_SSH_ENV_JSON=%q
exec %q "$@"
`, remoteHome, pidLog, envDump, exe)
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake-ssh wrapper: %v", err)
	}

	// Install fake remote `~/.sagittarius/bin/sagittarius` pointing at test binary.
	binDir := filepath.Join(remoteHome, ".sagittarius", "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatalf("MkdirAll remote bin: %v", err)
	}
	proxyLauncher := fmt.Sprintf("#!/bin/sh\nexport SAGITTARIUS_TEST_ROLE=fake-proxy\nexec %q \"$@\"\n", exe)
	if err := os.WriteFile(filepath.Join(binDir, "sagittarius"), []byte(proxyLauncher), 0o755); err != nil {
		t.Fatalf("write fake remote sagittarius: %v", err)
	}
}

func TestScrubbedSSHEnv_NeverLeaksSecrets(t *testing.T) {
	dirty := []string{
		"HOME=/Users/alice",
		"USER=alice",
		"PATH=/usr/bin:/bin",
		"SSH_AUTH_SOCK=/tmp/agent.sock",
		"LANG=en_US.UTF-8",
		"LC_CTYPE=UTF-8",
		"OPENAI_API_KEY=sk-live-secret-123",
		"GEMINI_API_KEY=AIzaSySecret",
		"ANTHROPIC_API_KEY=sk-ant-secret",
		"OPENROUTER_API_KEY=sk-or-secret",
		"GOOGLE_APPLICATION_CREDENTIALS=/secret/sa.json",
		"BRAVE_API_KEY=bsa-secret",
	}
	clean := remote.ScrubbedSSHEnv(dirty)
	joined := strings.Join(clean, "\n")
	for _, secret := range []string{
		"OPENAI_API_KEY", "sk-live-secret-123",
		"GEMINI_API_KEY", "AIzaSySecret",
		"ANTHROPIC_API_KEY", "sk-ant-secret",
		"OPENROUTER_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS", "BRAVE_API_KEY",
	} {
		if strings.Contains(joined, secret) {
			t.Fatalf("ScrubbedSSHEnv leaked %q:\n%s", secret, joined)
		}
	}
	for _, keep := range []string{"HOME=/Users/alice", "SSH_AUTH_SOCK=/tmp/agent.sock", "LC_CTYPE=UTF-8"} {
		if !slices.Contains(clean, keep) {
			t.Fatalf("ScrubbedSSHEnv dropped expected entry %q: %v", keep, clean)
		}
	}
}

func TestBuildSSHArgs_BlocksOptionInjection(t *testing.T) {
	if _, err := remote.BuildSSHArgs(remote.SSHDialOptions{
		Destination:   "-oProxyCommand=evil",
		RemoteCommand: "true",
	}); err == nil {
		t.Fatal("expected option-like destination to be rejected")
	}
	argv, err := remote.BuildSSHArgs(remote.SSHDialOptions{
		Destination:   "alice@buildbox",
		Port:          2222,
		RemoteCommand: "sagittarius proxy --root '/work'",
		BatchMode:     true,
		ControlMaster: false,
	})
	if err != nil {
		t.Fatalf("BuildSSHArgs: %v", err)
	}
	ddIdx := slices.Index(argv, "--")
	if ddIdx < 0 || ddIdx+2 >= len(argv) || argv[ddIdx+1] != "alice@buildbox" {
		t.Fatalf("expected '--' immediately before destination, got %v", argv)
	}
}

func TestParseSSHTargetAndDiscoverAliases(t *testing.T) {
	tmpHome := t.TempDir()
	sshDir := filepath.Join(tmpHome, ".ssh")
	_ = os.MkdirAll(sshDir, 0o700)
	_ = os.WriteFile(filepath.Join(sshDir, "config"), []byte(`
# comment
Host *
  ServerAliveInterval 30
Host devbox staging-box
  HostName 10.0.0.5
Host !bad *.wild
`), 0o600)

	aliases := remote.DiscoverSSHAliases(tmpHome)
	if !slices.Equal(aliases, []string{"devbox", "staging-box"}) {
		t.Fatalf("DiscoverSSHAliases = %v, want [devbox staging-box]", aliases)
	}

	s := &config.Settings{}
	_ = s.SetRemoteHost("devbox", config.RemoteHostProfile{
		SSH:         "alice@10.0.0.5",
		DefaultRoot: "/srv/src/sagittarius",
	})

	resolved, err := remote.ParseSSHTarget("devbox", s)
	if err != nil {
		t.Fatalf("ParseSSHTarget(devbox): %v", err)
	}
	if resolved.Workspace.Key() != "ssh://devbox/srv/src/sagittarius" || resolved.Ephemeral {
		t.Fatalf("unexpected resolved profile target: %+v", resolved)
	}

	adhoc, err := remote.ParseSSHTarget("alice@dev.example.com:/srv/app", s)
	if err != nil {
		t.Fatalf("ParseSSHTarget(adhoc): %v", err)
	}
	if !adhoc.Ephemeral || adhoc.Workspace.HostID != "alice-dev.example.com" || adhoc.Workspace.Root != "/srv/app" {
		t.Fatalf("unexpected adhoc target: %+v", adhoc)
	}
	adhocBob, err := remote.ParseSSHTarget("bob@dev.example.com:/srv/app", s)
	if err != nil {
		t.Fatalf("ParseSSHTarget(bob): %v", err)
	}
	if adhocBob.Workspace.HostID == adhoc.Workspace.HostID {
		t.Fatalf("distinct users collapsed onto same HostID %q", adhoc.Workspace.HostID)
	}
	if !remote.IsReleaseTag("0.30.0 (commit abc1234, built 2026-12-05T00:00:00Z)") {
		t.Fatal("IsReleaseTag rejected version.String() release format")
	}
	if remote.IsReleaseTag("0.30.0-12-gabcdef (commit abcdef, built 2026-12-05T00:00:00Z)") {
		t.Fatal("IsReleaseTag accepted dev git-describe build")
	}
}

func TestBuildSSHArgs_LongHomeFallsBackToShortControlPath(t *testing.T) {
	longHome := filepath.Join(t.TempDir(), "Users", "christopher.anderson.longname")
	t.Setenv("HOME", longHome)

	args, err := remote.BuildSSHArgs(remote.SSHDialOptions{
		Destination:   "alice@devbox",
		RemoteCommand: "true",
		ControlMaster: true,
	})
	if err != nil {
		t.Fatalf("BuildSSHArgs: %v", err)
	}
	var cp string
	for _, a := range args {
		if after, ok := strings.CutPrefix(a, "ControlPath="); ok {
			cp = after
			break
		}
	}
	if cp == "" {
		t.Fatalf("expected fallback ControlPath, got args %v", args)
	}
	// Expanded length = len(cp) - 2 (%C) + 40 (hash) + 17 (.random) must fit macOS 104-byte sun_path.
	if expanded := len(cp) - 2 + 40 + 17; expanded >= 104 {
		t.Fatalf("ControlPath %q expands to %d bytes (>= 104)", cp, expanded)
	}
	if strings.HasPrefix(cp, longHome) {
		t.Fatalf("expected fallback away from long HOME, got %q", cp)
	}
}

func FuzzShellQuote(f *testing.F) {
	if runtime.GOOS == "windows" {
		f.Skip("POSIX sh quoting fuzz test")
	}
	for _, seed := range []string{
		"",
		"simple",
		"/path/with spaces/and'single'quotes",
		"$(touch /tmp/pwned)",
		"`id`",
		"line1\nline2\t$HOME\"double\"\\",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, input string) {
		quoted, err := remote.ShellQuote(input)
		if strings.ContainsRune(input, 0) {
			if err == nil {
				t.Fatalf("ShellQuote accepted NUL byte in %q", input)
			}
			return
		}
		if err != nil {
			t.Fatalf("ShellQuote(%q) unexpected error: %v", input, err)
		}
		var out bytes.Buffer
		cmd := exec.Command("sh", "-c", "printf '%s' "+quoted)
		cmd.Stdout = &out
		if runErr := cmd.Run(); runErr != nil {
			t.Fatalf("sh failed for quoted %q: %v", quoted, runErr)
		}
		if out.String() != input {
			t.Fatalf("round-trip mismatch: got %q, want %q", out.String(), input)
		}
	})
}

func TestPool_FakeSSH_RefcountSecretScrubAndAutoReconnect(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake-ssh shim test")
	}

	tmp := t.TempDir()
	remoteHome := filepath.Join(tmp, "remote-home")
	remoteProj := filepath.Join(remoteHome, "repo")
	if err := os.MkdirAll(remoteProj, 0o755); err != nil {
		t.Fatalf("MkdirAll remoteProj: %v", err)
	}
	if err := os.WriteFile(filepath.Join(remoteProj, "greeting.txt"), []byte("hello over fake-ssh"), 0o644); err != nil {
		t.Fatalf("seed greeting: %v", err)
	}

	fakeSSH := filepath.Join(tmp, "fake-ssh.sh")
	pidLog := filepath.Join(tmp, "pids.log")
	envDump := filepath.Join(tmp, "env.json")
	writeFakeSSHWrapper(t, fakeSSH, remoteHome, pidLog, envDump)

	var (
		statesMu sync.Mutex
		states   []remote.ConnState
	)
	pool := remote.NewPool(remote.PoolOptions{
		BatchMode:     true,
		SSHBinary:     fakeSSH,
		ControlDir:    filepath.Join(tmp, "cm"),
		ClientVersion: "v2.0.0-fake",
		BaseEnv: append(os.Environ(),
			"OPENAI_API_KEY=sk-must-not-leak",
			"ANTHROPIC_API_KEY=sk-ant-must-not-leak",
		),
		OnStateChange: func(ev remote.StateEvent) {
			statesMu.Lock()
			states = append(states, ev.State)
			statesMu.Unlock()
		},
	})
	defer func() { _ = pool.Close() }()

	ctx := context.Background()
	f := false
	req := remote.AcquireRequest{
		HostID: "devbox",
		Root:   remoteProj,
		Profile: config.RemoteHostProfile{
			SSH:           "alice@devbox",
			ControlMaster: &f,
		},
		Policy: protocol.HostPolicy{BoundaryEnforced: true},
	}

	lease1, err := pool.Acquire(ctx, req)
	if err != nil {
		t.Fatalf("Acquire 1: %v", err)
	}
	lease2, err := pool.Acquire(ctx, req)
	if err != nil {
		t.Fatalf("Acquire 2: %v", err)
	}

	// Both leases share a single fake-ssh child process.
	pids := readLoggedPIDs(t, pidLog)
	if len(pids) != 1 {
		t.Fatalf("expected 1 ssh process for 2 leases, got %v", pids)
	}

	// Verify child ssh process never received provider API keys.
	rawEnv, err := os.ReadFile(envDump)
	if err != nil {
		t.Fatalf("read env dump: %v", err)
	}
	if strings.Contains(string(rawEnv), "sk-must-not-leak") || strings.Contains(string(rawEnv), "OPENAI_API_KEY") {
		t.Fatalf("fake-ssh child received provider secret: %s", string(rawEnv))
	}

	got, err := lease1.ReadFile(filepath.Join(remoteProj, "greeting.txt"))
	if err != nil || string(got) != "hello over fake-ssh" {
		t.Fatalf("lease1.ReadFile = %q, %v", got, err)
	}

	// Start a long-lived remote PTY process so we can verify zero orphans on drop.
	sleeper, err := lease1.StartPTY(ctx, tools.ProcessSpec{
		Path: "sh",
		Args: []string{"-c", "echo READY; exec sleep 30"},
		Dir:  remoteProj,
		Rows: 24,
		Cols: 80,
	})
	if err != nil {
		t.Fatalf("lease1.StartPTY(sleep): %v", err)
	}
	readyBuf := make([]byte, 64)
	if _, err := sleeper.Read(readyBuf); err != nil {
		t.Fatalf("read sleeper PTY: %v", err)
	}
	remoteChildPID := sleeper.PID()
	if remoteChildPID <= 0 {
		t.Fatalf("invalid sleeper pid %d", remoteChildPID)
	}

	// Kill the active fake-ssh process to simulate a network drop; pool must
	// transition through StateReconnecting -> StateReady, serve lease2, and
	// remote proxy must tear down the spawned process group (no orphans).
	if err := killPID(pids[0], syscall.SIGKILL); err != nil {
		t.Fatalf("kill fake-ssh %d: %v", pids[0], err)
	}

	orphanDead := false
	orphanDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(orphanDeadline) {
		if kErr := killPID(remoteChildPID, 0); kErr != nil {
			orphanDead = true
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !orphanDead {
		_ = killPID(remoteChildPID, syscall.SIGKILL)
		t.Fatalf("remote child process %d survived ssh disconnect (orphan!)", remoteChildPID)
	}

	deadline := time.Now().Add(5 * time.Second)
	var recovered bool
	for time.Now().Before(deadline) {
		data, rErr := lease2.ReadFile(filepath.Join(remoteProj, "greeting.txt"))
		if rErr == nil && string(data) == "hello over fake-ssh" && len(readLoggedPIDs(t, pidLog)) >= 2 {
			recovered = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !recovered {
		t.Fatalf("pool did not auto-reconnect after ssh drop; states=%v", states)
	}

	statesMu.Lock()
	sawReconnecting := slices.Contains(states, remote.StateReconnecting)
	statesMu.Unlock()
	if !sawReconnecting {
		t.Fatalf("expected StateReconnecting in transitions, got %v", states)
	}

	// Releasing lease1 keeps the link alive; releasing lease2 tears it down.
	lease1.Release()
	if st := lease2.State(); st.State != remote.StateReady {
		t.Fatalf("state after releasing 1 of 2 leases = %s, want ready", st.State)
	}
	lease2.Release()
	if snap := pool.HostSnapshot(); len(snap) != 0 {
		t.Fatalf("expected empty pool snapshot after last release, got %+v", snap)
	}
}

func readLoggedPIDs(t *testing.T, pidLog string) []int {
	t.Helper()
	b, err := os.ReadFile(pidLog)
	if err != nil {
		return nil
	}
	var out []int
	for line := range strings.SplitSeq(strings.TrimSpace(string(b)), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if pid, pErr := strconv.Atoi(fields[0]); pErr == nil && pid > 0 {
			out = append(out, pid)
		}
	}
	return out
}

func TestBuildRemoteProxyCommand(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		proxyPath    string
		root         string
		runAsUser    []string
		wantContains []string
		wantNot      []string
		wantErr      bool
	}{
		{
			name:      "default without runAsUser",
			proxyPath: "",
			root:      "/srv/app",
			wantContains: []string{
				`if [ -x "$HOME/.sagittarius/bin/sagittarius" ]`,
				`proxy --root '/srv/app'`,
			},
			wantNot: []string{"sudo -n -u"},
		},
		{
			name:      "custom proxyPath without runAsUser",
			proxyPath: "/opt/bin/sagittarius",
			root:      "/srv/app",
			runAsUser: []string{""},
			wantContains: []string{
				`exec '/opt/bin/sagittarius' proxy --root '/srv/app'`,
			},
			wantNot: []string{"sudo -n -u"},
		},
		{
			name:      "default with runAsUser stages HOME binary before PATH with -H",
			proxyPath: "",
			root:      "/srv/my app",
			runAsUser: []string{"www-data"},
			wantContains: []string{
				`src="$HOME/.sagittarius/bin/sagittarius"`,
				`for base in /var/tmp /tmp; do`,
				`[ -d "$d" ] && [ -O "$d" ] && [ ! -L "$d" ]`,
				`! cmp -s "$src" "$cand" 2>/dev/null`,
				`cp "$src" "$tmp" && chmod 755 "$tmp" && mv -f "$tmp" "$cand"`,
				`exec sudo -n -H -u 'www-data' -- "$dst" proxy --root '/srv/my app'`,
				`elif p="$(command -v sagittarius 2>/dev/null)"; then exec sudo -n -H -u 'www-data' -- "$p" proxy --root '/srv/my app'`,
				`else exec sudo -n -H -u 'www-data' -- sagittarius proxy --root '/srv/my app'`,
			},
			wantNot: []string{`sudo -n -u`},
		},
		{
			name:      "custom proxyPath with runAsUser passes -H",
			proxyPath: "/usr/local/bin/sagittarius",
			root:      "/srv/app",
			runAsUser: []string{"appuser"},
			wantContains: []string{
				`exec sudo -n -H -u 'appuser' -- '/usr/local/bin/sagittarius' proxy --root '/srv/app'`,
			},
		},
		{
			name:      "root with quotes and shell metacharacters safely quoted",
			proxyPath: "",
			root:      "/srv/a'b$(id)/app",
			runAsUser: []string{"www-data"},
			wantContains: []string{
				`--root '/srv/a'\''b$(id)/app'`,
			},
		},
		{
			name:      "invalid runAsUser rejected",
			proxyPath: "",
			root:      "/srv/app",
			runAsUser: []string{"root;id"},
			wantErr:   true,
		},
		{
			name:      "flag-like runAsUser rejected",
			proxyPath: "",
			root:      "/srv/app",
			runAsUser: []string{"-u"},
			wantErr:   true,
		},
		{
			name:      "multiple runAsUser args rejected",
			proxyPath: "",
			root:      "/srv/app",
			runAsUser: []string{"a", "b"},
			wantErr:   true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := remote.BuildRemoteProxyCommand(tc.proxyPath, tc.root, tc.runAsUser...)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("BuildRemoteProxyCommand() = %q, nil; want error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("BuildRemoteProxyCommand(): %v", err)
			}
			for _, sub := range tc.wantContains {
				if !strings.Contains(got, sub) {
					t.Errorf("command %q missing %q", got, sub)
				}
			}
			for _, sub := range tc.wantNot {
				if strings.Contains(got, sub) {
					t.Errorf("command %q unexpectedly contains %q", got, sub)
				}
			}
		})
	}
}

func TestBuildRemoteProxyCommand_StagesHomeBinaryAndReusesUnchanged(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell staging test")
	}

	tmp := t.TempDir()
	fakeHome := filepath.Join(tmp, "home")
	homeBinDir := filepath.Join(fakeHome, ".sagittarius", "bin")
	if err := os.MkdirAll(homeBinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	homeBin := filepath.Join(homeBinDir, "sagittarius")
	if err := os.WriteFile(homeBin, []byte("#!/bin/sh\necho HOME_V1\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Put a stale sagittarius earlier in PATH alongside a fake sudo shim that
	// prints its argv so we verify -H and staged binary precedence.
	shimDir := filepath.Join(tmp, "shims")
	if err := os.MkdirAll(shimDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shimDir, "sagittarius"), []byte("#!/bin/sh\necho STALE_PATH\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fakeSudo := "#!/bin/sh\nprintf '%s\\n' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(shimDir, "sudo"), []byte(fakeSudo), 0o755); err != nil {
		t.Fatal(err)
	}

	cmdStr, err := remote.BuildRemoteProxyCommand("", "/srv/my app", "www-data")
	if err != nil {
		t.Fatalf("BuildRemoteProxyCommand: %v", err)
	}
	runCmd := func() []string {
		t.Helper()
		c := exec.Command("sh", "-c", cmdStr)
		c.Env = []string{
			"HOME=" + fakeHome,
			"PATH=" + shimDir + ":/usr/bin:/bin",
		}
		out, runErr := c.CombinedOutput()
		if runErr != nil {
			t.Fatalf("sh -c failed: %v\noutput: %s", runErr, string(out))
		}
		return strings.Split(strings.TrimSpace(string(out)), "\n")
	}

	args1 := runCmd()
	// Expect: -n, -H, -u, www-data, --, <staged-dst>, proxy, --root, /srv/my app
	if len(args1) != 9 || args1[0] != "-n" || args1[1] != "-H" || args1[2] != "-u" || args1[3] != "www-data" || args1[4] != "--" || args1[6] != "proxy" || args1[7] != "--root" || args1[8] != "/srv/my app" {
		t.Fatalf("unexpected sudo argv: %q", args1)
	}
	stagedPath := args1[5]
	if strings.HasPrefix(stagedPath, fakeHome) {
		t.Fatalf("staged binary %q must live outside 0700 $HOME %q", stagedPath, fakeHome)
	}
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(stagedPath)) })

	gotBytes, err := os.ReadFile(stagedPath)
	if err != nil || !strings.Contains(string(gotBytes), "HOME_V1") {
		t.Fatalf("staged binary contents = %q, %v; want HOME_V1", string(gotBytes), err)
	}
	st1, err := os.Stat(stagedPath)
	if err != nil {
		t.Fatal(err)
	}
	if st1.Mode().Perm() != 0o755 {
		t.Fatalf("staged binary mode = %o, want 0755", st1.Mode().Perm())
	}

	// Second run with unchanged binary must reuse the staged file (same inode/mtime).
	args2 := runCmd()
	if args2[5] != stagedPath {
		t.Fatalf("second run staged path = %q, want %q", args2[5], stagedPath)
	}
	st2, err := os.Stat(stagedPath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(st1, st2) {
		t.Fatal("unchanged binary was unnecessarily re-copied on second run")
	}

	// Updating $HOME/.sagittarius/bin/sagittarius must refresh the staged copy.
	if err := os.WriteFile(homeBin, []byte("#!/bin/sh\necho HOME_V2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = runCmd()
	gotBytes2, err := os.ReadFile(stagedPath)
	if err != nil || !strings.Contains(string(gotBytes2), "HOME_V2") {
		t.Fatalf("updated staged binary contents = %q, %v; want HOME_V2", string(gotBytes2), err)
	}
}

func TestSSHStreamFormatError_SudoExecErrorsAvoidMisleadingSSHHint(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh test")
	}

	cases := []struct {
		name   string
		stderr string
		want   string
	}{
		{
			name:   "sudo unable to execute",
			stderr: "sudo: unable to execute /home/alice/.sagittarius/bin/sagittarius: Permission denied",
			want:   "could not execute the remote sagittarius binary",
		},
		{
			name:   "sudo generic permission denied",
			stderr: "sudo: /opt/private/sagittarius: permission denied",
			want:   "could not execute the remote sagittarius binary",
		},
		{
			name:   "sudo nopasswd required",
			stderr: "sudo: a password is required",
			want:   "NOPASSWD sudoers permission",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			fakeSSH := filepath.Join(tmp, "fake-ssh.sh")
			script := fmt.Sprintf("#!/bin/sh\necho %q >&2\nexit 1\n", tc.stderr)
			if err := os.WriteFile(fakeSSH, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			stream, err := remote.StartSSH(context.Background(), remote.SSHDialOptions{
				Destination:   "alice@devbox",
				RemoteCommand: "true",
				SSHBinary:     fakeSSH,
				RunAsUser:     "www-data",
			})
			if err != nil {
				t.Fatalf("StartSSH: %v", err)
			}
			waitErr := stream.Wait()
			_ = stream.Close()
			formatted := stream.FormatError(waitErr)
			if formatted == nil {
				t.Fatal("FormatError returned nil")
			}
			msg := formatted.Error()
			if !strings.Contains(msg, tc.want) {
				t.Fatalf("FormatError = %q, want substring %q", msg, tc.want)
			}
			if strings.Contains(msg, "run `ssh ") {
				t.Fatalf("FormatError leaked misleading ssh hint: %q", msg)
			}
		})
	}
}

func TestResolveAndCreateRemoteDir_RunAsUser(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh fake-ssh test")
	}

	tmp := t.TempDir()
	cmdLog := filepath.Join(tmp, "cmd.log")
	fakeSSH := filepath.Join(tmp, "fake-ssh.sh")
	// Fake ssh logs the remote command (last arg after -- <dest>) and echoes /srv/app.
	script := fmt.Sprintf(`#!/bin/sh
while [ "$#" -gt 0 ]; do
  if [ "$1" = "--" ]; then
    shift 2
    break
  fi
  shift
done
printf '%%s\n' "$*" > %q
printf '/srv/app\n'
`, cmdLog)
	if err := os.WriteFile(fakeSSH, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	f := false
	opts := remote.ProbeOptions{
		Profile: config.RemoteHostProfile{
			SSH:           "alice@devbox",
			ControlMaster: &f,
		},
		BatchMode: true,
		SSHBinary: fakeSSH,
		RunAsUser: "www-data",
	}

	resolved, err := remote.ResolveRemoteDir(context.Background(), opts, "/srv/app")
	if err != nil || resolved != "/srv/app" {
		t.Fatalf("ResolveRemoteDir = (%q, %v), want (/srv/app, nil)", resolved, err)
	}
	logged, err := os.ReadFile(cmdLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(strings.TrimSpace(string(logged)), "sudo -n -H -u 'www-data' -- sh -c ") {
		t.Fatalf("ResolveRemoteDir remote command = %q, want sudo -n -H -u 'www-data' -- sh -c ...", string(logged))
	}

	created, err := remote.CreateRemoteDir(context.Background(), opts, "/srv/new app", true)
	if err != nil || created != "/srv/app" {
		t.Fatalf("CreateRemoteDir = (%q, %v), want (/srv/app, nil)", created, err)
	}
	logged, err = os.ReadFile(cmdLog)
	if err != nil {
		t.Fatal(err)
	}
	cmdText := strings.TrimSpace(string(logged))
	if !strings.HasPrefix(cmdText, "sudo -n -H -u 'www-data' -- sh -c ") || !strings.Contains(cmdText, "mkdir -p --") || !strings.Contains(cmdText, "git init -q --") {
		t.Fatalf("CreateRemoteDir remote command = %q, want wrapped mkdir + git init", cmdText)
	}

	// Invalid RunAsUser must fail before touching SSH.
	badOpts := opts
	badOpts.RunAsUser = "-evil;id"
	if _, err := remote.ResolveRemoteDir(context.Background(), badOpts, "/srv/app"); err == nil {
		t.Fatal("ResolveRemoteDir accepted invalid RunAsUser")
	}
	if _, err := remote.CreateRemoteDir(context.Background(), badOpts, "/srv/app", false); err == nil {
		t.Fatal("CreateRemoteDir accepted invalid RunAsUser")
	}
}

func TestExecSSH_CancelKillsProcessGroup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX process-group cancellation test")
	}

	tmp := t.TempDir()
	started := filepath.Join(tmp, "started")
	fakeSSH := filepath.Join(tmp, "fake-ssh.sh")
	// Spawn a background grandchild holding stdout/stderr open for 30s so a
	// single-PID Kill would leave ExecSSH blocked waiting for pipe EOF.
	script := "#!/bin/sh\nsleep 30 &\n: > " + started + "\nwait\n"
	if err := os.WriteFile(fakeSSH, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake-ssh: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if _, err := os.Stat(started); err == nil {
					cancel()
					return
				}
			}
		}
	}()

	start := time.Now()
	_, _, err := remote.ExecSSH(ctx, remote.SSHDialOptions{
		Destination:   "alice@devbox",
		RemoteCommand: "echo hi",
		BatchMode:     true,
		SSHBinary:     fakeSSH,
	}, nil)
	elapsed := time.Since(start)
	cancel()
	<-done

	if err == nil {
		t.Fatal("ExecSSH succeeded after context cancellation, want error")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("ExecSSH took %v to cancel with grandchild holding pipes, want < 2s", elapsed)
	}
}
