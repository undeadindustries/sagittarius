//go:build !windows

package toolhost

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

const (
	localSudoStderrCap     = 64 * 1024
	localSudoCloseWaitTime = 2 * time.Second
)

// LookupOwnerUsername returns the POSIX username owning path (walking upward to
// the nearest existing ancestor when path does not exist yet) so permission
// errors can suggest a `sudo -u <user>` target. It returns "" when path is
// already owned by the current user, cannot be inspected, or resolves to a name
// that fails ValidateRunAsUser.
func LookupOwnerUsername(path string) string {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return ""
	}
	cur := filepath.Clean(trimmed)
	var info os.FileInfo
	for {
		fi, err := os.Stat(cur)
		if err == nil {
			info = fi
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		cur = parent
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	if uint32(os.Geteuid()) == st.Uid {
		return ""
	}
	u, err := user.LookupId(strconv.FormatUint(uint64(st.Uid), 10))
	if err != nil {
		return ""
	}
	clean, err := config.ValidateRunAsUser(u.Username)
	if err != nil || clean == "" {
		return ""
	}
	if curUser, cErr := user.Current(); cErr == nil && strings.TrimSpace(curUser.Username) == clean {
		return ""
	}
	return clean
}

func startLocalSudoProxy(ctx context.Context, root, runAsUser string, policy protocol.HostPolicy) (*RemoteHost, io.Closer, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	selfExe, err := os.Executable()
	if err != nil {
		return nil, nil, fmt.Errorf("resolve sagittarius executable for sudo proxy: %w", err)
	}
	if resolved, evalErr := filepath.EvalSymlinks(selfExe); evalErr == nil && strings.TrimSpace(resolved) != "" {
		selfExe = resolved
	}

	// Do not bind the long-lived proxy process to the short connect ctx; the
	// pool closes the stream explicitly when the last lease releases or evicts.
	cmd := exec.Command("sudo", "-n", "-u", runAsUser, "--", selfExe, "proxy", "--root", root)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("local sudo proxy stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, nil, fmt.Errorf("local sudo proxy stdout pipe: %w", err)
	}
	stderr := newBoundedStderr(localSudoStderrCap)
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, nil, fmt.Errorf("start sudo -n -u %s proxy: %w", runAsUser, err)
	}

	stream := &localSudoStream{
		cmd:    cmd,
		stdin:  stdin,
		stdout: stdout,
		stderr: stderr,
	}

	rh, err := Connect(ctx, stream, RemoteOptions{
		HostID: "local-sudo:" + runAsUser,
		Policy: policy,
	})
	if err != nil {
		_ = stream.Close()
		return nil, nil, formatLocalSudoError(err, runAsUser, selfExe, stream.Stderr())
	}
	return rh, stream, nil
}

func formatLocalSudoError(err error, runAsUser, exePath, stderr string) error {
	trimmed := strings.TrimSpace(stderr)
	lower := strings.ToLower(trimmed)
	if strings.Contains(lower, "a password is required") ||
		strings.Contains(lower, "is not allowed to execute") {
		bin := strings.TrimSpace(exePath)
		if bin == "" {
			bin = "/usr/local/bin/sagittarius"
		}
		return fmt.Errorf(
			"sudo -n -u %s requires NOPASSWD sudoers permission (example: <me> ALL=(%s) NOPASSWD: %s proxy *): %s: %w",
			runAsUser, runAsUser, bin, trimmed, err,
		)
	}
	if trimmed != "" {
		return fmt.Errorf("sudo -n -u %s proxy: %s: %w", runAsUser, trimmed, err)
	}
	return fmt.Errorf("sudo -n -u %s proxy: %w", runAsUser, err)
}

type localSudoStream struct {
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	stdout    io.ReadCloser
	stderr    *boundedStderr
	closeOnce sync.Once
	waitOnce  sync.Once
	waitErr   error
}

func (s *localSudoStream) Read(p []byte) (int, error)  { return s.stdout.Read(p) }
func (s *localSudoStream) Write(p []byte) (int, error) { return s.stdin.Write(p) }

func (s *localSudoStream) Stderr() string {
	if s == nil || s.stderr == nil {
		return ""
	}
	return s.stderr.String()
}

func (s *localSudoStream) wait() error {
	s.waitOnce.Do(func() {
		if s.cmd != nil {
			s.waitErr = s.cmd.Wait()
		}
	})
	return s.waitErr
}

func (s *localSudoStream) Close() error {
	s.closeOnce.Do(func() {
		_ = s.stdin.Close()
		done := make(chan struct{})
		go func() {
			_ = s.wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(localSudoCloseWaitTime):
			if s.cmd != nil && s.cmd.Process != nil {
				_ = s.cmd.Process.Kill()
			}
			<-done
		}
		_ = s.stdout.Close()
	})
	return s.waitErr
}

type boundedStderr struct {
	mu  sync.Mutex
	buf bytes.Buffer
	cap int
}

func newBoundedStderr(capacity int) *boundedStderr {
	return &boundedStderr{cap: capacity}
}

func (b *boundedStderr) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.buf.Len() < b.cap {
		rem := b.cap - b.buf.Len()
		if len(p) > rem {
			_, _ = b.buf.Write(p[:rem])
		} else {
			_, _ = b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *boundedStderr) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.TrimSpace(b.buf.String())
}
