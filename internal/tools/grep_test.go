package tools

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// TestGrepPatternStartingWithDash is the AD-094/benchmark failure: a pattern
// starting with "-" (a diff header, a negative look-around) used to die with
// "rg: unrecognized flag" because the pattern was appended without "--".
func TestGrepPatternStartingWithDash(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("ripgrep not installed")
	}

	root := t.TempDir()
	content := "alpha\n-beta\n--gamma\n"
	if err := os.WriteFile(filepath.Join(root, "f.txt"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	ws, err := NewWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	tool := NewBuiltinRegistry(ws)
	g, ok := tool.Lookup(GrepToolName)
	if !ok {
		t.Fatal("grep_search not registered")
	}

	for _, pattern := range []string{"-beta", "--gamma", "^-"} {
		result, err := g.Execute(context.Background(), map[string]any{
			ParamPattern:       pattern,
			ParamDirPath:       ".",
			GrepParamNamesOnly: false,
		})
		if err != nil {
			t.Fatalf("pattern %q: %v", pattern, err)
		}
		matches, _ := result["matches"].(string)
		if strings.Contains(matches, "unrecognized flag") {
			t.Errorf("pattern %q hit the flag-parsing bug: %q", pattern, matches)
		}
		if pattern == "-beta" && !strings.Contains(matches, "-beta") {
			t.Errorf("pattern %q found no match in %q", pattern, matches)
		}
	}
}

func TestLineCapWriter(t *testing.T) {
	t.Parallel()

	var cancels atomic.Int32
	w := &lineCapWriter{
		max: 3,
		cancel: func() {
			cancels.Add(1)
		},
	}

	// Partial line followed by multi-line chunk crossing the cap.
	n, err := w.Write([]byte("a:1:hel"))
	if err != nil || n != 7 || w.Capped() {
		t.Fatalf("first write: n=%d err=%v capped=%v", n, err, w.Capped())
	}
	chunk := []byte("lo\nb:2:two\nc:3:three\nd:4:four\ne:5:five\n")
	n, err = w.Write(chunk)
	if err != nil || n != len(chunk) {
		t.Fatalf("second write: n=%d err=%v", n, err)
	}
	if !w.Capped() {
		t.Fatal("expected writer to be capped after 3 newlines")
	}
	if cancels.Load() != 1 {
		t.Fatalf("cancel calls = %d, want 1", cancels.Load())
	}

	// Subsequent writes must be discarded cleanly without re-invoking cancel.
	extra := []byte("f:6:six\n")
	n, err = w.Write(extra)
	if err != nil || n != len(extra) {
		t.Fatalf("third write: n=%d err=%v", n, err)
	}
	if cancels.Load() != 1 {
		t.Fatalf("cancel calls after extra write = %d, want 1", cancels.Load())
	}
	want := "a:1:hello\nb:2:two\nc:3:three\n"
	if got := w.String(); got != want {
		t.Fatalf("buffered = %q, want %q", got, want)
	}
}

func TestGrepTotalMaxMatchesCleanTruncation(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("ripgrep not installed")
	}

	root := t.TempDir()
	// Write enough files and matching lines so rg continues streaming past the
	// cap and is terminated cleanly via runCtx cancellation.
	var body strings.Builder
	for i := range 200 {
		fmt.Fprintf(&body, "needle line %d\n", i)
	}
	for f := range 25 {
		p := filepath.Join(root, fmt.Sprintf("f%02d.txt", f))
		if err := os.WriteFile(p, []byte(body.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	ws, err := NewWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	g := newGrepTool(ws, "")
	res, err := g.Execute(context.Background(), map[string]any{
		ParamPattern:             "needle",
		GrepParamTotalMaxMatches: 5,
	})
	if err != nil {
		t.Fatalf("Execute capped grep returned error: %v", err)
	}
	matches, _ := res["matches"].(string)
	lines := strings.Split(strings.TrimSpace(matches), "\n")
	if len(lines) != 5 {
		t.Fatalf("got %d lines, want 5: %q", len(lines), matches)
	}
}

func TestGrepAllowsSpillFileAndRejectsArbitraryOutsideFile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	spillDir := t.TempDir()
	outsideDir := t.TempDir()

	spillPath := filepath.Join(spillDir, spillFilePrefix+"abc123"+spillFileSuffix)
	if err := os.WriteFile(spillPath, []byte("first line\nneedle-in-spill\nlast line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outsidePath := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsidePath, []byte("needle-outside\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ws, err := NewWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	g := newGrepTool(ws, spillDir)
	if _, err := g.Execute(context.Background(), map[string]any{
		ParamPattern: "needle-outside",
		ParamDirPath: outsidePath,
	}); err == nil {
		t.Fatal("expected grep on arbitrary outside file to be rejected")
	}

	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("ripgrep not installed")
	}

	res, err := g.Execute(context.Background(), map[string]any{
		ParamPattern: "needle-in-spill",
		ParamDirPath: spillPath,
	})
	if err != nil {
		t.Fatalf("grep on spill file failed: %v", err)
	}
	matches, _ := res["matches"].(string)
	if !strings.Contains(matches, "needle-in-spill") {
		t.Fatalf("expected spill match, got %q", matches)
	}
}
