package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type countingRangeHost struct {
	LocalHost
	calls int
}

func (c *countingRangeHost) ReadFileRange(path string, offset int64, length int) ([]byte, error) {
	c.calls++
	return c.LocalHost.ReadFileRange(path, offset, length)
}

func TestReadFileStreaming(t *testing.T) {
	t.Parallel()

	t.Run("reads only requested line window on large file", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		p := filepath.Join(dir, "big.txt")
		var b strings.Builder
		for i := 1; i <= 15000; i++ {
			b.WriteString("line ")
			b.WriteString(strings.Repeat("x", 30))
			b.WriteByte('\n')
		}
		if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}

		host := &countingRangeHost{}
		ws, err := NewWorkspace(dir, host)
		if err != nil {
			t.Fatal(err)
		}
		rt := newReadFileTool(ws, "")
		res, err := rt.Execute(context.Background(), map[string]any{
			ParamFilePath:          "big.txt",
			ReadFileParamStartLine: 5,
			ReadFileParamEndLine:   7,
		})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if host.calls != 1 {
			t.Fatalf("ReadFileRange calls = %d, want 1 (should stop after line 7)", host.calls)
		}
		content, _ := res["content"].(string)
		lines := strings.Split(content, "\n")
		if len(lines) != 3 {
			t.Fatalf("got %d lines, want 3: %q", len(lines), content)
		}
	})

	t.Run("clips oversized single line without OOM", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		p := filepath.Join(dir, "wide.txt")
		if err := os.WriteFile(p, []byte(strings.Repeat("a", maxReadLineBytes+10000)+"\nsecond\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		ws, err := NewWorkspace(dir)
		if err != nil {
			t.Fatal(err)
		}
		rt := newReadFileTool(ws, "")
		res, err := rt.Execute(context.Background(), map[string]any{
			ParamFilePath:          "wide.txt",
			ReadFileParamStartLine: 1,
			ReadFileParamEndLine:   2,
		})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		content, _ := res["content"].(string)
		if !strings.Contains(content, "[line truncated]") || !strings.HasSuffix(content, "\nsecond") {
			t.Fatalf("unexpected clipped content len=%d suffix=%q", len(content), content[max(0, len(content)-40):])
		}
	})
}
