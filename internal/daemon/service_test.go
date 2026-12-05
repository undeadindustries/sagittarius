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

func TestRenderServiceManifestWindows(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		bin     string
		want    string
		wantErr bool
	}{
		{name: "spaces quoted", bin: `C:\Program Files\Sagittarius\sagittarius.exe`, want: `start "Sagittarius daemon" /min "C:\Program Files\Sagittarius\sagittarius.exe" daemon` + "\r\n"},
		{name: "percent doubled", bin: `C:\Users\a%b\sagittarius.exe`, want: `"C:\Users\a%%b\sagittarius.exe" daemon`},
		{name: "quote rejected", bin: `C:\x"&calc.exe`, wantErr: true},
		{name: "newline rejected", bin: "C:\\x\r\ncalc.exe", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := daemon.RenderServiceManifest("windows", tt.bin, "")
			if tt.wantErr {
				if err == nil {
					t.Fatalf("RenderServiceManifest(%q) = %q, want error", tt.bin, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("RenderServiceManifest(%q): %v", tt.bin, err)
			}
			if !strings.Contains(got, tt.want) {
				t.Fatalf("manifest missing %q:\n%s", tt.want, got)
			}
			if strings.Contains(strings.ReplaceAll(got, "\r\n", ""), "\n") {
				t.Fatalf("manifest has bare LF line endings:\n%q", got)
			}
		})
	}
}

func TestServiceManifestPathWindows(t *testing.T) {
	t.Parallel()
	p, err := daemon.ServiceManifestPath("windows", "home")
	if err != nil {
		t.Fatalf("ServiceManifestPath(windows): %v", err)
	}
	if !strings.HasSuffix(p, daemon.WindowsStartupScript) || !strings.Contains(p, "Startup") {
		t.Fatalf("unexpected startup path %q", p)
	}
	if _, err := daemon.ServiceManifestPath("plan9", "home"); err == nil {
		t.Fatal("ServiceManifestPath(plan9) succeeded, want error")
	}
}
