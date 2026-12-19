package toolhost

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestIsProtectedHostWriteAliases(t *testing.T) {
	root := filepath.Join(string(filepath.Separator), "repo")
	tests := []struct {
		name  string
		rel   []string
		globs []string
		want  bool
	}{
		{"git config", []string{".git", "config"}, nil, true},
		{"upper-case hook", []string{".GIT", "hooks", "pre-commit"}, nil, true},
		{"trailing dot git dir", []string{".git.", "config"}, nil, true},
		{"stream on config", []string{".git", "config:evil"}, nil, true},
		{"glob matches folded case", []string{"Secrets", "Prod.env"}, []string{"secrets/*.env"}, true},
		{"git objects allowed", []string{".git", "objects", "ab"}, nil, false},
		{"source allowed", []string{"src", "main.go"}, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			abs := filepath.Join(append([]string{root}, tt.rel...)...)
			if got := isProtectedHostWrite(root, abs, tt.globs); got != tt.want {
				t.Fatalf("isProtectedHostWrite(%q) = %v, want %v", abs, got, tt.want)
			}
		})
	}
}

func TestSandboxAllowsReadOnlyTopLevelSagittariusMarkdownOnly(t *testing.T) {
	home := t.TempDir()
	ws := filepath.Join(home, "src", "proj")
	sagDir := filepath.Join(home, ".sagittarius")
	histDir := filepath.Join(sagDir, "history")
	for _, dir := range []string{ws, histDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	agentsPath := filepath.Join(sagDir, "AGENTS.md")
	sparkRefPath := filepath.Join(sagDir, "SPARK-LLM.md")
	credsPath := filepath.Join(sagDir, "sagittarius-credentials.json")
	settingsPath := filepath.Join(sagDir, "settings.json")
	subdirMDPath := filepath.Join(histDir, "secret.md")

	for p, body := range map[string]string{
		agentsPath:   "# Host Rules\n",
		sparkRefPath: "# Spark Reference\n",
		credsPath:    `{"secret":"do-not-read"}`,
		settingsPath: `{"providers":{}}`,
		subdirMDPath: "# Nested\n",
	} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}

	sbx, err := openSandbox(ws, home, true, nil)
	if err != nil {
		t.Fatalf("openSandbox: %v", err)
	}
	defer func() { _ = sbx.Close() }()

	// Allowed read-only top-level .md files (including absent .md returning ErrNotExist on Stat).
	for _, allowed := range []string{agentsPath, sparkRefPath} {
		r, rel, rErr := sbx.resolveMount(allowed, false)
		if rErr != nil || r == nil {
			t.Fatalf("resolveMount(%q, read) = (%v, %q, %v), want open sagHomeRoot", allowed, r, rel, rErr)
		}
		if _, sErr := r.Stat(rel); sErr != nil {
			t.Fatalf("r.Stat(%q): %v", rel, sErr)
		}
	}
	missingMD := filepath.Join(sagDir, "MISSING.md")
	if r, rel, rErr := sbx.resolveMount(missingMD, false); rErr != nil || r == nil {
		t.Fatalf("resolveMount(missing .md) = (%v, %q, %v), want sagHomeRoot", r, rel, rErr)
	} else if _, sErr := r.Stat(rel); !errors.Is(sErr, fs.ErrNotExist) {
		t.Fatalf("Stat(missing .md) = %v, want fs.ErrNotExist", sErr)
	}

	// Writes to ~/.sagittarius/*.md must always be denied.
	if _, _, wErr := sbx.resolveMount(agentsPath, true); wErr == nil {
		t.Fatal("resolveMount(AGENTS.md, write=true) succeeded, want permission denied")
	}

	// Credentials, settings.json, and nested subdirectories must always be denied.
	for _, denied := range []string{credsPath, settingsPath, subdirMDPath} {
		if _, _, dErr := sbx.resolveMount(denied, false); dErr == nil {
			t.Fatalf("resolveMount(%q, read) succeeded, want permission denied", denied)
		}
	}

	// Symlinked .md inside ~/.sagittarius pointing to credentials must be denied.
	if runtime.GOOS != "windows" {
		linkMD := filepath.Join(sagDir, "leak.md")
		if err := os.Symlink(credsPath, linkMD); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		if _, _, sErr := sbx.resolveMount(linkMD, false); sErr == nil {
			t.Fatal("resolveMount(symlink leak.md -> credentials, read) succeeded, want permission denied")
		}
	}
}

func TestAbsForResolvedMapsSagHomeRoot(t *testing.T) {
	home := t.TempDir()
	ws := filepath.Join(home, "proj")
	sagDir := filepath.Join(home, ".sagittarius")
	for _, dir := range []string{ws, sagDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	agentsPath := filepath.Join(sagDir, "AGENTS.md")
	if err := os.WriteFile(agentsPath, []byte("# rules\n"), 0o600); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}

	sbx, err := openSandbox(ws, home, true, nil)
	if err != nil {
		t.Fatalf("openSandbox: %v", err)
	}
	defer func() { _ = sbx.Close() }()

	r, rel, err := sbx.resolveMount(agentsPath, false)
	if err != nil || r == nil {
		t.Fatalf("resolveMount(AGENTS.md) = (%v, %q, %v), want sagHomeRoot", r, rel, err)
	}
	got, err := sbx.absForResolved(r, rel)
	if err != nil {
		t.Fatalf("absForResolved: %v", err)
	}
	want, _ := filepath.EvalSymlinks(agentsPath)
	if want == "" {
		want = agentsPath
	}
	if got != want {
		t.Fatalf("absForResolved(sagHomeRoot, %q) = %q, want %q", rel, got, want)
	}
}

func TestUnconfinedAllowsSymlinkedSagittariusMarkdown(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks require elevated privileges on Windows")
	}
	home := t.TempDir()
	ws := filepath.Join(home, "proj")
	sagDir := filepath.Join(home, ".sagittarius")
	for _, dir := range []string{ws, sagDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	target := filepath.Join(home, "shared-agents.md")
	if err := os.WriteFile(target, []byte("# shared\n"), 0o600); err != nil {
		t.Fatalf("write target: %v", err)
	}
	linkPath := filepath.Join(sagDir, "AGENTS.md")
	if err := os.Symlink(target, linkPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	sbx, err := openSandbox(ws, home, false, nil)
	if err != nil {
		t.Fatalf("openSandbox(enforce=false): %v", err)
	}
	defer func() { _ = sbx.Close() }()

	r, rel, err := sbx.resolveMount(linkPath, false)
	if err != nil {
		t.Fatalf("resolveMount(symlink AGENTS.md, enforce=false) err = %v, want nil", err)
	}
	if r != nil || rel != linkPath {
		t.Fatalf("resolveMount = (%v, %q), want (nil, %q)", r, rel, linkPath)
	}
}

func TestOpenFallbackScratchMount(t *testing.T) {
	m, ok := openFallbackScratchMount()
	if !ok {
		t.Fatal("openFallbackScratchMount returned ok=false")
	}
	defer func() { _ = m.root.Close() }()
	if m.abs == "" || m.root == nil {
		t.Fatalf("unexpected fallback scratch mount: %+v", m)
	}
	cleanTemp := filepath.Clean(os.TempDir())
	if realTemp, err := filepath.EvalSymlinks(cleanTemp); err == nil {
		cleanTemp = realTemp
	}
	if filepath.Clean(m.abs) == filepath.Clean(cleanTemp) {
		t.Fatalf("fallback scratch mount %q must be a dedicated subdirectory, not os.TempDir() itself", m.abs)
	}
	if !strings.HasPrefix(strings.ToLower(filepath.Base(m.abs)), "sagittarius") {
		t.Fatalf("fallback scratch mount base = %q, want prefix 'sagittarius'", filepath.Base(m.abs))
	}
	if _, err := m.root.Stat("."); err != nil {
		t.Fatalf("fallback root Stat(.): %v", err)
	}
}
