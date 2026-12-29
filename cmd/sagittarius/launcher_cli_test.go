package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLauncherCLIFlagsAndSSHOrHeadlessIsolation(t *testing.T) {
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	// An empty value would fall through to /Applications discovery and launch
	// a real installed app; the sentinel means "not installed".
	t.Setenv("SAGITTARIUS_DESKTOP_BIN", noDesktopSentinel)

	// 1. --tui + --gui conflict exits 2.
	stderr := captureStderr(t, func() {
		if code := run([]string{"--tui", "--gui"}); code != 2 {
			t.Fatalf("run(--tui --gui) = %d, want 2", code)
		}
	})
	if !strings.Contains(stderr, "cannot use both --tui and --gui") {
		t.Fatalf("stderr = %q", stderr)
	}

	// 2. Explicit --gui without an installed desktop app prints install help and exits 2.
	t.Setenv("SAGITTARIUS_ASSUME_DISPLAY", "1")
	t.Setenv("SSH_CONNECTION", "")
	t.Setenv("SSH_TTY", "")
	t.Setenv("SSH_CLIENT", "")
	stderr = captureStderr(t, func() {
		if code := run([]string{"--gui"}); code != 2 {
			t.Fatalf("run(--gui without app) = %d, want 2", code)
		}
	})
	if !strings.Contains(stderr, "not installed") {
		t.Fatalf("stderr = %q, want install guidance", stderr)
	}

	// 3. Explicit `sagittarius gui` over SSH refuses GUI launch with clear message.
	fakeDesktop := filepath.Join(t.TempDir(), "sagittarius-desktop")
	if err := os.WriteFile(fakeDesktop, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SAGITTARIUS_DESKTOP_BIN", fakeDesktop)
	t.Setenv("SSH_CONNECTION", "10.0.0.1 54321 10.0.0.2 22")
	stderr = captureStderr(t, func() {
		if code := run([]string{"gui"}); code != 2 {
			t.Fatalf("run(gui over SSH) = %d, want 2", code)
		}
	})
	if !strings.Contains(stderr, "SSH") {
		t.Fatalf("stderr = %q, want SSH refusal", stderr)
	}

	// 4. Headless paths (--slash) never invoke the desktop binary even when
	// SAGITTARIUS_DESKTOP_BIN is present and local display is set.
	marker := filepath.Join(t.TempDir(), "gui-invoked")
	spyScript := "#!/bin/sh\necho invoked > " + marker + "\n"
	if err := os.WriteFile(fakeDesktop, []byte(spyScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSH_CONNECTION", "")
	t.Setenv("GEMINI_PROVIDER", "gemini-apikey")
	t.Setenv("GEMINI_API_KEY", "test-key")
	withEmptyCredentials(t)

	_ = captureStdout(t, func() {
		if code := run([]string{"--slash", "/help"}); code != 0 {
			t.Fatalf("run(--slash /help) = %d, want 0", code)
		}
	})
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("headless --slash unexpectedly invoked the desktop GUI binary")
	}

	// 5. Bare --attach normalizes to --attach=latest.
	got := normalizeResumeArgs([]string{"--attach", "-y"})
	if len(got) != 2 || got[0] != "--attach=latest" || got[1] != "-y" {
		t.Fatalf("normalizeResumeArgs(--attach -y) = %v", got)
	}
}
