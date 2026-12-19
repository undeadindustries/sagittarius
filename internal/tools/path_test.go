package tools

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestResolvePathSymlinks(t *testing.T) {
	root := t.TempDir()
	ws, err := NewWorkspace(root)
	if err != nil {
		t.Fatalf("NewWorkspace: %v", err)
	}

	outsideDir := t.TempDir()

	// Setup directories inside workspace
	subDir := filepath.Join(root, "sub")
	if err := os.MkdirAll(subDir, 0755); err != nil {
		t.Fatal(err)
	}
	targetDir := filepath.Join(root, "target")
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		t.Fatal(err)
	}

	// 1. Symlink directory to another directory inside workspace
	linkInside := filepath.Join(root, "link_inside")
	if err := os.Symlink(targetDir, linkInside); err != nil {
		t.Fatal(err)
	}

	// 2. Symlink directory to outside workspace
	linkOutside := filepath.Join(root, "link_outside")
	if err := os.Symlink(outsideDir, linkOutside); err != nil {
		t.Fatal(err)
	}

	// 3. Broken symlink
	brokenLink := filepath.Join(root, "broken_link")
	if err := os.Symlink(filepath.Join(root, "does_not_exist"), brokenLink); err != nil {
		t.Fatal(err)
	}

	// 4. Nested chained symlinks: link1 -> link2 -> target
	linkChained := filepath.Join(root, "link_chained")
	if err := os.Symlink(linkInside, linkChained); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name        string
		input       string
		wantRel     string
		expectError bool
		errContains string
	}{
		{
			name:    "regular nonexistent file in existing dir",
			input:   "sub/newfile.txt",
			wantRel: "sub/newfile.txt",
		},
		{
			name:    "nonexistent file in deeply nested nonexistent dir",
			input:   "sub/a/b/c/newfile.txt",
			wantRel: "sub/a/b/c/newfile.txt",
		},
		{
			name:    "nonexistent file through inside symlink resolves to target dir",
			input:   "link_inside/newfile.txt",
			wantRel: "target/newfile.txt",
		},
		{
			name:    "nonexistent file through chained symlink resolves to target dir",
			input:   "link_chained/nested/newfile.txt",
			wantRel: "target/nested/newfile.txt",
		},
		{
			name:        "nonexistent file through outside symlink fails with outside error",
			input:       "link_outside/escape.txt",
			expectError: true,
			errContains: "resolves outside the trusted workspace",
		},
		{
			name:        "nonexistent file through broken symlink fails with resolve error",
			input:       "broken_link/newfile.txt",
			expectError: true,
			errContains: "resolve symlinks",
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			resolved, err := ws.ResolvePath(tc.input)
			if tc.expectError {
				if err == nil {
					t.Fatalf("ResolvePath(%q) = %q, want error containing %q", tc.input, resolved, tc.errContains)
				}
				if tc.errContains != "" && !strings.Contains(err.Error(), tc.errContains) {
					t.Fatalf("ResolvePath(%q) error = %q, want error containing %q", tc.input, err.Error(), tc.errContains)
				}
				return
			}
			if err != nil {
				t.Fatalf("ResolvePath(%q) unexpected error: %v", tc.input, err)
			}

			rel, err := ws.RelativePath(tc.input)
			if err != nil {
				t.Fatalf("RelativePath(%q) unexpected error: %v", tc.input, err)
			}
			if rel != tc.wantRel {
				t.Fatalf("RelativePath(%q) = %q, want %q", tc.input, rel, tc.wantRel)
			}
		})
	}
}

func TestNewWorkspaceRejectsEmptyAndRelativeInput(t *testing.T) {
	cases := []struct {
		name        string
		input       string
		errContains string
	}{
		{name: "empty", input: "", errContains: "required"},
		{name: "whitespace", input: "   ", errContains: "required"},
		{name: "dot", input: ".", errContains: "absolute path"},
		{name: "relative", input: "repo/sub", errContains: "absolute path"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ws, err := NewWorkspace(tc.input)
			if err == nil {
				t.Fatalf("NewWorkspace(%q) = %v, want error containing %q", tc.input, ws, tc.errContains)
			}
			if !strings.Contains(err.Error(), tc.errContains) {
				t.Fatalf("NewWorkspace(%q) error = %q, want substring %q", tc.input, err.Error(), tc.errContains)
			}
		})
	}
}

type fakePOSIXFileInfo struct {
	name string
	dir  bool
}

func (f fakePOSIXFileInfo) Name() string { return f.name }
func (f fakePOSIXFileInfo) Size() int64  { return 0 }
func (f fakePOSIXFileInfo) Mode() fs.FileMode {
	if f.dir {
		return fs.ModeDir | 0o755
	}
	return 0o644
}
func (f fakePOSIXFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakePOSIXFileInfo) IsDir() bool        { return f.dir }
func (f fakePOSIXFileInfo) Sys() any           { return nil }

// fakePOSIXRemoteHost models a remote Linux host reached from any daemon OS,
// including Windows, so Workspace POSIX path handling is tested without SSH.
type fakePOSIXRemoteHost struct {
	LocalHost
	dirs     map[string]bool
	files    map[string]bool
	symlinks map[string]string
}

func (h *fakePOSIXRemoteHost) Info(context.Context) (HostInfo, error) {
	return HostInfo{OS: "linux", IsRemote: true, HostID: "fake-linux"}, nil
}

func (h *fakePOSIXRemoteHost) Stat(p string) (fs.FileInfo, error) {
	if target, ok := h.symlinks[p]; ok {
		p = target
	}
	if h.dirs[p] {
		return fakePOSIXFileInfo{name: p, dir: true}, nil
	}
	if h.files[p] {
		return fakePOSIXFileInfo{name: p, dir: false}, nil
	}
	return nil, fs.ErrNotExist
}

func (h *fakePOSIXRemoteHost) Lstat(p string) (fs.FileInfo, error) {
	if _, ok := h.symlinks[p]; ok {
		return fakePOSIXFileInfo{name: p, dir: false}, nil
	}
	return h.Stat(p)
}

func (h *fakePOSIXRemoteHost) EvalSymlinks(p string) (string, error) {
	if target, ok := h.symlinks[p]; ok {
		return target, nil
	}
	if h.dirs[p] || h.files[p] {
		return p, nil
	}
	return "", fs.ErrNotExist
}

func TestWorkspacePOSIXRemoteHost(t *testing.T) {
	host := &fakePOSIXRemoteHost{
		dirs: map[string]bool{
			"/srv/proj":        true,
			"/srv/proj/pkg":    true,
			"/srv/proj/target": true,
			"/etc":             true,
		},
		files: map[string]bool{
			"/srv/proj/pkg/a.go": true,
			"/etc/passwd":        true,
		},
		symlinks: map[string]string{
			"/srv/proj/link_in":  "/srv/proj/target",
			"/srv/proj/link_out": "/etc",
		},
	}

	ws, err := NewWorkspace("/srv/proj", host)
	if err != nil {
		t.Fatalf("NewWorkspace(/srv/proj, fakePOSIXRemoteHost): %v", err)
	}
	if ws.Root() != "/srv/proj" {
		t.Fatalf("ws.Root() = %q, want /srv/proj", ws.Root())
	}

	tests := []struct {
		name        string
		input       string
		wantAbs     string
		wantRel     string
		errContains string
	}{
		{name: "relative existing file", input: "pkg/a.go", wantAbs: "/srv/proj/pkg/a.go", wantRel: "pkg/a.go"},
		{name: "absolute existing file", input: "/srv/proj/pkg/a.go", wantAbs: "/srv/proj/pkg/a.go", wantRel: "pkg/a.go"},
		{name: "nonexistent nested file", input: "pkg/sub/new.go", wantAbs: "/srv/proj/pkg/sub/new.go", wantRel: "pkg/sub/new.go"},
		{name: "root itself", input: "/srv/proj", wantAbs: "/srv/proj", wantRel: "."},
		{name: "symlink inside root", input: "link_in/new.go", wantAbs: "/srv/proj/target/new.go", wantRel: "target/new.go"},
		{name: "symlink outside root", input: "link_out/passwd", errContains: "resolves outside the trusted workspace"},
		{name: "dot-dot escape", input: "../etc/passwd", errContains: "outside the trusted workspace"},
		{name: "sibling prefix escape", input: "/srv/project2/a.go", errContains: "outside the trusted workspace"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotAbs, err := ws.ResolvePath(tc.input)
			if tc.errContains != "" {
				if err == nil {
					t.Fatalf("ResolvePath(%q) = %q, want error containing %q", tc.input, gotAbs, tc.errContains)
				}
				if !strings.Contains(err.Error(), tc.errContains) {
					t.Fatalf("ResolvePath(%q) error = %q, want substring %q", tc.input, err.Error(), tc.errContains)
				}
				return
			}
			if err != nil {
				t.Fatalf("ResolvePath(%q) unexpected error: %v", tc.input, err)
			}
			if gotAbs != tc.wantAbs {
				t.Fatalf("ResolvePath(%q) = %q, want %q", tc.input, gotAbs, tc.wantAbs)
			}
			gotRel, err := ws.RelativePath(tc.input)
			if err != nil {
				t.Fatalf("RelativePath(%q) unexpected error: %v", tc.input, err)
			}
			if gotRel != tc.wantRel {
				t.Fatalf("RelativePath(%q) = %q, want %q", tc.input, gotRel, tc.wantRel)
			}
		})
	}
}

func TestValidatePathString(t *testing.T) {
	t.Parallel()

	ok255 := strings.Repeat("a", maxComponentLength)
	bad256 := strings.Repeat("a", maxComponentLength+1)

	tests := []struct {
		name        string
		input       string
		errContains string
	}{
		{name: "simple path", input: "internal/tools/path.go"},
		{name: "windows separators", input: `internal\tools\path.go`},
		{name: "component exactly 255", input: "dir/" + ok255 + "/file.go"},
		{name: "component 256 slash", input: "dir/" + bad256 + "/file.go", errContains: "path component is too long"},
		{name: "component 256 backslash", input: `dir\` + bad256 + `\file.go`, errContains: "path component is too long"},
		{name: "empty", input: "   ", errContains: "non-empty"},
		{name: "newline", input: "foo\nbar", errContains: "invalid characters"},
		{name: "carriage return", input: "foo\rbar", errContains: "invalid characters"},
		{name: "nul byte", input: "foo\x00bar", errContains: "invalid characters"},
		{name: "tab", input: "foo\tbar", errContains: "invalid characters"},
		{name: "log marker AssertionError start", input: "AssertionError: failed", errContains: "log fragment"},
		{name: "log marker FAIL after slash", input: "dir/FAIL pkg", errContains: "log fragment"},
		{name: "log marker checkmark after backslash", input: `dir\✓ passed`, errContains: "log fragment"},
		{name: "log marker cross start", input: "× failed test", errContains: "log fragment"},
		{name: "log marker TestingLibrary", input: "a/TestingLibraryElementError: oops", errContains: "log fragment"},
		{name: "non-prefix AssertionError allowed", input: "myAssertionError:file.go"},
		{name: "suspicious long quote path", input: `this/is/a/"quoted"/very-long-path.go`, errContains: "suspicious characters"},
		{name: "path too long", input: strings.Repeat("a/", maxPathLength/2+2), errContains: "path is too long"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := validatePathString(tc.input)
			if tc.errContains == "" {
				if err != nil {
					t.Fatalf("validatePathString(%q) = %v, want nil", tc.input, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.errContains) {
				t.Fatalf("validatePathString(%q) = %v, want error containing %q", tc.input, err, tc.errContains)
			}
		})
	}
}
