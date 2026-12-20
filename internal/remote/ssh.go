package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/undeadindustries/sagittarius/internal/config"
)

const (
	// SSHBinEnv overrides the system `ssh` executable path (used by
	// deterministic fake-ssh transport tests).
	SSHBinEnv = "SAGITTARIUS_SSH_BIN"

	stderrRingCap = 64 * 1024
	// macOS sockaddr_un.sun_path is 104 bytes (103 + NUL). OpenSSH expands
	// %C to a 40-char SHA1 hex digest (replacing 2 chars = +38) and binds a
	// temporary socket "<path>.<16 random chars>" (+17) before link().
	maxExpandedControlPathLen = 103
	controlPathTokenExpansion = 40 - len("%C") + 17
	maxControlPathPatternLen  = maxExpandedControlPathLen - controlPathTokenExpansion
	defaultRemoteProxy        = "$HOME/.sagittarius/bin/sagittarius"
)

// ScrubbedSSHEnv filters base (or os.Environ() when nil) down to a strict
// allowlist of non-secret OS, locale, and SSH agent variables so provider API
// keys in the user's shell environment never reach ssh SendEnv or ProxyCommand.
func ScrubbedSSHEnv(base []string) []string {
	if base == nil {
		base = os.Environ()
	}
	out := make([]string, 0, 12)
	for _, entry := range base {
		k, _, ok := strings.Cut(entry, "=")
		if !ok || k == "" {
			continue
		}
		if allowSSHEnvKey(k) {
			out = append(out, entry)
		}
	}
	return out
}

func allowSSHEnvKey(k string) bool {
	switch k {
	case "HOME", "USER", "LOGNAME", "PATH",
		"SSH_AUTH_SOCK", "SSH_AGENT_PID", "KRB5CCNAME",
		"LANG", "TERM", "TMPDIR", "SYSTEMROOT":
		return true
	default:
		return strings.HasPrefix(k, "LC_")
	}
}

// ShellQuote wraps s in POSIX single quotes (`'...'`), escaping embedded single
// quotes as `'\”`. Inputs containing NUL bytes are rejected because POSIX
// shell argv strings cannot represent NULs safely.
func ShellQuote(s string) (string, error) {
	if strings.ContainsRune(s, 0) {
		return "", errors.New("remote: shell argument contains NUL byte")
	}
	if s == "" {
		return "''", nil
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'", nil
}

// ValidateSSHDestination rejects empty, whitespace-containing, or option-like
// (`-oProxyCommand=...`) SSH destinations.
func ValidateSSHDestination(dest string) error {
	d := strings.TrimSpace(dest)
	if d == "" {
		return errors.New("ssh destination is required")
	}
	if strings.HasPrefix(d, "-") {
		return fmt.Errorf("invalid ssh destination %q: must not start with '-'", dest)
	}
	if strings.ContainsAny(d, " \t\r\n\x00") {
		return fmt.Errorf("invalid ssh destination %q: contains whitespace or control characters", dest)
	}
	return nil
}

// BuildRemoteProxyCommand constructs the POSIX shell command executed on the
// remote host to launch `sagittarius proxy --root <remoteRoot>`.
// When proxyPath is empty and no runAsUser is set, it tries
// `~/.sagittarius/bin/sagittarius` first and falls back to `sagittarius` on PATH.
// When an optional runAsUser is provided, it validates the POSIX username and
// launches the proxy via non-interactive `sudo -n -H -u <user> -- ...`. If no
// custom proxyPath is set and `$HOME/.sagittarius/bin/sagittarius` exists, it
// stages that binary into a world-traversable, login-user-owned directory
// outside `$HOME` (`/var/tmp/sagittarius-bin-$(id -u)`, falling back to
// `/tmp/sagittarius-bin-$(id -u)`) so `<user>` can execute it even when `$HOME`
// or `$HOME/.sagittarius` is 0700 while keeping binary precedence consistent
// with ProbeHost.
func BuildRemoteProxyCommand(proxyPath, remoteRoot string, runAsUser ...string) (string, error) {
	if len(runAsUser) > 1 {
		return "", errors.New("build remote proxy command: at most one runAsUser may be specified")
	}
	rawUser := ""
	if len(runAsUser) == 1 {
		rawUser = runAsUser[0]
	}
	cleanUser, err := config.ValidateRunAsUser(rawUser)
	if err != nil {
		return "", fmt.Errorf("validate runAsUser: %w", err)
	}
	quotedRoot, err := ShellQuote(remoteRoot)
	if err != nil {
		return "", fmt.Errorf("quote remote root: %w", err)
	}
	custom := strings.TrimSpace(proxyPath)
	hasCustom := custom != "" && !strings.HasPrefix(custom, "local:")

	if cleanUser == "" {
		if hasCustom {
			quotedBin, qErr := ShellQuote(custom)
			if qErr != nil {
				return "", fmt.Errorf("quote proxy path: %w", qErr)
			}
			return fmt.Sprintf("exec %s proxy --root %s", quotedBin, quotedRoot), nil
		}
		return fmt.Sprintf(
			`if [ -x "$HOME/.sagittarius/bin/sagittarius" ]; then exec "$HOME/.sagittarius/bin/sagittarius" proxy --root %s; else exec sagittarius proxy --root %s; fi`,
			quotedRoot, quotedRoot,
		), nil
	}

	quotedUser, err := ShellQuote(cleanUser)
	if err != nil {
		return "", fmt.Errorf("quote runAsUser: %w", err)
	}
	if hasCustom {
		quotedBin, qErr := ShellQuote(custom)
		if qErr != nil {
			return "", fmt.Errorf("quote proxy path: %w", qErr)
		}
		return fmt.Sprintf("exec sudo -n -H -u %s -- %s proxy --root %s", quotedUser, quotedBin, quotedRoot), nil
	}
	return fmt.Sprintf(
		`src="$HOME/.sagittarius/bin/sagittarius"; `+
			`if [ -x "$src" ]; then `+
			`uid="$(id -u)"; dst=""; `+
			`for base in /var/tmp /tmp; do `+
			`d="$base/sagittarius-bin-$uid"; `+
			`if [ ! -e "$d" ] && [ ! -L "$d" ]; then mkdir -m 755 "$d" 2>/dev/null || true; fi; `+
			`if [ -d "$d" ] && [ -O "$d" ] && [ ! -L "$d" ]; then `+
			`chmod 755 "$d" 2>/dev/null || continue; `+
			`cand="$d/sagittarius"; `+
			`if [ -L "$cand" ]; then rm -f "$cand" 2>/dev/null || continue; fi; `+
			`if [ ! -x "$cand" ] || ! cmp -s "$src" "$cand" 2>/dev/null; then `+
			`tmp="$d/.sagittarius.$$"; `+
			`if cp "$src" "$tmp" && chmod 755 "$tmp" && mv -f "$tmp" "$cand"; then :; else rm -f "$tmp" 2>/dev/null || true; continue; fi; `+
			`fi; `+
			`dst="$cand"; break; `+
			`fi; `+
			`done; `+
			`if [ -n "$dst" ]; then exec sudo -n -H -u %s -- "$dst" proxy --root %s; else exec sudo -n -H -u %s -- "$src" proxy --root %s; fi; `+
			`elif p="$(command -v sagittarius 2>/dev/null)"; then `+
			`exec sudo -n -H -u %s -- "$p" proxy --root %s; `+
			`else `+
			`exec sudo -n -H -u %s -- sagittarius proxy --root %s; `+
			`fi`,
		quotedUser, quotedRoot,
		quotedUser, quotedRoot,
		quotedUser, quotedRoot,
		quotedUser, quotedRoot,
	), nil
}

// BuildRemoteBridgeCommand constructs the POSIX shell command executed on the
// remote host to attach stdio to the remote user's `sagittarius daemon bridge`.
func BuildRemoteBridgeCommand(proxyPath string, extraArgs ...string) (string, error) {
	var tail strings.Builder
	for _, arg := range extraArgs {
		if strings.TrimSpace(arg) == "" {
			continue
		}
		q, err := ShellQuote(arg)
		if err != nil {
			return "", fmt.Errorf("quote bridge arg: %w", err)
		}
		tail.WriteByte(' ')
		tail.WriteString(q)
	}
	suffix := tail.String()

	custom := strings.TrimSpace(proxyPath)
	if custom != "" && !strings.HasPrefix(custom, "local:") {
		quotedBin, qErr := ShellQuote(custom)
		if qErr != nil {
			return "", fmt.Errorf("quote proxy path: %w", qErr)
		}
		return fmt.Sprintf("exec %s daemon bridge%s", quotedBin, suffix), nil
	}
	return fmt.Sprintf(
		`if [ -x "$HOME/.sagittarius/bin/sagittarius" ]; then exec "$HOME/.sagittarius/bin/sagittarius" daemon bridge%s; else exec sagittarius daemon bridge%s; fi`,
		suffix, suffix,
	), nil
}

// SSHDialOptions configures one SSH transport invocation (OpenSSH subprocess
// or in-process GCP IAP SSH session).
type SSHDialOptions struct {
	Destination   string
	IAP           *config.GCPIAPConfig
	Port          int
	RemoteCommand string
	BatchMode     bool
	ControlMaster bool
	ControlDir    string
	SSHBinary     string
	BaseEnv       []string
	RunAsUser     string
}

// BuildSSHArgs validates opts and builds the `ssh` argument vector (excluding
// argv[0]). `--` always precedes Destination to block option injection.
func BuildSSHArgs(opts SSHDialOptions) ([]string, error) {
	if err := ValidateSSHDestination(opts.Destination); err != nil {
		return nil, err
	}
	if strings.TrimSpace(opts.RemoteCommand) == "" {
		return nil, errors.New("remote command is required")
	}

	args := []string{
		"-T",
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=3",
		"-o", "ConnectTimeout=15",
	}
	if opts.BatchMode {
		args = append(args, "-o", "BatchMode=yes")
	}
	if opts.ControlMaster && runtime.GOOS != "windows" {
		if sockPattern := resolveControlSocketPattern(opts.ControlDir); sockPattern != "" {
			args = append(args,
				"-o", "ControlMaster=auto",
				"-o", "ControlPersist=60s",
				"-o", "ControlPath="+sockPattern,
			)
		}
	}
	if opts.Port > 0 {
		args = append(args, "-p", strconv.Itoa(opts.Port))
	}
	args = append(args, "--", strings.TrimSpace(opts.Destination), opts.RemoteCommand)
	return args, nil
}

func resolveControlSocketPattern(explicitDir string) string {
	dir := strings.TrimSpace(explicitDir)
	if dir != "" {
		if err := os.MkdirAll(dir, 0o700); err == nil {
			cand := filepath.Join(dir, "cm-%C")
			if len(cand) <= maxControlPathPatternLen {
				return cand
			}
		}
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		runDir := filepath.Join(home, ".sagittarius", "run")
		cand := filepath.Join(runDir, "cm-%C")
		if len(cand) <= maxControlPathPatternLen {
			if err := os.MkdirAll(runDir, 0o700); err == nil {
				return cand
			}
		}
	}
	uid := os.Geteuid()
	fallbackDir := filepath.Join("/tmp", fmt.Sprintf("sag-ssh-%d", uid))
	cand := filepath.Join(fallbackDir, "cm-%C")
	if len(cand) > maxControlPathPatternLen {
		return ""
	}
	if err := os.MkdirAll(fallbackDir, 0o700); err != nil {
		return ""
	}
	info, err := os.Lstat(fallbackDir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 || !isOwnedByCurrentUser(info) {
		return ""
	}
	return cand
}

func resolveSSHBinary(override string) string {
	if s := strings.TrimSpace(override); s != "" {
		return s
	}
	if envBin := strings.TrimSpace(os.Getenv(SSHBinEnv)); envBin != "" {
		return envBin
	}
	return "ssh"
}

// SSHStream wraps a live `ssh` child process or an in-process *ssh.Session
// as an io.ReadWriteCloser suitable for jsonrpc.New / toolhost.Connect,
// capturing bounded stderr diagnostics.
type SSHStream struct {
	cmd       *exec.Cmd
	sess      *ssh.Session
	stdin     io.WriteCloser
	stdout    io.ReadCloser
	stderr    *ringBuffer
	dest      string
	runAsUser string
	closeOnce sync.Once
	waitOnce  sync.Once
	waitErr   error
}

// StartSSH spawns `ssh` with scrubbed environment variables (or opens an
// in-process SSH session over Google Cloud IAP when opts.IAP != nil) and
// returns its bidirectional stdio stream.
func StartSSH(ctx context.Context, opts SSHDialOptions) (*SSHStream, error) {
	if opts.IAP != nil {
		return startIAPSSHWithPool(ctx, defaultIAPSSHPool, opts)
	}
	argv, err := BuildSSHArgs(opts)
	if err != nil {
		return nil, err
	}
	bin := resolveSSHBinary(opts.SSHBinary)
	cmd := exec.CommandContext(ctx, bin, argv...)
	cmd.Env = ScrubbedSSHEnv(opts.BaseEnv)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("ssh stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("ssh stdout pipe: %w", err)
	}
	stderr := newRingBuffer(stderrRingCap)
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("start ssh (%s): %w", opts.Destination, err)
	}

	return &SSHStream{
		cmd:       cmd,
		stdin:     stdin,
		stdout:    stdout,
		stderr:    stderr,
		dest:      strings.TrimSpace(opts.Destination),
		runAsUser: strings.TrimSpace(opts.RunAsUser),
	}, nil
}

func (s *SSHStream) Read(p []byte) (int, error)  { return s.stdout.Read(p) }
func (s *SSHStream) Write(p []byte) (int, error) { return s.stdin.Write(p) }

// Stderr returns the captured tail (up to 64 KiB) of ssh's standard error.
func (s *SSHStream) Stderr() string {
	if s == nil || s.stderr == nil {
		return ""
	}
	return strings.TrimSpace(s.stderr.String())
}

// FormatError decorates err with captured ssh stderr and actionable hints for
// sudoers NOPASSWD, host-key, or BatchMode authentication failures.
func (s *SSHStream) FormatError(err error) error {
	if err == nil {
		return nil
	}
	stderr := s.Stderr()
	if stderr == "" {
		return err
	}
	lower := strings.ToLower(stderr)
	if s.runAsUser != "" && isSudoPermissionError(lower) {
		return fmt.Errorf(
			"sudo -n -H -u %s requires NOPASSWD sudoers permission on the host (example: <me> ALL=(%s) NOPASSWD: /usr/local/bin/sagittarius proxy *): %s: %w",
			s.runAsUser, s.runAsUser, stderr, err,
		)
	}
	if s.runAsUser != "" && isSudoExecError(lower) {
		return fmt.Errorf(
			"sudo -n -H -u %s could not execute the remote sagittarius binary (ensure the binary and its parent directories are traversable/executable by %s, or set proxyPath to a shared path like /usr/local/bin/sagittarius): %s: %w",
			s.runAsUser, s.runAsUser, stderr, err,
		)
	}
	if s.sess != nil {
		return fmt.Errorf("%w: remote stderr: %s", err, stderr)
	}
	hint := ""
	if strings.Contains(lower, "host key verification failed") ||
		strings.Contains(lower, "permission denied") ||
		strings.Contains(lower, "passphrase") {
		hint = fmt.Sprintf(" (hint: run `ssh %s` in a terminal once to verify host keys and ssh-agent auth)", s.dest)
	}
	return fmt.Errorf("%w: ssh stderr: %s%s", err, stderr, hint)
}

func isSudoPermissionError(lowerStderr string) bool {
	return strings.Contains(lowerStderr, "a password is required") ||
		strings.Contains(lowerStderr, "is not allowed to execute")
}

func isSudoExecError(lowerStderr string) bool {
	return strings.Contains(lowerStderr, "sudo: unable to execute") ||
		(strings.Contains(lowerStderr, "sudo:") && strings.Contains(lowerStderr, "permission denied"))
}

// Close closes stdin, waits briefly for clean exit, and kills the ssh process
// or session if it lingers.
func (s *SSHStream) Close() error {
	s.closeOnce.Do(func() {
		_ = s.stdin.Close()
		done := make(chan struct{})
		go func() {
			_ = s.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			if s.cmd != nil && s.cmd.Process != nil {
				_ = s.cmd.Process.Kill()
			}
			if s.sess != nil {
				_ = s.sess.Close()
			}
			<-done
		}
		if s.sess != nil {
			_ = s.sess.Close()
		}
		_ = s.stdout.Close()
	})
	return s.waitErr
}

// Wait waits for the underlying ssh process or session to exit.
func (s *SSHStream) Wait() error {
	s.waitOnce.Do(func() {
		if s.cmd != nil {
			s.waitErr = s.cmd.Wait()
		} else if s.sess != nil {
			s.waitErr = s.sess.Wait()
		}
	})
	return s.waitErr
}

// ExecSSH runs a short one-shot non-interactive command over SSH with optional
// stdin and returns bounded stdout/stderr. Used for OS/version probes,
// directory browsing, and provisioning bootstrap.
func ExecSSH(ctx context.Context, opts SSHDialOptions, stdin io.Reader) (stdout string, stderr string, err error) {
	if opts.IAP != nil {
		return execIAPSSHWithPool(ctx, defaultIAPSSHPool, opts, stdin)
	}
	argv, err := BuildSSHArgs(opts)
	if err != nil {
		return "", "", err
	}
	bin := resolveSSHBinary(opts.SSHBinary)
	cmd := exec.CommandContext(ctx, bin, argv...)
	configureExecSSHProc(cmd, opts.BatchMode)
	cmd.Env = ScrubbedSSHEnv(opts.BaseEnv)
	cmd.Stdin = stdin

	var outBuf bytes.Buffer
	errRing := newRingBuffer(stderrRingCap)
	cmd.Stdout = &outBuf
	cmd.Stderr = errRing

	runErr := cmd.Run()
	stderrStr := strings.TrimSpace(errRing.String())
	if runErr != nil {
		if stderrStr != "" {
			return outBuf.String(), stderrStr, fmt.Errorf("ssh %s: %w (%s)", opts.Destination, runErr, stderrStr)
		}
		return outBuf.String(), "", fmt.Errorf("ssh %s: %w", opts.Destination, runErr)
	}
	return outBuf.String(), stderrStr, nil
}

type ringBuffer struct {
	mu   sync.Mutex
	buf  []byte
	cap  int
	full bool
	pos  int
}

func newRingBuffer(capacity int) *ringBuffer {
	if capacity <= 0 {
		capacity = stderrRingCap
	}
	return &ringBuffer{
		buf: make([]byte, capacity),
		cap: capacity,
	}
}

func (r *ringBuffer) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	total := len(p)
	if total >= r.cap {
		copy(r.buf, p[total-r.cap:])
		r.pos = 0
		r.full = true
		return total, nil
	}
	first := min(total, r.cap-r.pos)
	copy(r.buf[r.pos:], p[:first])
	if first < total {
		copy(r.buf[0:], p[first:])
		r.pos = total - first
		r.full = true
	} else {
		r.pos += first
		if r.pos == r.cap {
			r.pos = 0
			r.full = true
		}
	}
	return total, nil
}

func (r *ringBuffer) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.full {
		return string(r.buf[:r.pos])
	}
	out := make([]byte, r.cap)
	n := copy(out, r.buf[r.pos:])
	copy(out[n:], r.buf[:r.pos])
	return string(out)
}
