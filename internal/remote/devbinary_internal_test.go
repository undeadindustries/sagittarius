package remote

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestStampedVersion(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		ldflags string
		want    string
	}{
		{"empty", "", ""},
		{"makefile", "-X github.com/undeadindustries/sagittarius/internal/version.Version=v0.29.7-78-g5c14c70-dirty -X github.com/undeadindustries/sagittarius/internal/version.Commit=5c14c70", "v0.29.7-78-g5c14c70-dirty"},
		{"stripped remote companion", "-s -w -X github.com/undeadindustries/sagittarius/internal/version.Version=v0.29.7-106-ge2a0b61 -X github.com/undeadindustries/sagittarius/internal/version.Commit=e2a0b61", "v0.29.7-106-ge2a0b61"},
		{"quoted", `"-X example.com/m/internal/version.Version=v1.0.0"`, "v1.0.0"},
		{"other symbols only", "-s -w -X example.com/m/internal/version.Commit=abc", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := stampedVersion(tc.ldflags); got != tc.want {
				t.Fatalf("stampedVersion(%q) = %q, want %q", tc.ldflags, got, tc.want)
			}
		})
	}
}

// buildCompanion cross-compiles a tiny linux/amd64 program stamped with ver so
// resolveLocalBuildFrom can be exercised against real Go build info.
func buildCompanion(t *testing.T, dst, ver string) {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("go toolchain not on PATH: %v", err)
	}
	src := filepath.Join(t.TempDir(), "main.go")
	if err := os.WriteFile(src, []byte("package main\n\nfunc main() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(goBin, "build", "-o", dst, "-ldflags", "-s -w -X example.com/m/internal/version.Version="+ver, src)
	cmd.Dir = filepath.Dir(src)
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0", "GOFLAGS=", "GO111MODULE=on")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build companion: %v\n%s", err, out)
	}
}

func TestResolveLocalBuildFrom(t *testing.T) {
	if testing.Short() {
		t.Skip("cross-compiles companion binaries")
	}
	const goodVer = "v1.2.3-4-gabc1234"
	tmpl := t.TempDir()
	good := filepath.Join(tmpl, "good")
	newer := filepath.Join(tmpl, "newer")
	nextMajor := filepath.Join(tmpl, "next-major")
	stale := filepath.Join(tmpl, "stale")
	buildCompanion(t, good, goodVer)
	buildCompanion(t, newer, "v1.2.3-7-g9999999")
	buildCompanion(t, nextMajor, "v2.0.0-1-g8888888")
	buildCompanion(t, stale, "v1.2.3-3-gdef5678")

	place := func(t *testing.T, src, dst string) {
		t.Helper()
		data, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	linux := localBuildTarget{goos: "linux", goarch: "amd64", version: goodVer}

	t.Run("self matches platform", func(t *testing.T) {
		exe := filepath.Join(t.TempDir(), "sagittarius")
		got, _, err := resolveLocalBuildFrom(exe, "linux", "amd64", linux)
		if err != nil || got != exe {
			t.Fatalf("got %q, %v; want self %q", got, err, exe)
		}
	})
	t.Run("bin remote companion", func(t *testing.T) {
		binDir := t.TempDir()
		want := filepath.Join(binDir, "remote", CompanionFileName("linux", "amd64"))
		place(t, good, want)
		got, _, err := resolveLocalBuildFrom(filepath.Join(binDir, "sagittarius"), "darwin", "arm64", linux)
		if err != nil || got != want {
			t.Fatalf("got %q, %v; want %q", got, err, want)
		}
	})
	t.Run("app bundle companion", func(t *testing.T) {
		contents := filepath.Join(t.TempDir(), "Sagittarius.app", "Contents")
		want := filepath.Join(contents, "Resources", "remote", CompanionFileName("linux", "amd64"))
		place(t, good, want)
		got, _, err := resolveLocalBuildFrom(filepath.Join(contents, "Helpers", "sagittarius"), "darwin", "arm64", linux)
		if err != nil || got != want {
			t.Fatalf("got %q, %v; want %q", got, err, want)
		}
	})
	t.Run("stale companion rejected", func(t *testing.T) {
		binDir := t.TempDir()
		place(t, stale, filepath.Join(binDir, "remote", CompanionFileName("linux", "amd64")))
		_, _, err := resolveLocalBuildFrom(filepath.Join(binDir, "sagittarius"), "darwin", "arm64", linux)
		if !errors.Is(err, ErrLocalBuildNotFound) || !strings.Contains(err.Error(), "built as version") {
			t.Fatalf("err = %v, want stale-version rejection", err)
		}
	})
	t.Run("newer same-major companion accepted after bundle rebuild", func(t *testing.T) {
		contents := filepath.Join(t.TempDir(), "Sagittarius.app", "Contents")
		want := filepath.Join(contents, "Resources", "remote", CompanionFileName("linux", "amd64"))
		place(t, newer, want)
		got, _, err := resolveLocalBuildFrom(filepath.Join(contents, "Helpers", "sagittarius"), "darwin", "arm64", linux)
		if err != nil || got != want {
			t.Fatalf("got %q, %v; want newer companion %q", got, err, want)
		}
	})
	t.Run("cross-major newer companion rejected", func(t *testing.T) {
		binDir := t.TempDir()
		place(t, nextMajor, filepath.Join(binDir, "remote", CompanionFileName("linux", "amd64")))
		_, _, err := resolveLocalBuildFrom(filepath.Join(binDir, "sagittarius"), "darwin", "arm64", linux)
		if !errors.Is(err, ErrLocalBuildNotFound) || !strings.Contains(err.Error(), "built as version") {
			t.Fatalf("err = %v, want cross-major rejection", err)
		}
	})
	t.Run("wrong arch rejected", func(t *testing.T) {
		binDir := t.TempDir()
		place(t, good, filepath.Join(binDir, "remote", CompanionFileName("linux", "arm64")))
		want := localBuildTarget{goos: "linux", goarch: "arm64", version: goodVer}
		_, _, err := resolveLocalBuildFrom(filepath.Join(binDir, "sagittarius"), "darwin", "arm64", want)
		if !errors.Is(err, ErrLocalBuildNotFound) || !strings.Contains(err.Error(), "GOARCH") {
			t.Fatalf("err = %v, want GOARCH rejection", err)
		}
	})
	t.Run("nothing found lists searched paths", func(t *testing.T) {
		_, searched, err := resolveLocalBuildFrom(filepath.Join(t.TempDir(), "sagittarius"), "darwin", "arm64", linux)
		if !errors.Is(err, ErrLocalBuildNotFound) || len(searched) != 2 {
			t.Fatalf("err = %v, searched = %v; want not-found with 2 paths", err, searched)
		}
	})
	t.Run("unstamped dev client refused", func(t *testing.T) {
		dev := localBuildTarget{goos: "linux", goarch: "amd64", version: devVersion}
		_, _, err := resolveLocalBuildFrom(filepath.Join(t.TempDir(), "sagittarius"), "linux", "amd64", dev)
		if !errors.Is(err, ErrLocalBuildNotFound) {
			t.Fatalf("err = %v, want ErrLocalBuildNotFound", err)
		}
	})
}

func TestFileSHA256CacheInvalidatesOnRewrite(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "bin")
	if err := os.WriteFile(p, []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	first, err := FileSHA256(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("second build"), 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := FileSHA256(p)
	if err != nil {
		t.Fatal(err)
	}
	if first == second || !hexSHA256Re.MatchString(second) {
		t.Fatalf("hash did not change after rewrite: %s vs %s", first, second)
	}
}
