package bridge

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestResolveLocalDirPath(t *testing.T) {
	home := filepath.Join(string(filepath.Separator)+"h", "user")
	// TempDir is absolute on every OS (a bare "/srv" lacks a drive on Windows).
	abs := filepath.Join(t.TempDir(), "x", "..", "y")
	tests := []struct {
		name    string
		in      string
		homeErr error
		want    string
		wantErr bool
	}{
		{name: "empty is home", in: "", want: home},
		{name: "tilde is home", in: "~", want: home},
		{name: "tilde slash child", in: "~/src", want: filepath.Join(home, "src")},
		{name: "absolute cleaned", in: abs, want: filepath.Clean(abs)},
		{name: "relative rejected", in: "src/x", wantErr: true},
		{name: "home error surfaces", in: "~", homeErr: errors.New("no home"), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveLocalDirPath(tt.in, home, tt.homeErr)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("resolveLocalDirPath(%q) = %q, want error", tt.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveLocalDirPath(%q): %v", tt.in, err)
			}
			if got != tt.want {
				t.Fatalf("resolveLocalDirPath(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestListLocalDirs(t *testing.T) {
	root := t.TempDir()
	mustMkdir(t, filepath.Join(root, "beta"))
	mustMkdir(t, filepath.Join(root, "Alpha"))
	mustMkdir(t, filepath.Join(root, ".hidden"))
	if err := os.WriteFile(filepath.Join(root, "aaa.txt"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	linkOK := os.Symlink(filepath.Join(root, "beta"), filepath.Join(root, "link-to-beta")) == nil

	res, err := listLocalDirs(root)
	if err != nil {
		t.Fatalf("listLocalDirs: %v", err)
	}
	if res.Path != filepath.Clean(root) {
		t.Fatalf("Path = %q, want %q", res.Path, root)
	}
	got := map[string]bool{}
	var order []string
	for _, e := range res.Entries {
		got[e.Name] = e.IsDir
		order = append(order, e.Name)
	}
	for _, name := range []string{"Alpha", "beta", ".hidden"} {
		if !got[name] {
			t.Errorf("%s should be listed as a directory; entries=%v", name, order)
		}
	}
	if isDir, ok := got["aaa.txt"]; !ok || isDir {
		t.Errorf("aaa.txt should be listed as a file; entries=%v", order)
	}
	if linkOK && !got["link-to-beta"] {
		t.Errorf("symlinked directory should report IsDir; entries=%v", order)
	}
	if last := res.Entries[len(res.Entries)-1]; last.Name != "aaa.txt" {
		t.Errorf("files must sort after folders; order=%v", order)
	}

	if _, err := listLocalDirs(filepath.Join(root, "missing")); err == nil {
		t.Fatal("missing directory should return an error")
	}
	if _, err := listLocalDirs("relative/path"); !errors.Is(err, errLocalPathNotAbsolute) {
		t.Fatalf("relative path error = %v, want errLocalPathNotAbsolute", err)
	}
}

func TestListLocalDirsPreservesSubdirsOverCap(t *testing.T) {
	root := t.TempDir()
	// Create more than maxLocalDirEntries files with names that sort before
	// the subdirectories so a pre-filter cap would have dropped the folders.
	for i := range maxLocalDirEntries + 100 {
		name := filepath.Join(root, "a-file-"+padInt(i)+".txt")
		if err := os.WriteFile(name, nil, 0o600); err != nil {
			t.Fatalf("write file %d: %v", i, err)
		}
	}
	wantDirs := []string{"zzz-one", "zzz-two", "mmm-three"}
	for _, d := range wantDirs {
		mustMkdir(t, filepath.Join(root, d))
	}

	res, err := listLocalDirs(root)
	if err != nil {
		t.Fatalf("listLocalDirs: %v", err)
	}
	if len(res.Entries) != maxLocalDirEntries {
		t.Fatalf("len(Entries) = %d, want %d", len(res.Entries), maxLocalDirEntries)
	}
	found := map[string]bool{}
	for _, e := range res.Entries {
		if e.IsDir {
			found[e.Name] = true
		}
	}
	for _, d := range wantDirs {
		if !found[d] {
			t.Errorf("subdirectory %q was dropped by maxLocalDirEntries cap", d)
		}
	}
}

func padInt(n int) string {
	b := []byte{'0', '0', '0', '0'}
	for i := 3; i >= 0; i-- {
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b)
}

func mustMkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.Mkdir(p, 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", p, err)
	}
}
