package launcher

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestDesktopCandidatesPerOS(t *testing.T) {
	t.Parallel()

	env := map[string]string{"LOCALAPPDATA": "LA", "ProgramFiles": "PF"}
	getenv := func(k string) string { return env[k] }
	tests := []struct {
		goos string
		want []string
	}{
		{"darwin", []string{"/Applications/Sagittarius.app/Contents/MacOS/Sagittarius", filepath.Join("H", "Applications", "Sagittarius.app", "Contents", "MacOS", "Sagittarius")}},
		{"linux", []string{"/usr/bin/sagittarius-desktop", "/usr/local/bin/sagittarius-desktop", filepath.Join("H", ".local", "bin", "sagittarius-desktop")}},
		{"windows", []string{filepath.Join("LA", "Programs", "Sagittarius", "sagittarius-desktop.exe"), filepath.Join("PF", "Sagittarius", "sagittarius-desktop.exe")}},
	}
	for _, tc := range tests {
		t.Run(tc.goos, func(t *testing.T) {
			t.Parallel()
			if got := desktopCandidates(tc.goos, "H", getenv); !slices.Equal(got, tc.want) {
				t.Fatalf("desktopCandidates(%s) = %v, want %v", tc.goos, got, tc.want)
			}
			if desktopInstallHint(tc.goos) == "" {
				t.Fatal("empty install hint")
			}
		})
	}
}
