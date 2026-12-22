//go:build !windows

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/trajectory"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

// TestSignalNotifyContextRealSignal verifies isSignalCanceled and headless
// stream consumers against a real OS signal delivered through
// signal.NotifyContext, whose unexported signalError reports
// errors.Is(err, context.Canceled) == true.
//
// Uses SIGUSR1 (not parallel) so the signal cannot interfere with go test's or
// sibling tests' os.Interrupt handlers.
func TestSignalNotifyContextRealSignal(t *testing.T) {
	newSignaledCtx := func(t *testing.T) context.Context {
		t.Helper()
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGUSR1)
		t.Cleanup(stop)
		if err := syscall.Kill(os.Getpid(), syscall.SIGUSR1); err != nil {
			t.Fatalf("Kill(SIGUSR1): %v", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for SIGUSR1 to cancel NotifyContext")
		}
		return ctx
	}

	t.Run("isSignalCanceled detects real NotifyContext signalError", func(t *testing.T) {
		ctx := newSignaledCtx(t)
		if !isSignalCanceled(ctx) {
			t.Fatalf("isSignalCanceled = false on real signal (cause=%v, err=%v), want true", context.Cause(ctx), ctx.Err())
		}
	})

	t.Run("consumeHeadlessJSON exits 130 without emitting error JSON on real signal", func(t *testing.T) {
		ctx := newSignaledCtx(t)
		events := make(chan ui.StreamEvent)
		out := captureStdout(t, func() {
			if code := consumeHeadlessJSON(ctx, events, true); code != 130 {
				t.Fatalf("consumeHeadlessJSON(real signal) = %d, want 130", code)
			}
		})
		if out != "" {
			t.Fatalf("expected no error JSON on real signal, got %q", out)
		}
	})

	t.Run("consumeHeadlessBangText exits 130 without stderr error on real signal", func(t *testing.T) {
		ctx := newSignaledCtx(t)
		events := make(chan ui.StreamEvent)
		stderr := captureStderr(t, func() {
			if code := consumeHeadlessBangText(ctx, events); code != 130 {
				t.Fatalf("consumeHeadlessBangText(real signal) = %d, want 130", code)
			}
		})
		if stderr != "" {
			t.Fatalf("expected empty stderr on real signal, got %q", stderr)
		}
	})

	t.Run("signalExitCode distinguishes SIGTERM (143) from other signals (130)", func(t *testing.T) {
		ctxUsr := newSignaledCtx(t)
		if got := signalExitCode(ctxUsr); got != 130 {
			t.Fatalf("signalExitCode(SIGUSR1) = %d, want 130", got)
		}

		ctxTerm, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
		t.Cleanup(stop)
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			t.Fatalf("Kill(SIGTERM): %v", err)
		}
		select {
		case <-ctxTerm.Done():
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for SIGTERM to cancel NotifyContext")
		}
		if !isSignalCanceled(ctxTerm) {
			t.Fatalf("isSignalCanceled(SIGTERM) = false, want true")
		}
		if got := signalExitCode(ctxTerm); got != 143 {
			t.Fatalf("signalExitCode(SIGTERM) = %d, want 143", got)
		}
	})
}

func TestHeadlessSIGTERMFlushesPartialATIF(t *testing.T) {
	home := t.TempDir()
	workDir := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("TEST_SIGTERM_KEY", "dummy-key")

	round2Started := make(chan struct{})
	stopServer := make(chan struct{})
	var reqCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"mock-model","context_length":131072}]}`))
			return
		}
		n := reqCount.Add(1)
		if n == 1 {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			chunks := []string{
				`{"id":"c1","object":"chat.completion.chunk","model":"mock-model","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"list_directory","arguments":"{\"dir_path\":\".\"}"}}]}}]}`,
				`{"id":"c1","object":"chat.completion.chunk","model":"mock-model","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":120,"completion_tokens":30,"total_tokens":150}}`,
			}
			for _, c := range chunks {
				_, _ = fmt.Fprintf(w, "data: %s\n\n", c)
				if flusher != nil {
					flusher.Flush()
				}
			}
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			return
		}
		close(round2Started)
		select {
		case <-r.Context().Done():
		case <-stopServer:
		}
	}))
	t.Cleanup(func() {
		close(stopServer)
		srv.Close()
	})

	sagDir := filepath.Join(home, ".sagittarius")
	if err := os.MkdirAll(sagDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	settingsJSON := fmt.Sprintf(`{
		"providers": {
			"active": "mock-term",
			"custom": {
				"mock-term": {
					"wireFormat": "openai-chat",
					"baseUrl": "%s/v1/chat/completions",
					"defaultModel": "mock-model",
					"apiKeyEnvVar": "TEST_SIGTERM_KEY"
				}
			}
		}
	}`, srv.URL)
	if err := os.WriteFile(filepath.Join(sagDir, "settings.json"), []byte(settingsJSON), 0o600); err != nil {
		t.Fatalf("WriteFile settings.json: %v", err)
	}

	atifPath := filepath.Join(t.TempDir(), "partial.atif.json")
	done := make(chan int, 1)
	go func() {
		done <- runHeadless("list the directory", runnerOptions{
			root:     workDir,
			isolated: true,
			atifOut:  atifPath,
		}, outputFormatJSON)
	}()

	select {
	case <-round2Started:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for headless run to enter round 2")
	}

	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatalf("Kill(SIGTERM): %v", err)
	}

	var exitCode int
	select {
	case exitCode = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for runHeadless to exit after SIGTERM")
	}

	if exitCode != 143 {
		t.Fatalf("runHeadless exitCode = %d, want 143", exitCode)
	}

	raw, err := os.ReadFile(atifPath)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v (partial ATIF was not flushed on SIGTERM)", atifPath, err)
	}
	var traj trajectory.Trajectory
	if err := json.Unmarshal(raw, &traj); err != nil {
		t.Fatalf("unmarshal partial ATIF: %v", err)
	}
	if len(traj.Steps) == 0 {
		t.Fatal("expected non-empty partial ATIF steps after round 1 completed")
	}
	if traj.FinalMetrics == nil || traj.FinalMetrics.TotalPromptTokens == nil || *traj.FinalMetrics.TotalPromptTokens < 120 {
		t.Fatalf("FinalMetrics = %+v, want TotalPromptTokens >= 120", traj.FinalMetrics)
	}
}
