//go:build !windows

package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"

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
}
