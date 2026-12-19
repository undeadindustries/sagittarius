package session_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
)

func BenchmarkLoadSession(b *testing.B) {
	dir := b.TempDir()
	rec := session.NewRecorder(dir, "bench-load-session", session.ProjectHash(dir), "main")
	payload := strings.Repeat("The quick brown fox jumps over the lazy dog. ", 8)
	for i := range 100 {
		rec.RecordUserMessage(fmt.Sprintf("turn %d: %s", i, payload))
		rec.RecordModelMessage(fmt.Sprintf("reply %d: %s", i, payload), []provider.ToolCall{{
			ID:   fmt.Sprintf("call-%d", i),
			Name: "read_file",
			Args: map[string]any{"path": fmt.Sprintf("internal/pkg/file_%d.go", i)},
		}})
		rec.RecordFunctionResponses([]provider.FunctionResponse{{
			CallID:   fmt.Sprintf("call-%d", i),
			Name:     "read_file",
			Response: map[string]any{"output": payload},
		}})
	}
	path := rec.FilePath()

	b.ReportAllocs()
	for b.Loop() {
		conv, err := session.LoadSession(path)
		if err != nil {
			b.Fatal(err)
		}
		if len(conv.Messages) != 300 {
			b.Fatalf("len(Messages) = %d, want 300", len(conv.Messages))
		}
	}
}
