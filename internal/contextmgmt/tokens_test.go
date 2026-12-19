package contextmgmt

import (
	"testing"

	"github.com/undeadindustries/sagittarius/internal/provider"
)

// TestJSONLenDoesNotEscapeHTML verifies that jsonLen counts '<', '>', and '&'
// as single UTF-8 bytes (matching JS JSON.stringify and serialize.go's
// SetEscapeHTML(false)) rather than 6-byte \u003c sequences.
func TestJSONLenDoesNotEscapeHTML(t *testing.T) {
	t.Parallel()

	payload := map[string]any{"cmd": "a && b > c <d>"}
	const wantRawLen = len(`{"cmd":"a && b > c <d>"}`) // 24 bytes, not 49
	if got := int(jsonLen(payload)); got != wantRawLen {
		t.Fatalf("jsonLen(%v) = %d, want %d (unescaped HTML chars)", payload, got, wantRawLen)
	}

	fr := Part{FunctionResponse: &FunctionResponse{
		Name:     "shell",
		Response: payload,
	}}
	// len("shell")/4 + 24/4 = 1.25 + 6.0 = 7.25 -> floor = 7
	if got := EstimateTokens([]Part{fr}); got != 7 {
		t.Fatalf("EstimateTokens(FunctionResponse with HTML chars) = %d, want 7", got)
	}

	decl := provider.ToolDeclaration{
		Name:        "run_shell",
		Description: "Run <cmd> & redirect > out",
	}
	if got := EstimateRequestOverhead("", []provider.ToolDeclaration{decl}); got <= 0 || got > 30 {
		t.Fatalf("EstimateRequestOverhead = %d, want compact non-HTML-escaped count in (0, 30]", got)
	}
}
