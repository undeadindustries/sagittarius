package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/engine"
	"github.com/undeadindustries/sagittarius/pkg/client"
)

// TestConfigureInteractiveLoggingWritesToFile verifies the interactive log
// redirect sends slog output to ~/.sagittarius/logs/sagittarius.log instead of
// stderr, which would otherwise corrupt the Bubble Tea alt-screen.
func TestConfigureInteractiveLoggingWritesToFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	// Restore the default logger before closing the file so this test neither
	// leaks its handler nor leaves an open descriptor.
	orig := slog.Default()
	closeLog := configureInteractiveLogging(false)
	t.Cleanup(func() {
		slog.SetDefault(orig)
		if err := closeLog(); err != nil {
			t.Errorf("closeLog: %v", err)
		}
	})

	slog.Error("sentinel log line", "error", "context canceled")

	logPath := filepath.Join(home, ".sagittarius", "logs", "sagittarius.log")
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	if !strings.Contains(string(data), "sentinel log line") {
		t.Fatalf("log file missing sentinel line:\n%s", data)
	}
}

// TestConfigureInteractiveLoggingDebugLevel verifies the debug flag lowers the
// handler level so debug records are captured.
func TestConfigureInteractiveLoggingDebugLevel(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	orig := slog.Default()
	closeLog := configureInteractiveLogging(true)
	t.Cleanup(func() {
		slog.SetDefault(orig)
		if err := closeLog(); err != nil {
			t.Errorf("closeLog: %v", err)
		}
	})

	slog.Debug("debug sentinel")

	logPath := filepath.Join(home, ".sagittarius", "logs", "sagittarius.log")
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	if !strings.Contains(string(data), "debug sentinel") {
		t.Fatalf("debug log not captured:\n%s", data)
	}
}

// TestConfigureInteractiveLoggingFallbackDiscard verifies that when the log
// file cannot be opened, interactive logging falls back to slog.DiscardHandler
// rather than writing to stderr.
func TestConfigureInteractiveLoggingFallbackDiscard(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	sagDir := filepath.Join(home, ".sagittarius")
	if err := os.MkdirAll(sagDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	// Block ~/.sagittarius/logs with a regular file so MkdirAll fails.
	if err := os.WriteFile(filepath.Join(sagDir, "logs"), []byte("blocker"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	orig := slog.Default()
	closeLog := configureInteractiveLogging(false)
	t.Cleanup(func() {
		slog.SetDefault(orig)
		if err := closeLog(); err != nil {
			t.Errorf("closeLog: %v", err)
		}
	})

	if slog.Default().Handler() != slog.DiscardHandler {
		t.Fatalf("handler = %T, want slog.DiscardHandler", slog.Default().Handler())
	}
}

// TestConfigureDaemonLogging verifies interactive foreground daemon runs fan
// out logs to both stderr and daemon.log via slog.NewMultiHandler, while
// auto-spawned runs write only to daemon.log so redirected stderr does not
// duplicate lines.
func TestConfigureDaemonLogging(t *testing.T) {
	t.Run("interactive foreground writes stderr and file", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("SAGITTARIUS_HOME", home)
		t.Setenv(client.DaemonAutoSpawnedEnv, "")

		orig := slog.Default()
		var closeLog func() error
		stderr := captureStderr(t, func() {
			closeLog = configureDaemonLogging()
			slog.Info("daemon interactive sentinel")
		})
		slog.SetDefault(orig)
		if err := closeLog(); err != nil {
			t.Fatalf("closeLog: %v", err)
		}

		if !strings.Contains(stderr, "daemon interactive sentinel") {
			t.Fatalf("stderr missing interactive daemon log:\n%s", stderr)
		}
		logPath := filepath.Join(home, ".sagittarius", "logs", "daemon.log")
		data, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatalf("read daemon.log: %v", err)
		}
		if !strings.Contains(string(data), "daemon interactive sentinel") {
			t.Fatalf("daemon.log missing interactive daemon log:\n%s", data)
		}
	})

	t.Run("auto-spawned writes file only", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("SAGITTARIUS_HOME", home)
		t.Setenv(client.DaemonAutoSpawnedEnv, "1")

		orig := slog.Default()
		var closeLog func() error
		stderr := captureStderr(t, func() {
			closeLog = configureDaemonLogging()
			slog.Info("daemon autospawn sentinel")
		})
		slog.SetDefault(orig)
		if err := closeLog(); err != nil {
			t.Fatalf("closeLog: %v", err)
		}

		if strings.Contains(stderr, "daemon autospawn sentinel") {
			t.Fatalf("stderr unexpectedly received auto-spawned daemon log:\n%s", stderr)
		}
		logPath := filepath.Join(home, ".sagittarius", "logs", "daemon.log")
		data, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatalf("read daemon.log: %v", err)
		}
		if got := strings.Count(string(data), "daemon autospawn sentinel"); got != 1 {
			t.Fatalf("daemon.log sentinel count = %d, want 1:\n%s", got, data)
		}
	})
}

// TestOpenVerboseChatLog verifies --log-verbose opens a session-scoped
// transcript file under ~/.sagittarius/logs/, distinct from sagittarius.log,
// and that a second open for the same session appends rather than truncating
// (so --resume keeps the whole history in one file).
func TestOpenVerboseChatLog(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	f, err := engine.OpenVerboseChatLog("sess-123")
	if err != nil {
		t.Fatalf("OpenVerboseChatLog: %v", err)
	}
	if _, err := f.WriteString("first line\n"); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	logPath := filepath.Join(home, ".sagittarius", "logs", "chat-verbose-sess-123.log")
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read verbose log: %v", err)
	}
	if !strings.Contains(string(data), "sagittarius --log-verbose started") {
		t.Fatalf("verbose log missing start banner:\n%s", data)
	}
	if !strings.Contains(string(data), "first line") {
		t.Fatalf("verbose log missing written content:\n%s", data)
	}

	// Reopening the same session must append, not truncate.
	f2, err := engine.OpenVerboseChatLog("sess-123")
	if err != nil {
		t.Fatalf("second OpenVerboseChatLog: %v", err)
	}
	if _, err := f2.WriteString("second line\n"); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := f2.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	data, err = os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read verbose log after reopen: %v", err)
	}
	if !strings.Contains(string(data), "first line") || !strings.Contains(string(data), "second line") {
		t.Fatalf("expected both writes to survive reopen (append, not truncate):\n%s", data)
	}

	// A different session ID must not collide with the first file.
	sagittariusLog := filepath.Join(home, ".sagittarius", "logs", "sagittarius.log")
	if _, statErr := os.Stat(sagittariusLog); statErr == nil {
		t.Fatalf("openVerboseChatLog must not write to sagittarius.log")
	}
}
