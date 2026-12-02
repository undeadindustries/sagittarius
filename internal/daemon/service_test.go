package daemon_test

import (
	"os"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/daemon"
)

func TestInstallUserServiceAtDarwinAndLinux(t *testing.T) {
	t.Parallel()

	t.Run("darwin launchd plist", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		p, err := daemon.InstallUserServiceAt("darwin", home, "/usr/local/bin/sagittarius", "/tmp/daemon.log")
		if err != nil {
			t.Fatalf("InstallUserServiceAt(darwin): %v", err)
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		if !strings.Contains(string(raw), daemon.LaunchdLabel) || !strings.Contains(string(raw), "<string>daemon</string>") {
			t.Fatalf("unexpected plist:\n%s", raw)
		}
	})

	t.Run("linux systemd unit", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		p, err := daemon.InstallUserServiceAt("linux", home, "/usr/local/bin/sagittarius", "/tmp/daemon.log")
		if err != nil {
			t.Fatalf("InstallUserServiceAt(linux): %v", err)
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		if !strings.Contains(string(raw), "ExecStart=\"/usr/local/bin/sagittarius\" daemon") {
			t.Fatalf("unexpected systemd unit:\n%s", raw)
		}
	})
}
