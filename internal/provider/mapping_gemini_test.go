package provider

import (
	"bytes"
	"testing"
)

// TestThoughtSignatureRoundTrip verifies a model functionCall part keeps its
// Gemini thought signature through the provider->genai->provider conversion.
func TestThoughtSignatureRoundTrip(t *testing.T) {
	t.Parallel()

	sig := []byte("sig-abc-123")
	in := []Part{{
		FunctionCall:     &ToolCall{Name: "list_directory", Args: map[string]any{"path": "."}},
		ThoughtSignature: sig,
	}}

	genaiParts := partsToGenai(in)
	if len(genaiParts) != 1 {
		t.Fatalf("partsToGenai len = %d, want 1", len(genaiParts))
	}
	if !bytes.Equal(genaiParts[0].ThoughtSignature, sig) {
		t.Fatalf("genai part signature = %q, want %q", genaiParts[0].ThoughtSignature, sig)
	}

	back := GenaiPartsToParts(genaiParts)
	if len(back) != 1 || back[0].FunctionCall == nil {
		t.Fatalf("round-trip parts = %#v", back)
	}
	if !bytes.Equal(back[0].ThoughtSignature, sig) {
		t.Fatalf("round-trip signature = %q, want %q", back[0].ThoughtSignature, sig)
	}
}

func TestGeminiWireDropsInternalCallID(t *testing.T) {
	t.Parallel()

	args := map[string]any{"path": "a", InternalCallIDArg: "call_9"}
	parts := partsToGenai([]Part{{
		FunctionCall: &ToolCall{ID: "call_9", Name: "list_directory", Args: args},
	}})
	if len(parts) != 1 || parts[0].FunctionCall == nil {
		t.Fatalf("parts = %#v", parts)
	}
	if _, ok := parts[0].FunctionCall.Args[InternalCallIDArg]; ok {
		t.Fatalf("wire args = %#v, want %s omitted", parts[0].FunctionCall.Args, InternalCallIDArg)
	}
	if parts[0].FunctionCall.Args["path"] != "a" {
		t.Fatalf("path = %#v, want a", parts[0].FunctionCall.Args["path"])
	}
	if args[InternalCallIDArg] != "call_9" {
		t.Fatalf("history args mutated: %#v", args)
	}
}

// TestThoughtSignatureParallelCalls verifies that for parallel function calls
// only the first part carries a signature (Gemini's contract) and both calls
// survive the conversion.
func TestThoughtSignatureParallelCalls(t *testing.T) {
	t.Parallel()

	sig := []byte("first-call-sig")
	in := []Part{
		{
			FunctionCall:     &ToolCall{Name: "list_directory", Args: map[string]any{"path": "a"}},
			ThoughtSignature: sig,
		},
		{
			FunctionCall: &ToolCall{Name: "list_directory", Args: map[string]any{"path": "b"}},
		},
	}

	back := GenaiPartsToParts(partsToGenai(in))
	if len(back) != 2 {
		t.Fatalf("parts len = %d, want 2", len(back))
	}
	if !bytes.Equal(back[0].ThoughtSignature, sig) {
		t.Errorf("first signature = %q, want %q", back[0].ThoughtSignature, sig)
	}
	if len(back[1].ThoughtSignature) != 0 {
		t.Errorf("second signature = %q, want empty", back[1].ThoughtSignature)
	}
	if back[0].FunctionCall.Args["path"] != "a" || back[1].FunctionCall.Args["path"] != "b" {
		t.Errorf("call args not preserved: %#v / %#v", back[0].FunctionCall, back[1].FunctionCall)
	}
}

// TestThoughtSignatureMultiStepHistory verifies a multi-step tool-calling
// history (user -> model+FC+sig -> user+FR -> model+FC+sig) serializes to
// genai contents without dropping either signature.
func TestThoughtSignatureMultiStepHistory(t *testing.T) {
	t.Parallel()

	sig1 := []byte("step1-sig")
	sig2 := []byte("step2-sig")
	history := []Message{
		{Role: RoleUser, Parts: []Part{{Text: "list both dirs"}}},
		{Role: RoleModel, Parts: []Part{{
			FunctionCall:     &ToolCall{Name: "list_directory", Args: map[string]any{"path": "a"}},
			ThoughtSignature: sig1,
		}}},
		{Role: RoleUser, Parts: []Part{{FunctionResponse: &FunctionResponse{
			Name:     "list_directory",
			Response: map[string]any{"entries": []any{"x"}},
		}}}},
		{Role: RoleModel, Parts: []Part{{
			FunctionCall:     &ToolCall{Name: "list_directory", Args: map[string]any{"path": "b"}},
			ThoughtSignature: sig2,
		}}},
	}

	contents := MessagesToGenaiContents(history)
	if len(contents) != 4 {
		t.Fatalf("contents len = %d, want 4", len(contents))
	}
	if got := contents[1].Parts[0].ThoughtSignature; !bytes.Equal(got, sig1) {
		t.Errorf("step1 signature = %q, want %q", got, sig1)
	}
	if got := contents[3].Parts[0].ThoughtSignature; !bytes.Equal(got, sig2) {
		t.Errorf("step2 signature = %q, want %q", got, sig2)
	}
}

func TestClampMaxOutputTokens(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		window    int
		estInput  int
		requested int
		want      int
	}{
		{name: "unknown window unchanged", window: 0, estInput: 5000, requested: 8192, want: 8192},
		{name: "fits comfortably", window: 200000, estInput: 10000, requested: 32000, want: 32000},
		{name: "large window applies 15% input margin", window: 200000, estInput: 150000, requested: 40000, want: 27500},
		{name: "tight room (<32k) relaxes to 4096 margin", window: 32768, estInput: 20000, requested: 16000, want: 8672},
		{name: "never drops below MinAnswerOutputTokens when room permits", window: 32768, estInput: 30000, requested: 8192, want: MinAnswerOutputTokens},
		{name: "over budget returns MinAnswerOutputTokens floor", window: 32768, estInput: 35000, requested: 8192, want: MinAnswerOutputTokens},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := ClampMaxOutputTokens(tc.window, tc.estInput, tc.requested); got != tc.want {
				t.Fatalf("ClampMaxOutputTokens(%d, %d, %d) = %d, want %d", tc.window, tc.estInput, tc.requested, got, tc.want)
			}
		})
	}
}
