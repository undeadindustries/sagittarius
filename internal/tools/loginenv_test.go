package tools

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"

	"golang.org/x/sync/errgroup"
)

func TestCaptureLoginEnvStripsBannerAndPreservesMultilineValues(t *testing.T) {
	dir := t.TempDir()
	fakeShell := filepath.Join(dir, "fake-login-shell.sh")
	script := "#!/bin/sh\n" +
		"echo 'Welcome tonoisy MOTD banner'\n" +
		"echo 'FAKE_BANNER_VAR=should_be_ignored'\n" +
		"export LOGIN_CUSTOM_PATH='/opt/homebrew/bin:/usr/local/bin:/usr/bin'\n" +
		"export MULTILINE_VAR='line-one\nline-two'\n" +
		"exec /bin/sh \"$@\"\n"
	if err := os.WriteFile(fakeShell, []byte(script), 0o755); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	env, err := captureLoginEnvWithShell(context.Background(), fakeShell, dir)
	if err != nil {
		t.Fatalf("captureLoginEnvWithShell: %v", err)
	}
	if slices.Contains(env, "FAKE_BANNER_VAR=should_be_ignored") {
		t.Fatalf("banner stdout leaked into parsed env: %v", env)
	}
	if !slices.Contains(env, "LOGIN_CUSTOM_PATH=/opt/homebrew/bin:/usr/local/bin:/usr/bin") {
		t.Fatalf("missing LOGIN_CUSTOM_PATH in captured env: %v", env)
	}
	if !slices.Contains(env, "MULTILINE_VAR=line-one\nline-two") {
		t.Fatalf("multiline value corrupted in captured env: %v", env)
	}
}

func TestEnvCacheSingleflightAndRefresh(t *testing.T) {
	var calls atomic.Int32
	cache := &EnvCache{
		entries: make(map[string][]string),
		capture: func(_ context.Context, dir string) ([]string, error) {
			n := calls.Add(1)
			return []string{"CAPTURED_DIR=" + dir, "GEN=" + strconv.Itoa(int(n))}, nil
		},
	}

	root := t.TempDir()
	var g errgroup.Group
	for range 8 {
		g.Go(func() error {
			env, err := cache.Get(context.Background(), root)
			if err != nil {
				return err
			}
			if !slices.Contains(env, "GEN=1") {
				t.Errorf("unexpected env %v", env)
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		t.Fatalf("Get: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("capture calls = %d, want 1", calls.Load())
	}

	refreshed, err := cache.Refresh(context.Background(), root)
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if !slices.Contains(refreshed, "GEN=2") {
		t.Fatalf("refreshed env = %v, want GEN=2", refreshed)
	}

	host := cache.HostFor(root)
	fromHost, err := host.Env(context.Background())
	if err != nil {
		t.Fatalf("HostFor.Env: %v", err)
	}
	if !slices.Contains(fromHost, "GEN=2") {
		t.Fatalf("HostFor.Env = %v, want GEN=2", fromHost)
	}
}

func TestEnvCacheCancelledCaptureDoesNotPoisonCache(t *testing.T) {
	var calls atomic.Int32
	cache := NewEnvCacheWithCapture(func(ctx context.Context, dir string) ([]string, error) {
		n := calls.Add(1)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return []string{"CAPTURED_DIR=" + dir, "CALL=" + strconv.Itoa(int(n))}, nil
	})

	root := t.TempDir()
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := cache.Get(cancelledCtx, root); err == nil {
		t.Fatal("expected cancelled capture error")
	}

	env, err := cache.Get(context.Background(), root)
	if err != nil {
		t.Fatalf("second Get after cancellation: %v", err)
	}
	if !slices.Contains(env, "CALL=2") {
		t.Fatalf("expected fresh capture on uncancelled retry, got %v", env)
	}
}
