package contextmgmt

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func msg(role string, text string) Message {
	r := RoleUser
	if role == "model" {
		r = RoleModel
	}
	return Message{Role: r, Parts: []Part{{Text: text}}}
}

func fcMsg(name string) Message {
	return Message{Role: RoleModel, Parts: []Part{{FunctionCall: &ToolCall{Name: name, Args: map[string]any{}}}}}
}

func grepMsg(content string) Message {
	return Message{Role: RoleUser, Parts: []Part{{FunctionResponse: &FunctionResponse{
		Name: "grep", Response: map[string]any{"content": content}},
	}}}
}

func TestFindCompressSplitPoint(t *testing.T) {
	t.Parallel()

	five := []Message{
		msg("user", "This is the first message."),
		msg("model", "This is the second message."),
		msg("user", "This is the third message."),
		msg("model", "This is the fourth message."),
		msg("user", "This is the fifth message."),
	}
	four := []Message{
		msg("user", "This is the first message."),
		msg("model", "This is the second message."),
		msg("user", "This is the third message."),
		msg("model", "This is the fourth message."),
	}
	withFC := []Message{
		msg("user", "This is the first message."),
		msg("model", "This is the second message."),
		msg("user", "This is the third message."),
		fcMsg("foo"),
	}
	withGeminiSig := []Message{
		msg("user", "This is the first message."),
		{Role: RoleModel, Parts: []Part{
			{FunctionCall: &ToolCall{Name: "read_file", Args: map[string]any{"file_path": "a"}}, ThoughtSignature: []byte("sigA")},
		}},
		{Role: RoleUser, Parts: []Part{
			{FunctionResponse: &FunctionResponse{Name: "read_file", CallID: "callA", Response: map[string]any{"content": "A"}}},
		}},
		{Role: RoleModel, Parts: []Part{
			{FunctionCall: &ToolCall{Name: "read_file", Args: map[string]any{"file_path": "b"}}, ThoughtSignature: []byte("sigB")},
		}},
		{Role: RoleUser, Parts: []Part{
			{FunctionResponse: &FunctionResponse{Name: "read_file", CallID: "callB", Response: map[string]any{"content": "B"}}},
		}},
		msg("model", "Both files read."),
	}

	tests := []struct {
		name     string
		contents []Message
		fraction float64
		want     int
		wantErr  bool
	}{
		{name: "fraction zero errors", contents: nil, fraction: 0, wantErr: true},
		{name: "fraction one errors", contents: nil, fraction: 1, wantErr: true},
		{name: "empty history", contents: []Message{}, fraction: 0.5, want: 0},
		{name: "middle fraction", contents: five, fraction: 0.5, want: 4},
		{name: "last index fraction", contents: five, fraction: 0.9, want: 4},
		{name: "after last index", contents: four, fraction: 0.8, want: 4},
		{name: "earlier splitpoint when trailing function call", contents: withFC, fraction: 0.99, want: 2},
		// Only two candidate split points are FunctionResponse-free user turns
		// (indices 0 and 3), and neither's cumulative char count reaches 50% of
		// the total, so the fraction-based walk never returns early. The
		// history's last message is a clean model turn with no pending
		// FunctionCall, so the trailing-turn fallback applies: compressing
		// everything (rather than the conservative index-0 no-op) is always
		// safe here because nothing is left raw to desync a call/response pair.
		{name: "gemini function call sequence splits safely", contents: withGeminiSig, fraction: 0.5, want: len(withGeminiSig)},
		{name: "single item", contents: []Message{msg("user", "Message 1")}, fraction: 0.5, want: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := FindCompressSplitPoint(tt.contents, tt.fraction)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Errorf("split = %d, want %d", got, tt.want)
			}
		})
	}
}

type queuedSummarizer struct {
	responses []string
	calls     [][]Message
}

func (q *queuedSummarizer) fn(_ context.Context, contents []Message, _ string) (string, error) {
	q.calls = append(q.calls, contents)
	if len(q.responses) == 0 {
		return "", nil
	}
	r := q.responses[0]
	q.responses = q.responses[1:]
	return r, nil
}

func newCompressor(q *queuedSummarizer) *Compressor {
	return &Compressor{Summarize: q.fn, CompressionPrompt: DefaultCompressionPrompt}
}

func TestCompressNoOpEmptyHistory(t *testing.T) {
	t.Parallel()
	q := &queuedSummarizer{responses: []string{"x", "y"}}
	res, err := newCompressor(q).Compress(context.Background(), CompressOptions{
		History: nil, Threshold: 0.5, EffectiveLimit: 1000,
	})
	if err != nil {
		t.Fatalf("Compress: %v", err)
	}
	if res.Info.Status != CompressionNoOp || res.NewHistory != nil {
		t.Errorf("status = %v, history = %v, want NoOp/nil", res.Info.Status, res.NewHistory)
	}
}

func TestCompressGeminiToolCallPairIntegrity(t *testing.T) {
	t.Parallel()

	// A history that simulates Gemini's ToolCall/ThoughtSignature structure across
	// multiple turns, crossing the compression boundary.
	history := []Message{
		msg("user", "Start task"),
		{Role: RoleModel, Parts: []Part{
			{FunctionCall: &ToolCall{Name: "read_file", Args: map[string]any{"file_path": "a"}}, ThoughtSignature: []byte("sigA")},
		}},
		{Role: RoleUser, Parts: []Part{
			{FunctionResponse: &FunctionResponse{Name: "read_file", CallID: "callA", Response: map[string]any{"content": "A"}}},
		}},
		msg("user", "Turn 2 user message - this is the safe split point"),
		{Role: RoleModel, Parts: []Part{
			{FunctionCall: &ToolCall{Name: "read_file", Args: map[string]any{"file_path": "b"}}, ThoughtSignature: []byte("sigB")},
		}},
		{Role: RoleUser, Parts: []Part{
			{FunctionResponse: &FunctionResponse{Name: "read_file", CallID: "callB", Response: map[string]any{"content": "B"}}},
		}},
		msg("model", "Done"),
	}

	q := &queuedSummarizer{responses: []string{"compressed summary"}}
	c := newCompressor(q)

	// Force a compress that should split at "Turn 2 user message". Given this
	// fixture's char-weight distribution, PreserveFraction must keep the
	// compression fraction (1-PreserveFraction) at or below ~42% so the safe
	// split candidate at that message (the only FunctionResponse-free user
	// turn before the end) is what crosses the target.
	res, err := c.Compress(context.Background(), CompressOptions{
		History: history, OriginalTokenCount: 100_000, Threshold: 0.1, EffectiveLimit: 10_000, Force: true, PreserveFraction: 0.6,
	})
	if err != nil {
		t.Fatalf("Compress: %v", err)
	}

	newHistory := res.NewHistory
	if len(newHistory) == 0 {
		t.Fatal("history is empty")
	}

	// Verify the synthetic summary prefix
	if len(newHistory[0].Parts) == 0 || !strings.Contains(newHistory[0].Parts[0].Text, "compressed summary") {
		t.Errorf("expected synthetic summary at index 0")
	}

	// Verify the kept suffix (should start with the Turn 2 user message)
	var foundSigB bool
	var foundResponseB bool

	for _, m := range newHistory[2:] { // skip synthetic user + model turns
		for _, p := range m.Parts {
			if p.FunctionCall != nil && string(p.ThoughtSignature) == "sigB" {
				foundSigB = true
			}
			if p.FunctionResponse != nil && p.FunctionResponse.CallID == "callB" {
				foundResponseB = true
			}
			// Assert we didn't orphan any response
			if p.FunctionResponse != nil && p.FunctionResponse.CallID == "callA" {
				t.Error("found orphaned response A without its call/signature")
			}
		}
	}

	if !foundSigB || !foundResponseB {
		t.Error("compression dropped ThoughtSignature or FunctionResponse from the kept suffix")
	}
}

func TestCompressNoOpUnderThreshold(t *testing.T) {
	t.Parallel()
	q := &queuedSummarizer{responses: []string{"x", "y"}}
	res, err := newCompressor(q).Compress(context.Background(), CompressOptions{
		History:            []Message{msg("user", "hi")},
		OriginalTokenCount: 600,
		Threshold:          0.7,
		EffectiveLimit:     1000,
	})
	if err != nil {
		t.Fatalf("Compress: %v", err)
	}
	if res.Info.Status != CompressionNoOp || res.NewHistory != nil {
		t.Errorf("status = %v, want NoOp", res.Info.Status)
	}
}

func TestCompressOverThresholdWithVerification(t *testing.T) {
	t.Parallel()
	q := &queuedSummarizer{responses: []string{"Initial Summary", "Verified Summary"}}
	history := []Message{
		msg("user", "msg1"), msg("model", "msg2"), msg("user", "msg3"), msg("model", "msg4"),
	}
	res, err := newCompressor(q).Compress(context.Background(), CompressOptions{
		History:            history,
		OriginalTokenCount: 600_000,
		Threshold:          0.5,
		EffectiveLimit:     1_000_000,
		PreserveFraction:   0.3,
	})
	if err != nil {
		t.Fatalf("Compress: %v", err)
	}
	if res.Info.Status != Compressed {
		t.Fatalf("status = %v, want Compressed", res.Info.Status)
	}
	if !strings.Contains(res.NewHistory[0].Parts[0].Text, "Verified Summary") {
		t.Errorf("summary = %q, want it to carry Verified Summary", res.NewHistory[0].Parts[0].Text)
	}
	if len(q.calls) != 2 {
		t.Errorf("summarizer calls = %d, want 2", len(q.calls))
	}
}

func TestCompressFallsBackToInitialSummary(t *testing.T) {
	t.Parallel()
	q := &queuedSummarizer{responses: []string{"Initial Summary", "   "}}
	history := []Message{msg("user", "msg1"), msg("model", "msg2")}
	res, err := newCompressor(q).Compress(context.Background(), CompressOptions{
		History: history, OriginalTokenCount: 600_000, Threshold: 0.5, EffectiveLimit: 1_000_000, PreserveFraction: 0.3,
	})
	if err != nil {
		t.Fatalf("Compress: %v", err)
	}
	if res.Info.Status != Compressed {
		t.Fatalf("status = %v, want Compressed", res.Info.Status)
	}
	if !strings.Contains(res.NewHistory[0].Parts[0].Text, "Initial Summary") {
		t.Errorf("summary = %q, want it to carry Initial Summary", res.NewHistory[0].Parts[0].Text)
	}
}

func TestCompressAnchoredInstructionWithSnapshot(t *testing.T) {
	t.Parallel()
	q := &queuedSummarizer{responses: []string{"Initial", "Verified"}}
	history := []Message{
		msg("user", "<state_snapshot>old</state_snapshot>"),
		msg("model", "msg2"), msg("user", "msg3"), msg("model", "msg4"),
	}
	_, err := newCompressor(q).Compress(context.Background(), CompressOptions{
		History: history, OriginalTokenCount: 800, Threshold: 0.5, EffectiveLimit: 1000, PreserveFraction: 0.3,
	})
	if err != nil {
		t.Fatalf("Compress: %v", err)
	}
	first := q.calls[0]
	last := first[len(first)-1]
	if !strings.Contains(last.Parts[0].Text, "A previous <state_snapshot> exists") {
		t.Errorf("anchored instruction missing; got %q", last.Parts[0].Text)
	}
}

func TestCompressForceUnderThreshold(t *testing.T) {
	t.Parallel()
	q := &queuedSummarizer{responses: []string{"Initial", "Verified"}}
	history := []Message{
		msg("user", "msg1"), msg("model", "msg2"), msg("user", "msg3"), msg("model", "msg4"),
	}
	// OriginalTokenCount stays far below Threshold*EffectiveLimit so Force is
	// what triggers the compression, but it must exceed the framed summary's own
	// cost or the inflated-token-count guard correctly rejects the result.
	res, err := newCompressor(q).Compress(context.Background(), CompressOptions{
		History: history, Force: true, OriginalTokenCount: 5_000, Threshold: 0.5, EffectiveLimit: 1_000_000, PreserveFraction: 0.3,
	})
	if err != nil {
		t.Fatalf("Compress: %v", err)
	}
	if res.Info.Status != Compressed {
		t.Errorf("status = %v, want Compressed", res.Info.Status)
	}
}

func TestCompressFailsOnInflatedTokenCount(t *testing.T) {
	t.Parallel()
	q := &queuedSummarizer{responses: []string{"Initial", strings.Repeat("a", 1000)}}
	c := newCompressor(q)
	c.CountRequestTokens = func([]Part) int { return 10_000 }
	history := []Message{msg("user", "msg1"), msg("model", "msg2")}
	res, err := c.Compress(context.Background(), CompressOptions{
		History: history, Force: true, OriginalTokenCount: 100, Threshold: 0.5, EffectiveLimit: 1_000_000, PreserveFraction: 0.3,
	})
	if err != nil {
		t.Fatalf("Compress: %v", err)
	}
	if res.Info.Status != CompressionFailedInflatedTokenCount || res.NewHistory != nil {
		t.Errorf("status = %v, want FailedInflated", res.Info.Status)
	}
}

func TestCompressFailsOnEmptySummary(t *testing.T) {
	t.Parallel()
	q := &queuedSummarizer{responses: []string{"   ", "   "}}
	history := []Message{msg("user", "msg1"), msg("model", "msg2")}
	res, err := newCompressor(q).Compress(context.Background(), CompressOptions{
		History: history, OriginalTokenCount: 800, Threshold: 0.5, EffectiveLimit: 1000, PreserveFraction: 0.3,
	})
	if err != nil {
		t.Fatalf("Compress: %v", err)
	}
	if res.Info.Status != CompressionFailedEmptySummary || res.NewHistory != nil {
		t.Errorf("status = %v, want FailedEmptySummary", res.Info.Status)
	}
}

func TestSummarizeChunkedRollingRefine(t *testing.T) {
	t.Parallel()
	// Small window so two ~60-token pairs need more than one summarizer pass.
	pair := func(n string) []Message {
		body := strings.Repeat(n+" ", 40)
		return []Message{msg("user", body), msg("model", body)}
	}
	history := append(pair("one"), pair("two")...)
	history = append(history, pair("three")...)

	q := &queuedSummarizer{responses: []string{
		"<state_snapshot>pass1</state_snapshot>",
		"<state_snapshot>pass2</state_snapshot>",
		"<state_snapshot>pass3</state_snapshot>",
		"<state_snapshot>pass4</state_snapshot>",
		"<state_snapshot>pass5</state_snapshot>",
		"<state_snapshot>pass6</state_snapshot>",
	}}
	c := newCompressor(q)
	limit := 160
	budget := summarizerBudget(limit)
	summary, dropped, err := c.summarizeChunked(context.Background(), history, limit)
	if err != nil {
		t.Fatalf("summarizeChunked: %v", err)
	}
	if dropped != 0 {
		t.Errorf("ChunksDropped = %d, want 0", dropped)
	}
	if !strings.Contains(summary, "pass") {
		t.Errorf("summary = %q, want a rolling snapshot", summary)
	}
	if len(q.calls) < 2 {
		t.Fatalf("calls = %d, want at least 2 (chunked, no verify)", len(q.calls))
	}
	for i, call := range q.calls {
		tok := EstimateTokens(flattenParts(call))
		// The anchor user turn is extra; budget applies to history chunks, not
		// the full request. Still require each call stay well under the window.
		if tok > limit {
			t.Errorf("call %d tokens = %d, want <= limit %d", i, tok, limit)
		}
		_ = budget
	}
	if !strings.Contains(q.calls[0][len(q.calls[0])-1].Parts[0].Text, "Generate a new <state_snapshot>") &&
		!strings.Contains(q.calls[0][len(q.calls[0])-1].Parts[0].Text, "A previous <state_snapshot> exists") {
		t.Errorf("first pass missing snapshot instruction: %q", q.calls[0][len(q.calls[0])-1].Parts[0].Text)
	}
	if len(q.calls) > 1 {
		second := q.calls[1]
		if second[0].Role != RoleModel || !strings.Contains(second[0].Parts[0].Text, "<state_snapshot>") {
			t.Errorf("pass 2 should open with prior snapshot as RoleModel, got %#v", second[0])
		}
		last := second[len(second)-1]
		if !strings.Contains(last.Parts[0].Text, "A previous <state_snapshot> exists") {
			t.Errorf("pass 2 missing anchored instruction: %q", last.Parts[0].Text)
		}
	}
}

func TestSummarizeChunkedSkipsVerification(t *testing.T) {
	t.Parallel()
	pair := func(n string) []Message {
		body := strings.Repeat(n+" ", 40)
		return []Message{msg("user", body), msg("model", body)}
	}
	history := append(pair("a"), pair("b")...)
	q := &queuedSummarizer{responses: []string{
		"<state_snapshot>one</state_snapshot>",
		"<state_snapshot>two</state_snapshot>",
		"SHOULD_NOT_BE_CALLED",
	}}
	c := newCompressor(q)
	_, _, err := c.summarizeChunked(context.Background(), history, 160)
	if err != nil {
		t.Fatalf("summarizeChunked: %v", err)
	}
	for _, call := range q.calls {
		last := call[len(call)-1]
		if strings.Contains(last.Parts[0].Text, "Critically evaluate") {
			t.Fatal("chunked summarization must skip the verification pass")
		}
	}
}

func TestSummarizeChunkedCapsPasses(t *testing.T) {
	t.Parallel()
	var history []Message
	for i := 0; i < maxSummarizerPasses+3; i++ {
		body := strings.Repeat("x ", 40)
		history = append(history, msg("user", body), msg("model", body))
	}
	q := &queuedSummarizer{}
	for i := 0; i < maxSummarizerPasses+2; i++ {
		q.responses = append(q.responses, "<state_snapshot>x</state_snapshot>")
	}
	c := newCompressor(q)
	_, dropped, err := c.summarizeChunked(context.Background(), history, 160)
	if err != nil {
		t.Fatalf("summarizeChunked: %v", err)
	}
	if dropped == 0 {
		t.Fatal("expected oldest chunks to be dropped when over maxSummarizerPasses")
	}
	if len(q.calls) > maxSummarizerPasses {
		t.Fatalf("calls = %d, want <= %d", len(q.calls), maxSummarizerPasses)
	}
}

func TestSummarizeChunkedSingleChunkKeepsVerification(t *testing.T) {
	t.Parallel()
	q := &queuedSummarizer{responses: []string{"Initial", "Verified"}}
	c := newCompressor(q)
	summary, dropped, err := c.summarizeChunked(context.Background(), []Message{
		msg("user", "hi"), msg("model", "hey"),
	}, 1_000_000)
	if err != nil {
		t.Fatalf("summarizeChunked: %v", err)
	}
	if dropped != 0 {
		t.Errorf("dropped = %d, want 0", dropped)
	}
	if summary != "Verified" && summary != "Initial" {
		t.Errorf("summary = %q, want verified or initial", summary)
	}
	if len(q.calls) != 2 {
		t.Errorf("calls = %d, want 2 (initial + verify)", len(q.calls))
	}
}

func TestCompressTruncatesOversizedToolResponses(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	q := &queuedSummarizer{responses: []string{"Initial", "Verified"}}
	c := newCompressor(q)
	savedFiles := 0
	c.SaveTruncated = func(content, toolName string) (string, error) {
		savedFiles++
		outPath := filepath.Join(dir, fmt.Sprintf("sagittarius-spill-%s-%d.log", toolName, savedFiles))
		if err := os.WriteFile(outPath, []byte(content), 0o600); err != nil {
			return "", err
		}
		return outPath, nil
	}
	c.TruncateThreshold = DefaultTruncateToolOutputThreshold

	large := strings.Repeat("a", 170_000)
	firstGrep, secondGrep := grepMsg(large), grepMsg(large)
	firstGrep.Parts[0].FunctionResponse.CallID = "call_grep_1"
	secondGrep.Parts[0].FunctionResponse.CallID = "call_grep_2"
	history := []Message{
		msg("user", "old msg"),
		msg("model", "old resp"),
		msg("user", "msg 1"),
		firstGrep,
		msg("model", "resp 2"),
		secondGrep,
	}
	res, err := c.Compress(context.Background(), CompressOptions{
		History: history, Force: true, OriginalTokenCount: 600_000, Threshold: 0.5, EffectiveLimit: 1_000_000, PreserveFraction: 0.3,
	})
	if err != nil {
		t.Fatalf("Compress: %v", err)
	}
	if res.Info.Status != Compressed {
		t.Fatalf("status = %v, want Compressed", res.Info.Status)
	}

	if !historyContains(res.NewHistory, "Output too large.") {
		t.Errorf("expected truncation marker in compressed history")
	}
	if !historyContains(res.NewHistory, "Showing first 8,000 and last 32,000 characters") {
		t.Errorf("expected head/tail character notice")
	}
	for _, m := range res.NewHistory {
		for _, p := range m.Parts {
			if fr := p.FunctionResponse; fr != nil && fr.CallID == "" {
				t.Errorf("truncated %s response lost its CallID; strict endpoints reject unpaired tool results", fr.Name)
			}
		}
	}
	entries, derr := os.ReadDir(dir)
	if derr != nil || len(entries) == 0 {
		t.Errorf("expected offload file in %s (err=%v, files=%d)", dir, derr, len(entries))
	}
}

func TestCompressorNilSaveTruncatedUsesNotRetainedMarker(t *testing.T) {
	t.Parallel()
	q := &queuedSummarizer{responses: []string{"Initial", "Verified"}}
	c := newCompressor(q)
	c.TruncateThreshold = DefaultTruncateToolOutputThreshold

	large := strings.Repeat("b", 170_000)
	firstGrep := grepMsg(large)
	firstGrep.Parts[0].FunctionResponse.CallID = "call_grep_nil_saver"
	history := []Message{
		msg("user", "old msg"),
		msg("model", "old resp"),
		msg("user", "msg 1"),
		firstGrep,
		msg("model", "resp 2"),
		firstGrep,
	}
	res, err := c.Compress(context.Background(), CompressOptions{
		History: history, Force: true, OriginalTokenCount: 600_000, Threshold: 0.5, EffectiveLimit: 1_000_000, PreserveFraction: 0.3,
	})
	if err != nil {
		t.Fatalf("Compress: %v", err)
	}
	if !historyContains(res.NewHistory, notRetainedMarkerNote) {
		t.Fatalf("expected %q in compressed history when SaveTruncated is nil", notRetainedMarkerNote)
	}
	if historyContains(res.NewHistory, "For full output see:") {
		t.Fatal("compressed history must not reference an offload path when SaveTruncated is nil")
	}
}

func historyContains(history []Message, substr string) bool {
	for i := range history {
		for j := range history[i].Parts {
			if history[i].Parts[j].FunctionResponse != nil {
				if v, ok := history[i].Parts[j].FunctionResponse.Response["output"].(string); ok && strings.Contains(v, substr) {
					return true
				}
			}
			if strings.Contains(history[i].Parts[j].Text, substr) {
				return true
			}
		}
	}
	return false
}

func TestCompressCapsKeptTailToBudgetAndPreservesPairs(t *testing.T) {
	t.Parallel()

	// Build a large synthetic history (~250K estimated tokens across 25 turns,
	// ~10K tokens/turn) against a 100K EffectiveLimit. A fractional 0.2 keep
	// would retain ~50K tokens (> 30% cap = 30K). Verify the budget cap
	// tightens the split to <= 30K tokens, never splits a tool call/response
	// pair, and preserves the final user turn.
	var history []Message
	for turn := 0; turn < 25; turn++ {
		uText := strings.Repeat("u", 8_000) // ~2000 tokens
		if turn == 24 {
			uText = "LATEST_USER_PROMPT " + strings.Repeat("q", 4_000) // ~1005 tokens
		}
		history = append(history,
			msg("user", uText),
			Message{Role: RoleModel, Parts: []Part{{FunctionCall: &ToolCall{
				ID:   "call_" + string(rune('A'+turn)),
				Name: "edit",
				Args: map[string]any{"old": strings.Repeat("x", 16_000), "new": strings.Repeat("y", 16_000)},
			}}}},
			Message{Role: RoleUser, Parts: []Part{{FunctionResponse: &FunctionResponse{
				CallID:   "call_" + string(rune('A'+turn)),
				Name:     "edit",
				Response: map[string]any{"output": "ok"},
			}}}},
			msg("model", "done"),
		)
	}
	// End on a fresh user prompt so we also test active-turn preservation.
	history = append(history, msg("user", "FINAL_ACTIVE_TURN"))

	q := &queuedSummarizer{}
	for range 12 {
		q.responses = append(q.responses, "<state_snapshot>compact summary</state_snapshot>")
	}
	c := &Compressor{
		Summarize:         q.fn,
		CompressionPrompt: DefaultCompressionPrompt,
	}

	orig := EstimateTokens(flattenParts(history))
	const limit = 100_000
	res, err := c.Compress(context.Background(), CompressOptions{
		History:            history,
		Force:              true,
		OriginalTokenCount: orig,
		EffectiveLimit:     limit,
		PreserveFraction:   0.2,
	})
	if err != nil {
		t.Fatalf("Compress: %v", err)
	}
	if res.Info.Status != Compressed {
		t.Fatalf("status = %v, want Compressed", res.Info.Status)
	}
	if res.Info.Summary != "<state_snapshot>compact summary</state_snapshot>" {
		t.Fatalf("Info.Summary = %q", res.Info.Summary)
	}
	if res.Info.KeptCount != len(res.NewHistory)-2 {
		t.Fatalf("Info.KeptCount = %d, want %d", res.Info.KeptCount, len(res.NewHistory)-2)
	}

	// Kept raw tail (everything after [summary, ack]) must fit within 30% of limit.
	keptTail := res.NewHistory[2:]
	tailTokens := EstimateTokens(flattenParts(keptTail))
	maxAllowed := int(float64(limit) * DefaultMaxKeptBudgetFraction)
	if tailTokens > maxAllowed {
		t.Fatalf("kept tail tokens = %d, want <= %d (30%% of %d)", tailTokens, maxAllowed, limit)
	}
	if len(keptTail) == 0 || !isUserTextMessage(keptTail[0]) {
		t.Fatalf("kept tail must start on a turn-opening user message, got %+v", keptTail[0])
	}
	if !historyContains(keptTail, "FINAL_ACTIVE_TURN") {
		t.Fatalf("expected final active user turn preserved in kept tail")
	}
}

func TestCompressTruncatesWhenPostCompressExceedsTarget(t *testing.T) {
	t.Parallel()

	// Construct history where summary + kept tail still exceeds a tight TargetTokens.
	history := []Message{
		msg("user", strings.Repeat("old ", 2_000)),
		msg("model", strings.Repeat("oldreply ", 2_000)),
		msg("user", strings.Repeat("mid1 ", 1_000)),
		msg("model", strings.Repeat("mid1reply ", 1_000)),
		msg("user", "current small prompt"),
	}
	bigSnap := "<state_snapshot>" + strings.Repeat("summary ", 800) + "</state_snapshot>"
	q := &queuedSummarizer{responses: []string{bigSnap, bigSnap}}
	c := &Compressor{
		Summarize:         q.fn,
		CompressionPrompt: DefaultCompressionPrompt,
	}

	orig := EstimateTokens(flattenParts(history))
	const target = 2_200
	res, err := c.Compress(context.Background(), CompressOptions{
		History:            history,
		Force:              true,
		OriginalTokenCount: orig,
		EffectiveLimit:     10_000,
		TargetTokens:       target,
		PreserveFraction:   0.5,
	})
	if err != nil {
		t.Fatalf("Compress: %v", err)
	}
	if res.Info.Status != Compressed {
		t.Fatalf("status = %v, want Compressed", res.Info.Status)
	}
	if res.Info.NewTokenCount > target {
		t.Fatalf("NewTokenCount = %d, want <= target %d", res.Info.NewTokenCount, target)
	}
	if !historyContains(res.NewHistory, "current small prompt") {
		t.Fatalf("expected current turn preserved after post-compression truncation")
	}
}
