package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/undeadindustries/sagittarius/internal/bgproc"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/hooks"
	"github.com/undeadindustries/sagittarius/internal/lsp"
	"github.com/undeadindustries/sagittarius/internal/mcp"
	"github.com/undeadindustries/sagittarius/internal/skills"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/tools/checks"
)

const (
	// maxSkillSyncBytes bounds the total size of client-global skill files
	// copied to a remote host on skill activation (16 MiB per Phase 4 plan).
	maxSkillSyncBytes = 16 << 20
)

func isDefaultLocalHost(h tools.Host) bool {
	if h == nil {
		return true
	}
	_, ok := h.(tools.LocalHost)
	return ok
}

// NewHostLSPPool builds an lsp.Pool backed by host. Local hosts use the direct
// os/exec path; custom/remote hosts bridge LSP stdio and file reads over host.
func NewHostLSPPool(host tools.Host, env []string) *lsp.Pool {
	if isDefaultLocalHost(host) {
		return lsp.NewPoolWithEnv(env)
	}
	return lsp.NewPoolWithOptions(lsp.PoolOptions{
		Env:          env,
		StartProcess: NewHostLSPStarter(host, nil),
		ReadFile:     host.ReadFile,
	})
}

// NewHostLSPStarter returns an lsp.StartProcessFunc that runs the language
// server through host, so the agent's diagnostics pool and the daemon's
// editor relay launch servers the same way locally and over SSH. stderr
// receives the server's stderr stream; nil discards it. The returned
// handle's Kill cancels the process context and closes stdin, which is what
// unblocks Wait for hosts that copy stdin from a pipe.
func NewHostLSPStarter(host tools.Host, stderr io.Writer) lsp.StartProcessFunc {
	if stderr == nil {
		stderr = io.Discard
	}
	return func(ctx context.Context, rootDir string, env []string, command string, args []string) (*lsp.ProcessHandle, error) {
		resolved, err := host.LookPath(env, command)
		if err != nil {
			resolved = command
		}
		stdinR, stdinW := io.Pipe()
		stdoutR, stdoutW := io.Pipe()

		procCtx, cancel := context.WithCancel(ctx)
		proc, err := host.Command(procCtx, tools.ProcessSpec{
			Path:   resolved,
			Args:   args,
			Dir:    rootDir,
			Env:    env,
			Stdin:  stdinR,
			Stdout: stdoutW,
			Stderr: stderr,
		})
		if err != nil {
			cancel()
			_ = stdinR.Close()
			_ = stdinW.Close()
			_ = stdoutR.Close()
			_ = stdoutW.Close()
			return nil, err
		}

		waitCh := make(chan error, 1)
		go func() {
			wErr := proc.Wait()
			_ = stdoutW.Close()
			_ = stdinR.Close()
			waitCh <- wErr
		}()

		var waitOnce sync.Once
		var cachedErr error
		waitFn := func() error {
			waitOnce.Do(func() { cachedErr = <-waitCh })
			return cachedErr
		}
		return &lsp.ProcessHandle{
			Stdin:  stdinW,
			Stdout: stdoutR,
			Wait:   waitFn,
			Kill: func() error {
				cancel()
				_ = stdinW.Close()
				return nil
			},
		}, nil
	}
}

func newHostMCPStdioStarter(host tools.Host, defaultDir string) mcp.StdioProcessStarter {
	if isDefaultLocalHost(host) {
		return nil
	}
	return func(ctx context.Context, command string, args []string, cwd string, env []string) (io.ReadCloser, io.WriteCloser, error) {
		resolved, err := host.LookPath(env, command)
		if err != nil {
			resolved = command
		}
		dir := cwd
		if dir == "" {
			dir = defaultDir
		}
		stdinR, stdinW := io.Pipe()
		stdoutR, stdoutW := io.Pipe()

		procCtx, cancel := context.WithCancel(ctx)
		proc, err := host.Command(procCtx, tools.ProcessSpec{
			Path:   resolved,
			Args:   args,
			Dir:    dir,
			Env:    env,
			Stdin:  stdinR,
			Stdout: stdoutW,
			Stderr: io.Discard,
		})
		if err != nil {
			cancel()
			_ = stdinR.Close()
			_ = stdinW.Close()
			_ = stdoutR.Close()
			_ = stdoutW.Close()
			return nil, nil, err
		}
		go func() {
			_ = proc.Wait()
			_ = stdoutW.Close()
			_ = stdinR.Close()
		}()
		return &cancelingReadCloser{ReadCloser: stdoutR, cancel: cancel},
			&cancelingWriteCloser{WriteCloser: stdinW, cancel: cancel},
			nil
	}
}

type cancelingReadCloser struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c *cancelingReadCloser) Close() error {
	if c.cancel != nil {
		c.cancel()
	}
	return c.ReadCloser.Close()
}

type cancelingWriteCloser struct {
	io.WriteCloser
	cancel context.CancelFunc
}

func (c *cancelingWriteCloser) Close() error {
	err := c.WriteCloser.Close()
	if c.cancel != nil {
		c.cancel()
	}
	return err
}

// NewHostHookExec wraps host.Command as a hooks.CommandExec so project hooks
// and runsOn: "host" hooks execute on the session's workspace Host.
func NewHostHookExec(host tools.Host) hooks.CommandExec {
	if isDefaultLocalHost(host) {
		return nil
	}
	return func(ctx context.Context, dir string, env []string, cmdStr string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
		proc, err := host.Command(ctx, tools.ProcessSpec{
			Path:   "sh",
			Args:   []string{"-c", cmdStr},
			Dir:    dir,
			Env:    env,
			Stdin:  stdin,
			Stdout: stdout,
			Stderr: stderr,
		})
		if err != nil {
			return -1, err
		}
		waitErr := proc.Wait()
		if waitErr == nil {
			return hooks.ExitCodeSuccess, nil
		}
		if code, ok := tools.ExitStatus(waitErr); ok {
			return code, waitErr
		}
		return -1, waitErr
	}
}

func newHostCheckRunner(host tools.Host) checks.CommandRunner {
	if isDefaultLocalHost(host) {
		return nil
	}
	return func(ctx context.Context, dir string, env []string, command string, argv []string, out io.Writer) (int, error) {
		resolved, err := host.LookPath(env, command)
		if err != nil {
			resolved = command
		}
		proc, err := host.Command(ctx, tools.ProcessSpec{
			Path:   resolved,
			Args:   argv,
			Dir:    dir,
			Env:    env,
			Stdout: out,
			Stderr: out,
		})
		if err != nil {
			return -1, err
		}
		waitErr := proc.Wait()
		if waitErr == nil {
			return 0, nil
		}
		if code, ok := tools.ExitStatus(waitErr); ok {
			return code, waitErr
		}
		return -1, waitErr
	}
}

func newHostBgProcOps(host tools.Host) bgproc.ProcessOps {
	probe, ok := host.(tools.ProcessProbe)
	if !ok {
		return bgproc.ProcessOps{}
	}
	return bgproc.ProcessOps{
		Alive: probe.ProcessAlive,
		Kill:  probe.KillProcess,
	}
}

func newHostSkillSyncer(host tools.Host) func(skills.Definition, string) (string, error) {
	if isDefaultLocalHost(host) {
		return nil
	}
	var (
		mu     sync.Mutex
		synced = make(map[string]string)
	)
	return func(skill skills.Definition, localDir string) (string, error) {
		info, err := host.Info(context.Background())
		if err != nil || !info.IsRemote {
			return "", nil
		}
		if strings.TrimSpace(info.Home) == "" && strings.TrimSpace(info.GlobalDir) == "" && strings.TrimSpace(info.TempDir) == "" {
			return "", nil
		}
		mu.Lock()
		if cached, ok := synced[localDir]; ok {
			mu.Unlock()
			return cached, nil
		}
		mu.Unlock()

		files, digest, err := collectLocalSkillFiles(localDir)
		if err != nil || len(files) <= 1 {
			// Instruction-only skill (only SKILL.md): nothing extra to sync.
			return "", err
		}
		leaf := sanitizeSkillCacheSlug(skill.Name) + "-" + digest[:12]
		candidates := remoteSkillSyncTargets(info, leaf)
		var remoteDir string
		var lastErr error
		for _, cand := range candidates {
			if mkErr := host.MkdirAll(cand, 0o700); mkErr != nil {
				lastErr = mkErr
				continue
			}
			remoteDir = cand
			break
		}
		if remoteDir == "" {
			if lastErr != nil {
				return "", lastErr
			}
			return "", fmt.Errorf("no writable remote skill cache directory available")
		}
		for _, f := range files {
			dst := path.Join(remoteDir, filepath.ToSlash(f.rel))
			parent := path.Dir(dst)
			if parent != remoteDir {
				if err := host.MkdirAll(parent, 0o700); err != nil {
					return "", err
				}
			}
			if err := host.WriteFile(dst, f.data, f.perm); err != nil {
				return "", err
			}
		}
		mu.Lock()
		synced[localDir] = remoteDir
		mu.Unlock()
		return remoteDir, nil
	}
}

func remoteSkillSyncTargets(info tools.HostInfo, leaf string) []string {
	var out []string
	if g := strings.TrimSpace(info.GlobalDir); g != "" {
		out = append(out, path.Join(g, "cache", "skills", leaf))
	} else if h := strings.TrimSpace(info.Home); h != "" {
		out = append(out, path.Join(h, config.SagittariusDir, "cache", "skills", leaf))
	}
	if tmp := strings.TrimSpace(info.TempDir); tmp != "" {
		out = append(out, path.Join(tmp, "skills-cache", leaf))
	}
	return out
}

func sanitizeSkillCacheSlug(name string) string {
	const maxLen = 48
	lower := strings.ToLower(strings.TrimSpace(name))
	var b strings.Builder
	prevDash := false
	for _, r := range lower {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '.':
			if b.Len() >= maxLen {
				break
			}
			b.WriteRune(r)
			prevDash = false
		default:
			if !prevDash && b.Len() > 0 && b.Len() < maxLen {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	slug := strings.Trim(b.String(), "-.")
	if slug == "" {
		return "skill"
	}
	return slug
}

type localSkillAsset struct {
	rel  string
	data []byte
	perm fs.FileMode
}

func collectLocalSkillFiles(localDir string) ([]localSkillAsset, string, error) {
	var assets []localSkillAsset
	var total int64
	err := filepath.WalkDir(localDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "__pycache__", "node_modules", ".venv":
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		total += info.Size()
		if total > maxSkillSyncBytes {
			return fmt.Errorf("skill %q exceeds %d MiB remote sync limit", localDir, maxSkillSyncBytes>>20)
		}
		rel, err := filepath.Rel(localDir, p)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		perm := info.Mode().Perm()
		if perm == 0 {
			perm = 0o600
		}
		assets = append(assets, localSkillAsset{rel: rel, data: data, perm: perm})
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	sort.Slice(assets, func(i, j int) bool { return assets[i].rel < assets[j].rel })
	h := sha256.New()
	for _, a := range assets {
		_, _ = io.WriteString(h, filepath.ToSlash(a.rel))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(a.data)
		_, _ = h.Write([]byte{0})
	}
	return assets, hex.EncodeToString(h.Sum(nil)), nil
}
