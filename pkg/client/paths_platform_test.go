package client

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestPlatformCLIDirs(t *testing.T) {
	t.Parallel()

	env := map[string]string{
		"LOCALAPPDATA": filepath.Join("C:", "Users", "u", "AppData", "Local"),
		"ProgramFiles": filepath.Join("C:", "Program Files"),
	}
	getenv := func(k string) string { return env[k] }
	home := filepath.Join("h", "u")

	tests := []struct {
		goos string
		want []string
	}{
		{"darwin", []string{"/opt/homebrew/bin", "/usr/local/bin", filepath.Join(home, ".sagittarius", "bin")}},
		{"linux", []string{"/usr/bin", "/usr/local/bin", filepath.Join(home, ".local", "bin"), filepath.Join(home, ".sagittarius", "bin")}},
		{"windows", []string{
			filepath.Join(env["LOCALAPPDATA"], "Programs", "Sagittarius"),
			filepath.Join(env["ProgramFiles"], "Sagittarius"),
			filepath.Join(home, ".sagittarius", "bin"),
		}},
	}
	for _, tc := range tests {
		t.Run(tc.goos, func(t *testing.T) {
			t.Parallel()
			if got := platformCLIDirs(tc.goos, home, getenv); !slices.Equal(got, tc.want) {
				t.Fatalf("platformCLIDirs(%s) = %v, want %v", tc.goos, got, tc.want)
			}
		})
	}
}

func TestPlatformCLIDirsNoHome(t *testing.T) {
	t.Parallel()
	got := platformCLIDirs("linux", "", func(string) string { return "" })
	if !slices.Equal(got, []string{"/usr/bin", "/usr/local/bin"}) {
		t.Fatalf("got %v", got)
	}
}

func TestFallbackScopeWindows(t *testing.T) {
	tests := []struct {
		name, user, want string
	}{
		{name: "plain account", user: "rob", want: "rob"},
		{name: "empty falls back", user: "", want: "user"},
		{name: "separator rejected", user: `evil\..\x`, want: "user"},
		{name: "colon rejected", user: "a:b", want: "user"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("USERNAME", tt.user)
			if got := fallbackScope("windows"); got != tt.want {
				t.Fatalf("fallbackScope(windows) with USERNAME=%q = %q, want %q", tt.user, got, tt.want)
			}
		})
	}
}
