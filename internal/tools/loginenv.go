package tools

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

const (
	loginEnvTimeout   = 5 * time.Second
	loginEnvWaitDelay = time.Second
	loginEnvMarker    = "__SAGITTARIUS_ENV_START__"
	loginEnvScript    = `printf '__SAGITTARIUS_ENV_START__\000'; awk 'BEGIN{for(k in ENVIRON) printf "%s=%s%c", k, ENVIRON[k], 0}'; exit 0`
)

// CaptureLoginEnv spawns an interactive login shell ($SHELL -ilc ...) in dir
// to capture the user's full PATH and exported environment (needed when a
// daemon starts under launchd or systemd --user with a minimal PATH). Banner
// output printed before the marker is discarded, and failures degrade
// gracefully to os.Environ().
func CaptureLoginEnv(ctx context.Context, dir string) ([]string, error) {
	return captureLoginEnvWithShell(ctx, resolveLoginShell(), dir)
}

func captureLoginEnvWithShell(ctx context.Context, shellPath, dir string) ([]string, error) {
	if runtime.GOOS == "windows" || shellPath == "" {
		return os.Environ(), nil
	}
	runCtx, cancel := context.WithTimeout(ctx, loginEnvTimeout)
	defer cancel()

	outR, outW, pipeErr := os.Pipe()
	if pipeErr != nil {
		return os.Environ(), fmt.Errorf("capture login env (%s): pipe: %w", shellPath, pipeErr)
	}

	cmd := exec.CommandContext(runCtx, shellPath, "-ilc", loginEnvScript)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = os.Environ()
	cmd.Stdin = nil
	cmd.Stdout = outW
	cmd.Stderr = nil
	cmd.WaitDelay = loginEnvWaitDelay
	configureLoginEnvCmd(cmd)

	if startErr := cmd.Start(); startErr != nil {
		_ = outW.Close()
		_ = outR.Close()
		return os.Environ(), fmt.Errorf("capture login env (%s): %w", shellPath, startErr)
	}
	_ = outW.Close()

	pid := cmd.Process.Pid
	defer func() {
		_ = killLoginEnvProcessGroup(pid)
	}()

	var stdout bytes.Buffer
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		_, _ = io.Copy(&stdout, outR)
	}()

	err := cmd.Wait()
	// Terminate the entire login-shell process group immediately after the
	// shell exits or times out so background daemons spawned by .zshrc cannot
	// survive reparented to PPID=1 or hold stdout open.
	_ = killLoginEnvProcessGroup(pid)

	drainTimer := time.NewTimer(loginEnvWaitDelay)
	select {
	case <-readDone:
		drainTimer.Stop()
	case <-drainTimer.C:
		_ = outR.Close()
		<-readDone
	}
	_ = outR.Close()
	parsed, ok := parseNullDelimitedEnvAfterMarker(stdout.Bytes())
	if !ok {
		if err != nil {
			return os.Environ(), fmt.Errorf("capture login env (%s): %w", shellPath, err)
		}
		return os.Environ(), fmt.Errorf("capture login env (%s): missing sentinel marker", shellPath)
	}
	return parsed, nil
}

func parseNullDelimitedEnvAfterMarker(raw []byte) ([]string, bool) {
	needle := append([]byte(loginEnvMarker), 0)
	idx := bytes.Index(raw, needle)
	if idx < 0 {
		return nil, false
	}
	rest := raw[idx+len(needle):]
	fields := bytes.Split(rest, []byte{0})
	byKey := make(map[string]string, len(fields))
	for _, f := range fields {
		if len(f) == 0 {
			continue
		}
		entry := string(f)
		k, v, hasEq := strings.Cut(entry, "=")
		if !hasEq || k == "" {
			continue
		}
		switch k {
		case "_", "SHLVL", "PWD", "OLDPWD":
			continue
		}
		byKey[k] = v
	}
	if len(byKey) == 0 {
		return nil, false
	}
	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+byKey[k])
	}
	return out, true
}

func resolveLoginShell() string {
	if sh := strings.TrimSpace(os.Getenv("SHELL")); sh != "" {
		if _, err := os.Stat(sh); err == nil {
			return sh
		}
	}
	if u, err := user.Current(); err == nil && u != nil {
		// Standard Unix shells fallback when $SHELL is unset under launchd.
		for _, candidate := range []string{"/bin/zsh", "/bin/bash", "/bin/sh"} {
			if _, sErr := os.Stat(candidate); sErr == nil {
				return candidate
			}
		}
	}
	if p, err := exec.LookPath("sh"); err == nil {
		return p
	}
	return ""
}

// EnvCache caches per-project login-shell environment snapshots for a daemon
// host, collapsing concurrent captures per project with singleflight.
type EnvCache struct {
	mu                    sync.RWMutex
	entries               map[string][]string
	group                 singleflight.Group
	capture               func(ctx context.Context, dir string) ([]string, error)
	shareBaseWithoutEnvrc bool
	baseDir               string
}

// NewEnvCache constructs an empty EnvCache using CaptureLoginEnv that shares
// a single base login-shell snapshot across workspaces without a .envrc file.
func NewEnvCache() *EnvCache {
	c := NewEnvCacheWithCapture(CaptureLoginEnv)
	c.shareBaseWithoutEnvrc = true
	return c
}

// NewEnvCacheWithCapture constructs an EnvCache backed by a custom capture
// function (used by daemon pre-warm tests to avoid spawning real login shells).
// A nil capture defaults to CaptureLoginEnv.
func NewEnvCacheWithCapture(capture func(ctx context.Context, dir string) ([]string, error)) *EnvCache {
	if capture == nil {
		capture = CaptureLoginEnv
	}
	return &EnvCache{
		entries: make(map[string][]string),
		capture: capture,
	}
}

func newSharedEnvCacheWithCapture(baseDir string, capture func(ctx context.Context, dir string) ([]string, error)) *EnvCache {
	c := NewEnvCacheWithCapture(capture)
	c.shareBaseWithoutEnvrc = true
	c.baseDir = filepath.Clean(strings.TrimSpace(baseDir))
	return c
}

func (c *EnvCache) effectiveCacheKey(root string) string {
	clean := filepath.Clean(strings.TrimSpace(root))
	if !c.shareBaseWithoutEnvrc || hasEnvrc(clean) {
		return clean
	}
	if base := c.baseLoginDir(); base != "" {
		return base
	}
	return clean
}

func (c *EnvCache) baseLoginDir() string {
	if c.baseDir != "" {
		return c.baseDir
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	clean := filepath.Clean(home)
	if info, sErr := os.Stat(clean); sErr == nil && info.IsDir() {
		return clean
	}
	return ""
}

func hasEnvrc(dir string) bool {
	if dir == "" || dir == "." {
		return false
	}
	info, err := os.Stat(filepath.Join(dir, ".envrc"))
	return err == nil && !info.IsDir()
}

// Get returns the cached environment snapshot for root, capturing one on the
// first call. Concurrent misses for the same root share one capture via
// singleflight + double-checked locking.
func (c *EnvCache) Get(ctx context.Context, root string) ([]string, error) {
	key := c.effectiveCacheKey(root)
	c.mu.RLock()
	if cached, ok := c.entries[key]; ok {
		c.mu.RUnlock()
		return slices.Clone(cached), nil
	}
	c.mu.RUnlock()

	val, err, _ := c.group.Do("get:"+key, func() (any, error) {
		c.mu.RLock()
		if cached, ok := c.entries[key]; ok {
			c.mu.RUnlock()
			return slices.Clone(cached), nil
		}
		c.mu.RUnlock()
		return c.captureAndStore(ctx, key)
	})
	env, _ := val.([]string)
	return slices.Clone(env), err
}

// Refresh forces a fresh login-shell capture for root and updates the cache.
func (c *EnvCache) Refresh(ctx context.Context, root string) ([]string, error) {
	key := c.effectiveCacheKey(root)
	val, err, _ := c.group.Do("refresh:"+key, func() (any, error) {
		return c.captureAndStore(ctx, key)
	})
	env, _ := val.([]string)
	return slices.Clone(env), err
}

func (c *EnvCache) captureAndStore(ctx context.Context, key string) ([]string, error) {
	if c.capture == nil {
		return os.Environ(), nil
	}
	env, capErr := c.capture(ctx, key)
	if ctx.Err() != nil && capErr != nil {
		// Do not poison the cache with fallback os.Environ() when a caller or
		// background pre-warmer cancelled ctx mid-capture.
		return os.Environ(), capErr
	}
	if len(env) == 0 {
		env = os.Environ()
	}
	c.mu.Lock()
	c.entries[key] = slices.Clone(env)
	c.mu.Unlock()
	return env, capErr
}

// HostFor returns a LocalHost bound to root whose Env(ctx) reads from c.
func (c *EnvCache) HostFor(root string) LocalHost {
	return LocalHost{
		EnvFunc: func(ctx context.Context) ([]string, error) {
			env, _ := c.Get(ctx, root)
			return env, nil
		},
	}
}
