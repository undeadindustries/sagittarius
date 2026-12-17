package tools

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestGuardPathKey(t *testing.T) {
	sep := string(filepath.Separator)
	join := func(parts ...string) string { return strings.Join(parts, sep) }
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"case folded", join("", "Repo", ".SAGITTARIUS", "Snapshots"), join("", "repo", ".sagittarius", "snapshots")},
		{"trailing dots and spaces dropped", join("", "repo", ".git. ", "hooks"), join("", "repo", ".git", "hooks")},
		{"alternate data stream dropped", join("", "repo", "snapshots:ads"), join("", "repo", "snapshots")},
		{"dot-only component kept", join("", "repo", "..."), join("", "repo", "...")},
		{"plain path unchanged", join("", "repo", "src", "main.go"), join("", "repo", "src", "main.go")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := GuardPathKey(tt.in); got != tt.want {
				t.Fatalf("GuardPathKey(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestIsProtectedWritePathAliases(t *testing.T) {
	root := filepath.Join(string(filepath.Separator), "repo")
	tests := []struct {
		name string
		rel  []string
		want bool
	}{
		{"exact", []string{".sagittarius", "snapshots"}, true},
		{"upper case", []string{".SAGITTARIUS", "Snapshots", "x"}, true},
		{"trailing dot", []string{".sagittarius.", "snapshots"}, true},
		{"stream suffix", []string{".sagittarius", "snapshots:ads"}, true},
		{"sibling allowed", []string{".sagittarius", "settings.json"}, false},
		{"source allowed", []string{"src", "snapshots.go"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			abs := filepath.Join(append([]string{root}, tt.rel...)...)
			if got := IsProtectedWritePath(root, abs); got != tt.want {
				t.Fatalf("IsProtectedWritePath(%q) = %v, want %v", abs, got, tt.want)
			}
		})
	}
}

func TestValidateWindowsPath(t *testing.T) {
	tests := []struct {
		path    string
		wantErr bool
	}{
		{`C:\x\file.txt`, false},
		{`src/main.go`, false},
		{`CONFIG`, false},
		{`console.log`, false},
		{`.git\hooks`, false},
		{`a.txt:stream`, true},
		{`dir::$INDEX_ALLOCATION`, true},
		{`dir/NUL`, true},
		{`nul.txt`, true},
		{`COM1.log`, true},
		{`lpt¹`, true},
		{`aux .txt`, true},
		{`\\?\C:\x`, true},
		{`\\.\pipe\x`, true},
		{`//./pipe/x`, true},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			err := validateWindowsPath(tt.path)
			if (err != nil) != tt.wantErr {
				t.Fatalf("validateWindowsPath(%q) err = %v, wantErr %v", tt.path, err, tt.wantErr)
			}
		})
	}
}

func TestResolvePathWindowsHostRejectsAliases(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX /virtual/workspace root")
	}
	const root = "/virtual/workspace"
	tests := []struct {
		name    string
		goos    string
		path    string
		wantErr bool
	}{
		{"windows rejects stream", "windows", "notes.txt:hidden", true},
		{"windows rejects device", "windows", "out/nul.txt", true},
		{"windows allows normal file", "windows", "notes.txt", false},
		{"linux allows colon", "linux", "notes.txt:hidden", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fh := newFakeHost(root)
			fh.goos = tt.goos
			ws, err := NewWorkspace(root, fh)
			if err != nil {
				t.Fatalf("NewWorkspace: %v", err)
			}
			_, err = ws.ResolvePath(tt.path)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ResolvePath(%q) err = %v, wantErr %v", tt.path, err, tt.wantErr)
			}
		})
	}
}
