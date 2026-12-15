package client

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func writePointerFile(t *testing.T, home string, raw []byte) string {
	t.Helper()
	dir := filepath.Join(home, sagittariusDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir canonical dir: %v", err)
	}
	p := filepath.Join(dir, HomePointerFileName)
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatalf("write home pointer: %v", err)
	}
	return p
}

func TestCanonicalAndPointerPaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv(GlobalDirEnvOverride, "")

	wantCanonical := filepath.Join(home, sagittariusDirName)
	gotCanonical, err := CanonicalGlobalHomeDir()
	if err != nil {
		t.Fatalf("CanonicalGlobalHomeDir: %v", err)
	}
	if gotCanonical != wantCanonical {
		t.Fatalf("CanonicalGlobalHomeDir = %q, want %q", gotCanonical, wantCanonical)
	}

	wantPtr := filepath.Join(wantCanonical, HomePointerFileName)
	gotPtr, err := HomePointerPath()
	if err != nil {
		t.Fatalf("HomePointerPath: %v", err)
	}
	if gotPtr != wantPtr {
		t.Fatalf("HomePointerPath = %q, want %q", gotPtr, wantPtr)
	}
}

func TestResolveGlobalHomeDir(t *testing.T) {
	tests := []struct {
		name      string
		setup     func(t *testing.T, home string) (envDir string, want string)
		wantError bool
	}{
		{
			name: "default without pointer or env",
			setup: func(_ *testing.T, home string) (string, string) {
				return "", filepath.Join(home, sagittariusDirName)
			},
		},
		{
			name: "home.json absolute redirect",
			setup: func(t *testing.T, home string) (string, string) {
				target := filepath.Join(t.TempDir(), "custom-global")
				raw, err := json.Marshal(HomePointer{
					Version:            1,
					GlobalDir:          target + string(filepath.Separator),
					ManagedEntries:     []string{"settings.json"},
					PreexistingEntries: []string{"AGENTS.md", "skills/other"},
				})
				if err != nil {
					t.Fatal(err)
				}
				writePointerFile(t, home, raw)
				return "", filepath.Clean(target)
			},
		},
		{
			name: "home.json tilde expansion against SAGITTARIUS_HOME",
			setup: func(t *testing.T, home string) (string, string) {
				raw, err := json.Marshal(HomePointer{
					Version:   1,
					GlobalDir: "~/.agent",
				})
				if err != nil {
					t.Fatal(err)
				}
				writePointerFile(t, home, raw)
				return "", filepath.Join(home, ".agent")
			},
		},
		{
			name: "SAGITTARIUS_DIR absolute takes precedence over home.json",
			setup: func(t *testing.T, home string) (string, string) {
				ptrTarget := filepath.Join(t.TempDir(), "from-pointer")
				envTarget := filepath.Join(t.TempDir(), "from-env")
				raw, err := json.Marshal(HomePointer{Version: 1, GlobalDir: ptrTarget})
				if err != nil {
					t.Fatal(err)
				}
				writePointerFile(t, home, raw)
				return envTarget + string(filepath.Separator), filepath.Clean(envTarget)
			},
		},
		{
			name: "SAGITTARIUS_DIR tilde takes precedence over home.json",
			setup: func(t *testing.T, home string) (string, string) {
				ptrTarget := filepath.Join(t.TempDir(), "from-pointer")
				raw, err := json.Marshal(HomePointer{Version: 1, GlobalDir: ptrTarget})
				if err != nil {
					t.Fatal(err)
				}
				writePointerFile(t, home, raw)
				return "~/.env-agent", filepath.Join(home, ".env-agent")
			},
		},
		{
			name: "corrupt home.json falls back to canonical",
			setup: func(t *testing.T, home string) (string, string) {
				writePointerFile(t, home, []byte("{not-valid-json"))
				return "", filepath.Join(home, sagittariusDirName)
			},
		},
		{
			name: "home.json with empty globalDir falls back to canonical",
			setup: func(t *testing.T, home string) (string, string) {
				writePointerFile(t, home, []byte(`{"version":1,"globalDir":"   "}`))
				return "", filepath.Join(home, sagittariusDirName)
			},
		},
		{
			name: "home.json with relative globalDir falls back to canonical",
			setup: func(t *testing.T, home string) (string, string) {
				writePointerFile(t, home, []byte(`{"version":1,"globalDir":"relative/dir"}`))
				return "", filepath.Join(home, sagittariusDirName)
			},
		},
		{
			name: "home.json with bare tilde falls back to canonical",
			setup: func(t *testing.T, home string) (string, string) {
				writePointerFile(t, home, []byte(`{"version":1,"globalDir":"~"}`))
				return "", filepath.Join(home, sagittariusDirName)
			},
		},
		{
			name: "directory at home.json path falls back to canonical",
			setup: func(t *testing.T, home string) (string, string) {
				dirPath := filepath.Join(home, sagittariusDirName, HomePointerFileName)
				if err := os.MkdirAll(dirPath, 0o700); err != nil {
					t.Fatal(err)
				}
				return "", filepath.Join(home, sagittariusDirName)
			},
		},
		{
			name: "oversized home.json falls back to canonical",
			setup: func(t *testing.T, home string) (string, string) {
				pad := strings.Repeat("a", int(maxHomePointerBytes)+1024)
				writePointerFile(t, home, []byte(`{"version":1,"globalDir":"`+pad+`"}`))
				return "", filepath.Join(home, sagittariusDirName)
			},
		},
		{
			name: "invalid SAGITTARIUS_DIR bare tilde returns error",
			setup: func(_ *testing.T, _ string) (string, string) {
				return "~", ""
			},
			wantError: true,
		},
		{
			name: "invalid SAGITTARIUS_DIR tilde slash returns error",
			setup: func(_ *testing.T, _ string) (string, string) {
				return "~/", ""
			},
			wantError: true,
		},
		{
			name: "invalid SAGITTARIUS_DIR relative path returns error",
			setup: func(_ *testing.T, _ string) (string, string) {
				return "relative/sagittarius", ""
			},
			wantError: true,
		},
		{
			name: "invalid SAGITTARIUS_DIR control char returns error",
			setup: func(_ *testing.T, home string) (string, string) {
				return filepath.Join(home, "bad\npath"), ""
			},
			wantError: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("SAGITTARIUS_HOME", home)
			envDir, want := tc.setup(t, home)
			t.Setenv(GlobalDirEnvOverride, envDir)

			got, err := ResolveGlobalHomeDir()
			if tc.wantError {
				if err == nil {
					t.Fatalf("ResolveGlobalHomeDir() = %q, nil; want error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ResolveGlobalHomeDir: %v", err)
			}
			if got != want {
				t.Fatalf("ResolveGlobalHomeDir() = %q, want %q", got, want)
			}
		})
	}
}

func TestDefaultSocketPathFollowsGlobalDirOverride(t *testing.T) {
	// Keep temp path short so <target>/run/daemon.sock stays under UnixSocketPathLimit.
	shortBase, err := os.MkdirTemp("", "saghp-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() {
		_ = os.RemoveAll(shortBase)
	})

	home := filepath.Join(shortBase, "h")
	ptrTarget := filepath.Join(shortBase, "p")
	envTarget := filepath.Join(shortBase, "e")

	t.Run("home.json redirect", func(t *testing.T) {
		t.Setenv("SAGITTARIUS_DAEMON_SOCKET", "")
		t.Setenv("XDG_RUNTIME_DIR", "")
		t.Setenv("LOCALAPPDATA", "")
		t.Setenv("SAGITTARIUS_HOME", home)
		t.Setenv(GlobalDirEnvOverride, "")

		raw, err := json.Marshal(HomePointer{Version: 1, GlobalDir: ptrTarget})
		if err != nil {
			t.Fatal(err)
		}
		writePointerFile(t, home, raw)

		want := filepath.Join(ptrTarget, "run", socketFileName)
		if len(want) >= UnixSocketPathLimit {
			t.Skipf("temp path %q (%d bytes) exceeds UnixSocketPathLimit %d", want, len(want), UnixSocketPathLimit)
		}

		got, err := DefaultSocketPath()
		if err != nil {
			t.Fatalf("DefaultSocketPath: %v", err)
		}
		if got != want {
			t.Fatalf("DefaultSocketPath = %q, want %q", got, want)
		}
	})

	t.Run("SAGITTARIUS_DIR overrides home.json", func(t *testing.T) {
		t.Setenv("SAGITTARIUS_DAEMON_SOCKET", "")
		t.Setenv("XDG_RUNTIME_DIR", "")
		t.Setenv("LOCALAPPDATA", "")
		t.Setenv("SAGITTARIUS_HOME", home)
		t.Setenv(GlobalDirEnvOverride, envTarget)

		want := filepath.Join(envTarget, "run", socketFileName)
		if len(want) >= UnixSocketPathLimit {
			t.Skipf("temp path %q (%d bytes) exceeds UnixSocketPathLimit %d", want, len(want), UnixSocketPathLimit)
		}

		got, err := DefaultSocketPath()
		if err != nil {
			t.Fatalf("DefaultSocketPath: %v", err)
		}
		if got != want {
			t.Fatalf("DefaultSocketPath = %q, want %q", got, want)
		}
	})
}

func TestPlatformCLIDirsFollowsGlobalDirOverride(t *testing.T) {
	home := t.TempDir()
	ptrTarget := filepath.Join(t.TempDir(), "ptr-global")
	envTarget := filepath.Join(t.TempDir(), "env-global")

	raw, err := json.Marshal(HomePointer{Version: 1, GlobalDir: ptrTarget})
	if err != nil {
		t.Fatal(err)
	}
	writePointerFile(t, home, raw)

	t.Run("home.json redirect", func(t *testing.T) {
		dirs := platformCLIDirs(runtime.GOOS, home, func(string) string { return "" })
		wantBin := filepath.Join(ptrTarget, "bin")
		if !slices.Contains(dirs, wantBin) {
			t.Fatalf("platformCLIDirs = %v, want %q", dirs, wantBin)
		}
		canonicalBin := filepath.Join(home, sagittariusDirName, "bin")
		if slices.Contains(dirs, canonicalBin) {
			t.Fatalf("platformCLIDirs = %v, did not expect canonical %q when redirected", dirs, canonicalBin)
		}
	})

	t.Run("SAGITTARIUS_DIR overrides home.json", func(t *testing.T) {
		getenv := func(k string) string {
			if k == GlobalDirEnvOverride {
				return envTarget
			}
			return ""
		}
		dirs := platformCLIDirs(runtime.GOOS, home, getenv)
		wantBin := filepath.Join(envTarget, "bin")
		if !slices.Contains(dirs, wantBin) {
			t.Fatalf("platformCLIDirs = %v, want %q", dirs, wantBin)
		}
	})
}
