package contextmgmt

import (
	"fmt"
	"strings"
	"testing"
)

func BenchmarkEstimateTokensToolParts(b *testing.B) {
	parts := make([]Part, 0, 100)
	payload := strings.Repeat("func example(a, b int) bool { return a < b && b > 0 }\n", 20)
	for i := range 50 {
		parts = append(parts,
			Part{FunctionCall: &ToolCall{
				ID:   fmt.Sprintf("call_%d", i),
				Name: "write_file",
				Args: map[string]any{"file_path": fmt.Sprintf("pkg/f%d.go", i), "content": payload},
			}},
			Part{FunctionResponse: &FunctionResponse{
				CallID:   fmt.Sprintf("call_%d", i),
				Name:     "write_file",
				Response: map[string]any{"output": "ok", "bytes": len(payload)},
			}},
		)
	}

	b.ReportAllocs()
	for b.Loop() {
		if n := EstimateTokens(parts); n <= 0 {
			b.Fatalf("EstimateTokens = %d, want > 0", n)
		}
	}
}

func BenchmarkTruncateHistoryToFit(b *testing.B) {
	body := strings.Repeat("history content line with code and prose ", 20)
	history := make([]Message, 0, 202)
	history = append(history, msg("user", "summary"), msg("model", "ack"))
	for i := range 100 {
		history = append(history,
			msg("user", fmt.Sprintf("turn %d: %s", i, body)),
			msg("model", fmt.Sprintf("reply %d: %s", i, body)),
		)
	}

	b.ReportAllocs()
	for b.Loop() {
		res := TruncateHistoryToFit(history, 2_000, EstimateTokens)
		if res.DroppedCount == 0 || res.NewTokenCount > 2_000 {
			b.Fatalf("unexpected truncation result: dropped=%d tokens=%d", res.DroppedCount, res.NewTokenCount)
		}
	}
}
