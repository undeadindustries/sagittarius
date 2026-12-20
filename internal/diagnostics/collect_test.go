package diagnostics

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// writeFakeTool creates an executable shell script named name inside dir
// that echoes its received argv (space-joined) to stdout and exits with
// exitCode. It returns the script's absolute path.
func writeFakeTool(t *testing.T, dir, name string, exitCode int) string {
	t.Helper()
	path := filepath.Join(dir, name)
	script := "#!/bin/sh\necho \"$@\"\nexit " + itoa(exitCode) + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	return path
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// withFakeBin prepends a fresh directory containing fake tool scripts to
// PATH for the duration of the test and clears any cached lookups for the
// given commands so the fakes are actually resolved.
func withFakeBin(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return bin
}

func clearLookPathCache(_ ...string) {}

func TestToolResolverResolve(t *testing.T) {
	bin := withFakeBin(t)
	writeFakeTool(t, bin, "fake-main-ok", 0)
	writeFakeTool(t, bin, "fake-fallback-ok", 0)
	clearLookPathCache("fake-main-ok", "fake-fallback-ok", "fake-missing-xyz", "fake-missing-fallback-xyz")

	tr := newToolResolver(Options{})

	t.Run("precondition false skips silently", func(t *testing.T) {
		tool := Tool{Command: "fake-main-ok", Precondition: func(string) bool { return false }}
		got, err := tr.resolve("/tmp", tool)
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}
		if got != nil {
			t.Fatalf("resolve = %v, want nil (precondition should skip)", got)
		}
	})

	t.Run("resolves the main command when present", func(t *testing.T) {
		tool := Tool{Name: "main", Command: "fake-main-ok"}
		got, err := tr.resolve("/tmp", tool)
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}
		if got == nil || got.Command != "fake-main-ok" {
			t.Fatalf("resolve = %v, want the main tool", got)
		}
	})

	t.Run("falls back when the main command is missing", func(t *testing.T) {
		tool := Tool{
			Name:    "main",
			Command: "fake-missing-xyz",
			Fallback: &Tool{
				Name:    "fallback",
				Command: "fake-fallback-ok",
			},
		}
		got, err := tr.resolve("/tmp", tool)
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}
		if got == nil || got.Command != "fake-fallback-ok" {
			t.Fatalf("resolve = %v, want the fallback tool", got)
		}
	})

	t.Run("errors when neither the command nor its fallback exist", func(t *testing.T) {
		tool := Tool{
			Name:    "main",
			Command: "fake-missing-xyz",
			Fallback: &Tool{
				Name:    "fallback",
				Command: "fake-missing-fallback-xyz",
			},
		}
		got, err := tr.resolve("/tmp", tool)
		if err == nil {
			t.Fatalf("resolve = %v, %v; want a lookup error", got, err)
		}
		if got != nil {
			t.Fatalf("resolve tool = %v, want nil on error", got)
		}
	})
}

func TestToolResolverRepoLocalPolicy(t *testing.T) {
	wsRoot := t.TempDir()
	binDir := filepath.Join(wsRoot, "node_modules", ".bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	newTool := func(cmd string) Tool { return Tool{Name: cmd, Command: cmd} }

	t.Run("allow runs without prompting", func(t *testing.T) {
		writeFakeTool(t, binDir, "repolocal-allow", 0)
		clearLookPathCache("repolocal-allow")
		tr := newToolResolver(Options{Root: wsRoot, RepoLocalPolicy: RepoLocalAllow})
		got, err := tr.resolve(wsRoot, newTool("repolocal-allow"))
		if err != nil || got == nil {
			t.Fatalf("resolve = %v, %v; want the tool allowed", got, err)
		}
	})

	t.Run("deny skips silently without a missing-tool error", func(t *testing.T) {
		writeFakeTool(t, binDir, "repolocal-deny", 0)
		clearLookPathCache("repolocal-deny")
		tr := newToolResolver(Options{Root: wsRoot, RepoLocalPolicy: RepoLocalDeny})
		got, err := tr.resolve(wsRoot, newTool("repolocal-deny"))
		if err != nil {
			t.Fatalf("resolve returned an error, want a silent skip: %v", err)
		}
		if got != nil {
			t.Fatalf("resolve = %v, want nil (denied)", got)
		}
	})

	t.Run("prompt defers to ApproveRepoLocal and memoizes the answer", func(t *testing.T) {
		writeFakeTool(t, binDir, "repolocal-prompt", 0)
		clearLookPathCache("repolocal-prompt")
		calls := 0
		tr := newToolResolver(Options{
			Root:            wsRoot,
			RepoLocalPolicy: RepoLocalPrompt,
			ApproveRepoLocal: func(tool, path string) bool {
				calls++
				return true
			},
		})
		for i := 0; i < 3; i++ {
			got, err := tr.resolve(wsRoot, newTool("repolocal-prompt"))
			if err != nil || got == nil {
				t.Fatalf("resolve[%d] = %v, %v; want approved", i, got, err)
			}
		}
		if calls != 1 {
			t.Fatalf("ApproveRepoLocal called %d times, want exactly 1 (memoized per command)", calls)
		}
	})

	t.Run("prompt denies without blocking when no approver is configured", func(t *testing.T) {
		writeFakeTool(t, binDir, "repolocal-headless", 0)
		clearLookPathCache("repolocal-headless")
		tr := newToolResolver(Options{Root: wsRoot, RepoLocalPolicy: RepoLocalPrompt, ApproveRepoLocal: nil})
		got, err := tr.resolve(wsRoot, newTool("repolocal-headless"))
		if err != nil {
			t.Fatalf("resolve returned an error, want a silent deny: %v", err)
		}
		if got != nil {
			t.Fatalf("resolve = %v, want nil (headless denies without a prompt)", got)
		}
	})

	t.Run("a system-wide tool is never classified as repo-local", func(t *testing.T) {
		sysDir := t.TempDir() // outside wsRoot
		t.Setenv("PATH", sysDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		writeFakeTool(t, sysDir, "system-tool", 0)
		clearLookPathCache("system-tool")
		tr := newToolResolver(Options{Root: wsRoot, RepoLocalPolicy: RepoLocalDeny})
		got, err := tr.resolve(wsRoot, newTool("system-tool"))
		if err != nil || got == nil {
			t.Fatalf("resolve = %v, %v; a system-wide tool must run even under RepoLocalDeny", got, err)
		}
	})
}

func TestFindRootNearestMarker(t *testing.T) {
	ws := t.TempDir()
	outer := filepath.Join(ws, "outer")
	inner := filepath.Join(outer, "inner")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outer, "go.mod"), []byte("module outer\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := os.WriteFile(filepath.Join(inner, "go.mod"), []byte("module inner\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	t.Run("picks the nearest marker, not the workspace root", func(t *testing.T) {
		got := findRoot(inner, ws, []string{"go.mod"})
		if got != inner {
			t.Fatalf("findRoot = %q, want the nested module root %q", got, inner)
		}
	})

	t.Run("walks up past a directory with no marker to find one above", func(t *testing.T) {
		leaf := filepath.Join(outer, "nomarker")
		if err := os.MkdirAll(leaf, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		got := findRoot(leaf, ws, []string{"go.mod"})
		if got != outer {
			t.Fatalf("findRoot = %q, want %q", got, outer)
		}
	})

	t.Run("stops at the workspace boundary and reports no root", func(t *testing.T) {
		noModuleWS := t.TempDir()
		sub := filepath.Join(noModuleWS, "a", "b")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		got := findRoot(sub, noModuleWS, []string{"go.mod"})
		if got != "" {
			t.Fatalf("findRoot = %q, want \"\" (no marker within the workspace)", got)
		}
	})
}

// TestCollectPreservesFileCheckFlags is a regression test for the bug where
// diagnostics.Collect used checks.Argv (built for run_project_checks, whose
// Args end in a replaceable target like "gofmt -l .") to build file-check
// argv. The registry's Tool.Args are pure flags with no trailing target, so
// Argv silently dropped the last flag, and a tool with Args: []string{}
// (like eslint) got an empty argv instead of the file list. Collect must
// append the target paths directly instead.
func TestCollectPreservesFileCheckFlags(t *testing.T) {
	bin := withFakeBin(t)
	capture := writeFakeTool(t, bin, "fake-flagged-linter", 1)
	clearLookPathCache("fake-flagged-linter")
	_ = capture

	wsRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(wsRoot, "a.src"), []byte("a"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wsRoot, "b.src"), []byte("b"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	orig := registry
	registry = []Language{
		{
			ID:         "fakelang",
			Extensions: []string{".src"},
			FileChecks: []Tool{
				{Name: "flagged", Command: "fake-flagged-linter", Args: []string{"--flag1", "--flag2"}, Severity: SeverityWarning},
			},
		},
	}
	t.Cleanup(func() { registry = orig })

	report, err := Collect(context.Background(), Options{
		Root:    wsRoot,
		Paths:   []string{"a.src", "b.src"},
		Timeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(report.Findings) != 1 {
		t.Fatalf("Findings = %v, want exactly 1", report.Findings)
	}
	got := report.Findings[0].Message
	want := "--flag1 --flag2 a.src b.src"
	if got != want {
		t.Fatalf("received argv (via echoed message) = %q, want %q (flags must survive, both files must be appended)", got, want)
	}
}

// TestCollectHandlesEmptyArgsTool is a regression test for tools registered
// with Args: []string{} (eslint's real registry entry): appending paths to a
// clone of an empty slice must still produce the file list, not an empty
// argv.
func TestCollectHandlesEmptyArgsTool(t *testing.T) {
	bin := withFakeBin(t)
	writeFakeTool(t, bin, "fake-noargs-linter", 1)
	clearLookPathCache("fake-noargs-linter")

	wsRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(wsRoot, "c.src2"), []byte("c"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	orig := registry
	registry = []Language{
		{
			ID:         "fakelang2",
			Extensions: []string{".src2"},
			FileChecks: []Tool{
				{Name: "noargs", Command: "fake-noargs-linter", Args: []string{}, Severity: SeverityWarning},
			},
		},
	}
	t.Cleanup(func() { registry = orig })

	report, err := Collect(context.Background(), Options{
		Root:    wsRoot,
		Paths:   []string{"c.src2"},
		Timeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(report.Findings) != 1 {
		t.Fatalf("Findings = %v, want exactly 1", report.Findings)
	}
	if got, want := report.Findings[0].Message, "c.src2"; got != want {
		t.Fatalf("received argv = %q, want %q (the file list must not be dropped)", got, want)
	}
}

func TestCollectReportsMissingTools(t *testing.T) {
	// Deliberately do not put anything on PATH under this name.
	clearLookPathCache("definitely-not-a-real-binary-xyz")

	wsRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(wsRoot, "d.src3"), []byte("d"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	orig := registry
	registry = []Language{
		{
			ID:         "fakelang3",
			Extensions: []string{".src3"},
			FileChecks: []Tool{
				{Name: "missing", Command: "definitely-not-a-real-binary-xyz", Args: []string{}, Severity: SeverityWarning, InstallHint: "install it"},
			},
		},
	}
	t.Cleanup(func() { registry = orig })

	report, err := Collect(context.Background(), Options{
		Root:    wsRoot,
		Paths:   []string{"d.src3"},
		Timeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(report.Findings) != 0 {
		t.Fatalf("Findings = %v, want none", report.Findings)
	}
	if len(report.MissingTools) != 1 || report.MissingTools[0].Name != "definitely-not-a-real-binary-xyz" {
		t.Fatalf("MissingTools = %v, want one entry for the missing binary", report.MissingTools)
	}
}

// TestCollectEmptyPathsIsANoOp guards the early-return fast path.
func TestCollectEmptyPathsIsANoOp(t *testing.T) {
	report, err := Collect(context.Background(), Options{Root: t.TempDir(), Timeout: time.Second})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(report.Findings) != 0 || len(report.MissingTools) != 0 {
		t.Fatalf("Collect with no paths = %+v, want an empty report", report)
	}
}

func TestRegistryInstallHintsNonEmpty(t *testing.T) {
	for _, lang := range Registry() {
		for _, fc := range lang.FileChecks {
			if fc.InstallHint == "" {
				t.Errorf("Language %q FileCheck %q (command %q) has empty InstallHint", lang.ID, fc.Name, fc.Command)
			}
			if fc.Fallback != nil && fc.Fallback.InstallHint == "" {
				t.Errorf("Language %q FileCheck %q Fallback %q has empty InstallHint", lang.ID, fc.Name, fc.Fallback.Name)
			}
		}
		for _, mc := range lang.ModuleChecks {
			if mc.InstallHint == "" {
				t.Errorf("Language %q ModuleCheck %q (command %q) has empty InstallHint", lang.ID, mc.Name, mc.Command)
			}
			if mc.Fallback != nil && mc.Fallback.InstallHint == "" {
				t.Errorf("Language %q ModuleCheck %q Fallback %q has empty InstallHint", lang.ID, mc.Name, mc.Fallback.Name)
			}
		}
		if lang.Server != nil && lang.Server.InstallHint == "" {
			t.Errorf("Language %q ServerSpec (command %q) has empty InstallHint", lang.ID, lang.Server.Command)
		}
	}
}

func TestHasMypyConfig(t *testing.T) {
	t.Run("empty directory returns false", func(t *testing.T) {
		dir := t.TempDir()
		if hasMypyConfig(dir) {
			t.Error("expected false for empty directory")
		}
	})

	t.Run("ruff-only pyproject.toml returns false", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "pyproject.toml"), []byte("[tool.ruff]\nline-length = 88\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if hasMypyConfig(dir) {
			t.Error("expected false for ruff-only pyproject.toml")
		}
	})

	t.Run("pyproject.toml with tool.mypy returns true", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "pyproject.toml"), []byte("[tool.mypy]\nstrict = true\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if !hasMypyConfig(dir) {
			t.Error("expected true for pyproject.toml with [tool.mypy]")
		}
	})

	t.Run("mypy.ini returns true", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "mypy.ini"), []byte("[mypy]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if !hasMypyConfig(dir) {
			t.Error("expected true for mypy.ini")
		}
	})

	t.Run(".mypy.ini returns true", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ".mypy.ini"), []byte("[mypy]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if !hasMypyConfig(dir) {
			t.Error("expected true for .mypy.ini")
		}
	})

	t.Run("setup.cfg with mypy section returns true", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "setup.cfg"), []byte("[mypy]\nignore_missing_imports = True\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if !hasMypyConfig(dir) {
			t.Error("expected true for setup.cfg with [mypy]")
		}
	})

	t.Run("setup.cfg without mypy section returns false", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "setup.cfg"), []byte("[metadata]\nname = foo\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if hasMypyConfig(dir) {
			t.Error("expected false for setup.cfg without [mypy]")
		}
	})
}

func TestMypyPreconditionInCollect(t *testing.T) {
	// Isolate PATH so neither ruff nor mypy are found.
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	clearLookPathCache("ruff", "mypy", "python3")

	t.Run("ruff-only pyproject does not report missing mypy", func(t *testing.T) {
		wsRoot := t.TempDir()
		if err := os.WriteFile(filepath.Join(wsRoot, "pyproject.toml"), []byte("[tool.ruff]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(wsRoot, "main.py"), []byte("x = 1\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		report, err := Collect(context.Background(), Options{
			Root:    wsRoot,
			Paths:   []string{"main.py"},
			Timeout: 5 * time.Second,
		})
		if err != nil {
			t.Fatalf("Collect: %v", err)
		}

		for _, mt := range report.MissingTools {
			if mt.Name == "mypy" {
				t.Fatalf("unexpected missing mypy report on ruff-only project: %+v", mt)
			}
		}
	})

	t.Run("pyproject with mypy config reports missing mypy with hint", func(t *testing.T) {
		wsRoot := t.TempDir()
		if err := os.WriteFile(filepath.Join(wsRoot, "pyproject.toml"), []byte("[tool.mypy]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(wsRoot, "main.py"), []byte("x = 1\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		report, err := Collect(context.Background(), Options{
			Root:    wsRoot,
			Paths:   []string{"main.py"},
			Timeout: 5 * time.Second,
		})
		if err != nil {
			t.Fatalf("Collect: %v", err)
		}

		found := false
		for _, mt := range report.MissingTools {
			if mt.Name == "mypy" {
				found = true
				if mt.InstallHint != "pip install mypy" {
					t.Errorf("missing mypy hint = %q, want %q", mt.InstallHint, "pip install mypy")
				}
			}
		}
		if !found {
			t.Errorf("expected missing mypy in report.MissingTools: %+v", report.MissingTools)
		}
	})
}

// Sanity: this test package must not leak goroutines/processes across the
// fake-tool subtests (each is a synchronous exec.Command, not backgrounded).
func TestMain_NoGoroutineLeakSanity(t *testing.T) {
	before := runtime.NumGoroutine()
	_, _ = Collect(context.Background(), Options{})
	after := runtime.NumGoroutine()
	if after > before+2 {
		t.Fatalf("goroutine count grew from %d to %d after a no-op Collect", before, after)
	}
}

// TestCollectAcceptsAbsolutePaths is a regression test for the bug where
// passing an absolute file path caused filepath.Join(opts.Root, p) to create
// a doubled bogus path (e.g. /wsRoot/wsRoot/file.py), which then failed with
// a chdir error when running external check commands.
func TestCollectAcceptsAbsolutePaths(t *testing.T) {
	bin := withFakeBin(t)
	writeFakeTool(t, bin, "fake-abs-linter", 1)
	clearLookPathCache("fake-abs-linter")

	wsRoot := t.TempDir()
	absPath := filepath.Join(wsRoot, "a.src")
	if err := os.WriteFile(absPath, []byte("a"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	orig := registry
	registry = []Language{
		{
			ID:         "fakelang",
			Extensions: []string{".src"},
			FileChecks: []Tool{
				{Name: "flagged", Command: "fake-abs-linter", Args: []string{"--check"}, Severity: SeverityWarning},
			},
		},
	}
	t.Cleanup(func() { registry = orig })

	report, err := Collect(context.Background(), Options{
		Root:    wsRoot,
		Paths:   []string{absPath},
		Timeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(report.Findings) != 1 {
		t.Fatalf("Findings = %v, want exactly 1", report.Findings)
	}
	got := report.Findings[0].Message
	want := "--check a.src"
	if got != want {
		t.Fatalf("received argv = %q, want %q", got, want)
	}
}

// TestCollectSkipsMissingFiles asserts that files that do not exist are skipped
// before invoking checks, avoiding spurious chdir errors or bogus linter executions.
func TestCollectSkipsMissingFiles(t *testing.T) {
	bin := withFakeBin(t)
	writeFakeTool(t, bin, "fake-missing-linter", 1)
	clearLookPathCache("fake-missing-linter")

	wsRoot := t.TempDir()
	orig := registry
	registry = []Language{
		{
			ID:         "fakelang",
			Extensions: []string{".src"},
			FileChecks: []Tool{
				{Name: "flagged", Command: "fake-missing-linter", Args: []string{"--check"}, Severity: SeverityWarning},
			},
		},
	}
	t.Cleanup(func() { registry = orig })

	report, err := Collect(context.Background(), Options{
		Root:    wsRoot,
		Paths:   []string{"nonexistent.src", filepath.Join(wsRoot, "also_missing.src")},
		Timeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(report.Findings) != 0 {
		t.Fatalf("Findings = %v, want 0 for missing files", report.Findings)
	}
}

// TestFindRootStopsOutsideWorkspace verifies that findRoot does not walk up to the
// filesystem root when startDir is outside wsRoot.
func TestFindRootStopsOutsideWorkspace(t *testing.T) {
	wsRoot := t.TempDir()
	outsideRoot := t.TempDir()
	nestedOutside := filepath.Join(outsideRoot, "nested", "dir")
	if err := os.MkdirAll(nestedOutside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideRoot, "pyproject.toml"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}

	// When startDir is outside wsRoot and wsRoot != "", findRoot must return "" immediately.
	got := findRoot(nestedOutside, wsRoot, []string{"pyproject.toml"})
	if got != "" {
		t.Fatalf("findRoot outside wsRoot = %q, want empty string", got)
	}

	// Inside wsRoot, it should find the marker.
	if err := os.WriteFile(filepath.Join(wsRoot, "pyproject.toml"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	nestedInside := filepath.Join(wsRoot, "nested", "dir")
	if err := os.MkdirAll(nestedInside, 0o755); err != nil {
		t.Fatal(err)
	}
	got = findRoot(nestedInside, wsRoot, []string{"pyproject.toml"})
	if got != wsRoot {
		t.Fatalf("findRoot inside wsRoot = %q, want %q", got, wsRoot)
	}
}

func TestCollectUsesOptionsEnvPATH(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "pyproject.toml"), []byte("[project]\nname = \"demo\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pyFile := filepath.Join(ws, "app.py")
	if err := os.WriteFile(pyFile, []byte("x = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	isolatedBin := t.TempDir()
	script := "#!/bin/sh\nif [ \"$DIAG_ENV_MARKER\" != \"expected\" ]; then\n  echo \"app.py:1:1: missing env marker\"\n  exit 1\nfi\necho \"app.py:1:1: custom ruff triggered\"\nexit 1\n"
	if err := os.WriteFile(filepath.Join(isolatedBin, "ruff"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	// Process PATH is pointed at an empty directory; only Options.Env carries isolatedBin.
	t.Setenv("PATH", t.TempDir())

	rep, err := Collect(context.Background(), Options{
		Root:            ws,
		Paths:           []string{"app.py"},
		Timeout:         10 * time.Second,
		RepoLocalPolicy: RepoLocalAllow,
		Env:             []string{"PATH=" + isolatedBin + ":/bin:/usr/bin", "DIAG_ENV_MARKER=expected"},
	})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	found := false
	for _, f := range rep.Findings {
		if strings.Contains(f.Message, "custom ruff triggered") {
			found = true
		}
		if strings.Contains(f.Message, "missing env marker") {
			t.Fatalf("check child did not inherit Options.Env: %+v", f)
		}
	}
	if !found {
		t.Fatalf("expected custom ruff finding from Options.Env PATH, got findings=%+v missing=%+v", rep.Findings, rep.MissingTools)
	}
}

type slowStallingDiagnoser struct{}

func (slowStallingDiagnoser) Diagnostics(ctx context.Context, _ string, _ []string) ([]Finding, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestPythonServerSpecAndLSPBudgetIsolation(t *testing.T) {
	lang := FindLanguage("tool.py")
	if lang == nil || lang.Server == nil {
		t.Fatal("expected python language ServerSpec")
	}
	if lang.Server.Command != "pyright-langserver" || len(lang.Server.Args) != 1 || lang.Server.Args[0] != "--stdio" {
		t.Fatalf("python ServerSpec = %+v, want pyright-langserver --stdio", lang.Server)
	}

	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "pyproject.toml"), []byte("[project]\nname = \"demo\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "app.py"), []byte("x = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "ruff"), []byte("#!/bin/sh\nif [ \"$1\" = \"check\" ]; then\n  echo \"app.py:1:1: F401 unused\"\n  exit 1\nfi\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Even when the LSP server hangs until its sub-budget expires, ruff must
	// still get remaining budget and run instead of failing with deadline exceeded.
	rep, err := Collect(context.Background(), Options{
		Root:            ws,
		Paths:           []string{"app.py"},
		Timeout:         3 * time.Second,
		LSP:             slowStallingDiagnoser{},
		RepoLocalPolicy: RepoLocalAllow,
		Env:             []string{"PATH=" + binDir + ":/bin:/usr/bin"},
	})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(rep.ExecutionErrors) != 0 {
		t.Fatalf("unexpected ExecutionErrors: %v", rep.ExecutionErrors)
	}
	if len(rep.Findings) != 1 || !strings.Contains(rep.Findings[0].Message, "F401") {
		t.Fatalf("expected ruff F401 finding after LSP sub-budget timeout, got %+v", rep.Findings)
	}
}

func TestCollectClassifiesCheckTimeoutsAsExecutionErrors(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "pyproject.toml"), []byte("[project]\nname = \"demo\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "app.py"), []byte("x = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "ruff"), []byte("#!/bin/sh\nsleep 5\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	rep, err := Collect(context.Background(), Options{
		Root:            ws,
		Paths:           []string{"app.py"},
		Timeout:         150 * time.Millisecond,
		RepoLocalPolicy: RepoLocalAllow,
		Env:             []string{"PATH=" + binDir + ":/bin:/usr/bin"},
	})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(rep.Findings) != 0 {
		t.Fatalf("timed-out check must not appear in model Findings, got %+v", rep.Findings)
	}
	if len(rep.ExecutionErrors) == 0 {
		t.Fatalf("expected ExecutionErrors to record timed-out check")
	}
}

type funcDiagnoser func(ctx context.Context, root string, absPaths []string) ([]Finding, error)

func (f funcDiagnoser) Diagnostics(ctx context.Context, root string, absPaths []string) ([]Finding, error) {
	return f(ctx, root, absPaths)
}

func TestCollectSkipCrossFileSkipsLSPMypyAndModuleChecks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses #!/bin/sh check scripts")
	}
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "pyproject.toml"), []byte("[tool.mypy]\nstrict = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "server.py"), []byte("import finance\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "ruff"), []byte("#!/bin/sh\nif [ \"$1\" = \"check\" ]; then\n  echo \"server.py:1:1: F401 unused\"\n  exit 1\nfi\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "mypy"), []byte("#!/bin/sh\necho \"server.py:1: error: Cannot find implementation or library stub for module named finance\"\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	lspCalled := false
	fakeLSP := funcDiagnoser(func(ctx context.Context, root string, absPaths []string) ([]Finding, error) {
		lspCalled = true
		return []Finding{{Tool: "Pyright", Severity: SeverityError, Message: "server.py:1 finance is unknown import symbol"}}, nil
	})

	rep, err := Collect(context.Background(), Options{
		Root:            ws,
		Paths:           []string{"server.py"},
		ModuleWide:      true,
		SkipCrossFile:   true,
		Timeout:         5 * time.Second,
		LSP:             fakeLSP,
		RepoLocalPolicy: RepoLocalAllow,
		Env:             []string{"PATH=" + binDir + ":/bin:/usr/bin"},
	})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if lspCalled {
		t.Fatal("SkipCrossFile=true must not invoke LSP diagnoser")
	}
	for _, f := range rep.Findings {
		if f.Tool == "mypy" || f.Tool == "Pyright" {
			t.Fatalf("SkipCrossFile=true leaked cross-file finding: %+v", f)
		}
	}
	if len(rep.Findings) != 1 || rep.Findings[0].Tool != "ruff" {
		t.Fatalf("expected single-file ruff check to run under SkipCrossFile=true, got %+v", rep.Findings)
	}

	// Go project with ModuleChecks (go vet / go build): SkipCrossFile=true must
	// skip ModuleChecks even when ModuleWide=true and LSP=nil.
	goWS := t.TempDir()
	if err := os.WriteFile(filepath.Join(goWS, "go.mod"), []byte("module demo\n\ngo 1.27\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(goWS, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	goBin := t.TempDir()
	if err := os.WriteFile(filepath.Join(goBin, "go"), []byte("#!/bin/sh\necho \"module check should not run\"\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(goBin, "gofmt"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	goRep, err := Collect(context.Background(), Options{
		Root:            goWS,
		Paths:           []string{"main.go"},
		ModuleWide:      true,
		SkipCrossFile:   true,
		Timeout:         5 * time.Second,
		RepoLocalPolicy: RepoLocalAllow,
		Env:             []string{"PATH=" + goBin + ":/bin:/usr/bin"},
	})
	if err != nil {
		t.Fatalf("Collect(go): %v", err)
	}
	if len(goRep.Findings) != 0 {
		t.Fatalf("SkipCrossFile=true leaked Go ModuleChecks findings: %+v", goRep.Findings)
	}
}
