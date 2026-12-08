package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/contextmgmt"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/ui"

	"google.golang.org/genai"
)

func TestForceCompressRefreshesContextTokens(t *testing.T) {
	t.Parallel()

	big := strings.Repeat("alpha ", 400)
	history := []provider.Message{
		{Role: provider.RoleUser, Parts: []provider.Part{{Text: big}}},
		{Role: provider.RoleModel, Parts: []provider.Part{{Text: big}}},
		{Role: provider.RoleUser, Parts: []provider.Part{{Text: big}}},
		{Role: provider.RoleModel, Parts: []provider.Part{{Text: big}}},
	}

	summarize := (&queuedTestSummarizer{responses: []string{"summary", "summary"}}).fn
	mgr := contextmgmt.NewManager(contextmgmt.ManagerConfig{
		Enabled:          true,
		ContextLimit:     8000,
		PreserveFraction: 0.3,
		Summarize:        summarize,
	})

	runner, err := NewRunner(RunnerConfig{
		Generator:   &fakeGenerator{},
		Model:       "test-model",
		WorkDir:     t.TempDir(),
		Interactive: false,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	runner.ReplaceHistory(history, nil)
	runner.SetContextManager(mgr)

	// Stale high gauge from the last API turn (footer stuck at ~100%).
	runner.metrics.recordTurnUsage(
		usageKey{provider: "openai", model: "gpt-4o", mode: "agent", agentType: "main"},
		provider.Usage{InputTokens: 7500, OutputTokens: 100},
	)
	before := runner.Stats()
	if before.ContextLimit != 8000 {
		t.Fatalf("ContextLimit = %d, want 8000", before.ContextLimit)
	}
	if pct := before.ContextPercent(); pct < 90 {
		t.Fatalf("ContextPercent before compress = %d, want >= 90", pct)
	}

	info, err := runner.ForceCompress(context.Background())
	if err != nil {
		t.Fatalf("ForceCompress: %v", err)
	}
	if info.Status != contextmgmt.Compressed {
		t.Fatalf("status = %v, want Compressed", info.Status)
	}

	after := runner.Stats()
	if after.ContextTokens >= before.ContextTokens {
		t.Errorf("ContextTokens after = %d, want < %d", after.ContextTokens, before.ContextTokens)
	}
	if pct := after.ContextPercent(); pct >= before.ContextPercent() {
		t.Errorf("ContextPercent after = %d, want < %d", pct, before.ContextPercent())
	}
	if after.ContextTokens != info.NewTokenCount {
		t.Errorf("ContextTokens = %d, want compression NewTokenCount %d", after.ContextTokens, info.NewTokenCount)
	}
}

func TestEnforceRequestBudgetTruncatesAndNotifies(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("alpha ", 80)
	var history []provider.Message
	for i := 0; i < 12; i++ {
		history = append(history, provider.Message{
			Role:  provider.RoleUser,
			Parts: []provider.Part{{Text: body}},
		})
		history = append(history, provider.Message{
			Role:  provider.RoleModel,
			Parts: []provider.Part{{Text: body}},
		})
	}

	summarize := func(ctx context.Context, contents []contextmgmt.Message, systemInstruction string) (string, error) {
		return "", fmt.Errorf("gemini api error (400 INVALID_ARGUMENT): exceeds 1048576")
	}
	mgr := contextmgmt.NewManager(contextmgmt.ManagerConfig{
		Enabled:              true,
		ContextLimit:         400,
		CompressionThreshold: 0.1,
		PreserveFraction:     0.3,
		Summarize:            summarize,
	})

	gen := &fakeGenerator{batches: [][]provider.StreamResponse{{{TextDelta: "ok"}, {Done: true}}}}
	runner, err := NewRunner(RunnerConfig{
		Generator:   gen,
		Model:       "test-model",
		WorkDir:     t.TempDir(),
		Interactive: false,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	runner.ReplaceHistory(history, nil)
	runner.SetContextManager(mgr)

	events, err := runner.RunTurn(testContext(t), "continue")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	got := collectEvents(t, events)
	info := false
	for _, ev := range got {
		if ev.Type == ui.StreamInfo && strings.Contains(ev.Text, "Dropped") {
			info = true
		}
	}
	if !info {
		t.Fatalf("events = %#v, want a StreamInfo about dropped messages", got)
	}
	req := gen.lastRequest()
	if req == nil {
		t.Fatal("expected a generate request")
	}
	if tok := estimateMessageTokens(req.Messages); tok > mgr.BudgetLimit() {
		t.Fatalf("request tokens = %d, want <= BudgetLimit %d", tok, mgr.BudgetLimit())
	}
}

// TestEnforceRequestBudgetKeepsPromptAfterCompression is the reported Opus 5.5
// failure: after compression the history opens with the summary and the canned
// ack, and an over-budget recent turn used to be truncated down to exactly
// those two, so the request ended on the assistant ack ("does not support
// assistant message prefill") and the user's prompt was never sent.
func TestEnforceRequestBudgetKeepsPromptAfterCompression(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("alpha ", 80)
	history := []provider.Message{
		{Role: provider.RoleUser, Parts: []provider.Part{{Text: "summary of earlier work"}}},
		{Role: provider.RoleModel, Parts: []provider.Part{{Text: "Got it. Thanks for the additional context!"}}},
	}
	for i := 0; i < 6; i++ {
		history = append(history,
			provider.Message{Role: provider.RoleUser, Parts: []provider.Part{{Text: body}}},
			provider.Message{Role: provider.RoleModel, Parts: []provider.Part{{Text: body}}},
		)
	}
	summarize := func(ctx context.Context, contents []contextmgmt.Message, systemInstruction string) (string, error) {
		return "", fmt.Errorf("summarizer unavailable")
	}
	mgr := contextmgmt.NewManager(contextmgmt.ManagerConfig{
		Enabled:              true,
		ContextLimit:         400,
		CompressionThreshold: 0.1,
		PreserveFraction:     0.3,
		Summarize:            summarize,
	})
	gen := &fakeGenerator{batches: [][]provider.StreamResponse{{{TextDelta: "ok"}, {Done: true}}}}
	runner, err := NewRunner(RunnerConfig{Generator: gen, Model: "test-model", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	runner.ReplaceHistory(history, nil)
	runner.SetContextManager(mgr)

	const prompt = "what should we do next?"
	got := collectEvents(t, mustRunTurn(t, runner, prompt))
	dropped := false
	for _, ev := range got {
		if ev.Type == ui.StreamInfo && strings.Contains(ev.Text, "Dropped") {
			dropped = true
		}
	}
	if !dropped {
		t.Fatalf("events = %#v, want a StreamInfo about dropped messages", got)
	}
	req := gen.lastRequest()
	if req == nil {
		t.Fatal("expected a generate request")
		return
	}
	last := req.Messages[len(req.Messages)-1]
	if last.Role != provider.RoleUser || last.Parts[0].Text != prompt {
		t.Fatalf("request ends on %+v, want the user's prompt", last)
	}
}

func TestEmptyModelReplyEmitsError(t *testing.T) {
	t.Parallel()
	gen := &fakeGenerator{batches: [][]provider.StreamResponse{{{Done: true}}}}
	runner, err := NewRunner(RunnerConfig{
		Generator:   gen,
		Model:       "test-model",
		WorkDir:     t.TempDir(),
		Interactive: false,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	events, err := runner.RunTurn(testContext(t), "hello")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	got := collectEvents(t, events)
	found := false
	for _, ev := range got {
		if ev.Type == ui.StreamError && strings.Contains(ev.Text, "returned no content") {
			found = true
		}
	}
	if !found {
		t.Fatalf("events = %#v, want StreamError for empty model reply", got)
	}
}

type queuedTestSummarizer struct {
	responses []string
}

func (q *queuedTestSummarizer) fn(ctx context.Context, contents []contextmgmt.Message, systemInstruction string) (string, error) {
	if len(q.responses) == 0 {
		return "summary", nil
	}
	out := q.responses[0]
	q.responses = q.responses[1:]
	return out, nil
}

func TestEnforceRequestBudgetOverheadTruncation(t *testing.T) {
	t.Parallel()
	var history []provider.Message
	body := strings.Repeat("hello world ", 20) // ~60 tokens
	for i := 0; i < 8; i++ {
		history = append(history, provider.Message{
			Role:  provider.RoleUser,
			Parts: []provider.Part{{Text: body}},
		})
		history = append(history, provider.Message{
			Role:  provider.RoleModel,
			Parts: []provider.Part{{Text: body}},
		})
	}

	// ContextLimit = 4000, BudgetLimit = 4000*0.85 = 3400.
	// Tool schemas + system prompt overhead is ~2500 tokens.
	// Message budget = 3400 - 2500 = ~900 tokens.
	// History + new prompt has ~1000 tokens, which exceeds 900 tokens.
	mgr := contextmgmt.NewManager(contextmgmt.ManagerConfig{
		Enabled:      true,
		ContextLimit: 4000,
	})

	gen := &fakeGenerator{batches: [][]provider.StreamResponse{{{TextDelta: "ok"}, {Done: true}}}}
	runner, err := NewRunner(RunnerConfig{
		Generator:            gen,
		Model:                "test-model",
		WorkDir:              t.TempDir(),
		Interactive:          false,
		SystemPromptOverride: strings.Repeat("system instruction line ", 40), // ~200 tokens
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	runner.ReplaceHistory(history, nil)
	runner.SetContextManager(mgr)

	events, err := runner.RunTurn(testContext(t), "next turn")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	got := collectEvents(t, events)
	info := false
	for _, ev := range got {
		if ev.Type == ui.StreamInfo && (strings.Contains(ev.Text, "Context exceeded") || strings.Contains(ev.Text, "Context budget exceeded")) {
			info = true
		}
	}
	if !info {
		t.Fatalf("events = %#v, want a StreamInfo about dropped/capped messages", got)
	}
	req := gen.lastRequest()
	if req == nil {
		t.Fatal("expected request")
	}
	overhead := contextmgmt.EstimateRequestOverhead(req.SystemInstruction, req.Tools)
	budget := mgr.MessageBudget(overhead)
	if tok := estimateMessageTokens(req.Messages); tok > budget {
		t.Fatalf("message tokens = %d, want <= budget %d (overhead = %d)", tok, budget, overhead)
	}
}

func TestEnforceRequestBudgetCapsOversizedMessages(t *testing.T) {
	t.Parallel()
	// When leading message is huge (~5000 tokens) but history length is small (len=2),
	// TruncateHistoryToFit cannot drop the protected leading user message (DroppedCount == 0).
	// CapOversizedMessages must cap the large message and offload it.
	hugeText := strings.Repeat("massive payload line in user prompt\n", 400) // ~14000 chars, ~3500 tokens
	history := []provider.Message{
		{Role: provider.RoleUser, Parts: []provider.Part{{Text: hugeText}}},
		{Role: provider.RoleModel, Parts: []provider.Part{{Text: "short ack"}}},
	}

	mgr := contextmgmt.NewManager(contextmgmt.ManagerConfig{
		Enabled:      true,
		ContextLimit: 400, // BudgetLimit = 340 tokens
	})

	gen := &fakeGenerator{batches: [][]provider.StreamResponse{{{TextDelta: "ok"}, {Done: true}}}}
	runner, err := NewRunner(RunnerConfig{
		Generator:   gen,
		Model:       "test-model",
		WorkDir:     t.TempDir(),
		Interactive: false,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	runner.ReplaceHistory(history, nil)
	runner.SetContextManager(mgr)

	events, err := runner.RunTurn(testContext(t), "short follow up")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	got := collectEvents(t, events)
	infoFound := false
	for _, ev := range got {
		if ev.Type == ui.StreamInfo && (strings.Contains(ev.Text, "capped") || strings.Contains(ev.Text, "Context budget exceeded")) {
			infoFound = true
		}
	}
	if !infoFound {
		t.Fatalf("events = %#v, want StreamInfo about capped message", got)
	}
}

type overflowRetryGenerator struct {
	calls int
	reqs  []*provider.GenerateRequest
}

func (g *overflowRetryGenerator) GenerateContentStream(ctx context.Context, req *provider.GenerateRequest) (<-chan provider.StreamResponse, error) {
	g.calls++
	g.reqs = append(g.reqs, req)
	if g.calls == 1 {
		return nil, fmt.Errorf("%w: prompt is too long: context length exceeded", provider.ErrContextOverflow)
	}

	ch := make(chan provider.StreamResponse, 2)
	ch <- provider.StreamResponse{TextDelta: "recovered reply"}
	ch <- provider.StreamResponse{Done: true}
	close(ch)
	return ch, nil
}

func (g *overflowRetryGenerator) Close() error { return nil }

func TestRunnerContextOverflowRetry(t *testing.T) {
	t.Parallel()
	gen := &overflowRetryGenerator{}
	var history []provider.Message
	body := strings.Repeat("text ", 40)
	for i := 0; i < 10; i++ {
		history = append(history, provider.Message{Role: provider.RoleUser, Parts: []provider.Part{{Text: body}}})
		history = append(history, provider.Message{Role: provider.RoleModel, Parts: []provider.Part{{Text: body}}})
	}

	runner, err := NewRunner(RunnerConfig{
		Generator:   gen,
		Model:       "test-model",
		WorkDir:     t.TempDir(),
		Interactive: false,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	runner.ReplaceHistory(history, nil)

	events, err := runner.RunTurn(testContext(t), "trigger turn")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	got := collectEvents(t, events)

	if gen.calls != 2 {
		t.Fatalf("expected generator to be called twice (initial + retry), got %d", gen.calls)
	}

	retryInfoFound := false
	textFound := false
	for _, ev := range got {
		if ev.Type == ui.StreamInfo && strings.Contains(ev.Text, "Context length overflow reported by provider") {
			retryInfoFound = true
		}
		if ev.Type == ui.StreamTextDelta && strings.Contains(ev.Text, "recovered reply") {
			textFound = true
		}
	}
	if !retryInfoFound {
		t.Errorf("expected StreamInfo about overflow retry, got events: %#v", got)
	}
	if !textFound {
		t.Errorf("expected recovered response in events, got: %#v", got)
	}
	assertRetryShape(t, gen.reqs[len(gen.reqs)-1], "trigger turn")
}

// TestRunnerContextOverflowRetryCapsWhenNothingDroppable pins the fallback for
// a history whose only large message is the current prompt. The old fallback
// sliced history in half, which here started it on the canned model ack.
func TestRunnerContextOverflowRetryCapsWhenNothingDroppable(t *testing.T) {
	t.Parallel()
	gen := &overflowRetryGenerator{}
	runner, err := NewRunner(RunnerConfig{Generator: gen, Model: "test-model", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	runner.ReplaceHistory([]provider.Message{
		{Role: provider.RoleUser, Parts: []provider.Part{{Text: "summary"}}},
		{Role: provider.RoleModel, Parts: []provider.Part{{Text: "Got it."}}},
	}, nil)

	prompt := "analyze this:\n" + strings.Repeat("payload line that is far too large\n", 400)
	drainEvents(t, mustRunTurn(t, runner, prompt))
	if gen.calls != 2 {
		t.Fatalf("generator calls = %d, want 2 (initial + retry)", gen.calls)
	}
	retry := gen.reqs[1]
	if retry.Messages[0].Role != provider.RoleUser {
		t.Fatalf("retry starts on role %q, want user", retry.Messages[0].Role)
	}
	last := retry.Messages[len(retry.Messages)-1]
	if last.Role != provider.RoleUser || !strings.Contains(last.Parts[0].Text, "analyze this:") {
		t.Fatalf("retry ends on role %q, want the (capped) user prompt", last.Role)
	}
	if len(last.Parts[0].Text) >= len(prompt) {
		t.Errorf("retry prompt len = %d, want it capped below %d", len(last.Parts[0].Text), len(prompt))
	}
}

func assertRetryShape(t *testing.T, req *provider.GenerateRequest, prompt string) {
	t.Helper()
	if req.Messages[0].Role != provider.RoleUser {
		t.Errorf("retry starts on role %q, want user", req.Messages[0].Role)
	}
	last := req.Messages[len(req.Messages)-1]
	if last.Role != provider.RoleUser || last.Parts[0].Text != prompt {
		t.Errorf("retry ends on %+v, want the user's prompt %q", last, prompt)
	}
}

func TestRunnerSyncsContextGaugeOnResumeReplaceAndClear(t *testing.T) {
	t.Parallel()

	history := []provider.Message{
		{Role: provider.RoleUser, Parts: []provider.Part{{Text: strings.Repeat("word ", 400)}}},
		{Role: provider.RoleModel, Parts: []provider.Part{{Text: strings.Repeat("reply ", 400)}}},
	}
	runner, err := NewRunner(RunnerConfig{
		Generator:      &fakeGenerator{},
		Model:          "test-model",
		WorkDir:        t.TempDir(),
		InitialHistory: history,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	if got := runner.Stats().ContextTokens; got <= 0 {
		t.Fatalf("ContextTokens after InitialHistory = %d, want > 0", got)
	}

	// Attaching a 1.5x cold-start manager (e.g. Opus 5.5) before turn 1 rescales
	// the resumed gauge immediately.
	beforeScale := runner.Stats().ContextTokens
	runner.SetContextManager(contextmgmt.NewManager(contextmgmt.ManagerConfig{
		Enabled:              true,
		ContextLimit:         1_000_000,
		DefaultEstimateScale: 1.5,
	}))
	if afterScale := runner.Stats().ContextTokens; afterScale <= beforeScale {
		t.Fatalf("ContextTokens after 1.5x manager attach = %d, want > %d", afterScale, beforeScale)
	}

	// ClearHistory zeroes the gauge.
	runner.ClearHistory()
	if got := runner.Stats().ContextTokens; got != 0 {
		t.Fatalf("ContextTokens after ClearHistory = %d, want 0", got)
	}

	// ReplaceHistory recomputes the gauge.
	runner.ReplaceHistory(history, nil)
	if got := runner.Stats().ContextTokens; got <= 0 {
		t.Fatalf("ContextTokens after ReplaceHistory = %d, want > 0", got)
	}
}

// TestRunnerCalibratesTokenEstimateFromProviderUsage verifies that real
// Usage.InputTokens reported by the provider scales subsequent
// enforceRequestBudget decisions and resets on model switch.
func TestRunnerCalibratesTokenEstimateFromProviderUsage(t *testing.T) {
	t.Parallel()

	// 4800 ASCII chars -> 1200 raw estimated tokens (>= 1000 calibration floor).
	chunk := strings.Repeat("a", 4800)
	gen := &fakeGenerator{
		batches: [][]provider.StreamResponse{
			// Turn 1 reports 2400 real input tokens for ~1200 raw -> ~2.0x ratio.
			{{TextDelta: "ok1", Usage: &provider.Usage{InputTokens: 2400, OutputTokens: 10}}, {Done: true}},
			{{TextDelta: "ok2", Usage: &provider.Usage{InputTokens: 1500, OutputTokens: 10}}, {Done: true}},
		},
	}
	mgr := contextmgmt.NewManager(contextmgmt.ManagerConfig{
		Enabled:                true,
		ContextLimit:           4_000,
		EstimateSafetyFactor:   1.0,
		ReservedResponseTokens: 200,
		BudgetEnabled:          false,
	})
	runner, err := NewRunner(RunnerConfig{
		Generator:      gen,
		Model:          "test-model",
		WorkDir:        t.TempDir(),
		ContextManager: mgr,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	ev1, err := runner.RunTurn(testContext(t), chunk)
	if err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	collectEvents(t, ev1)

	// Now that calibration learned ~1.8-2.0x, a second 1200-raw-token turn
	// pushes total raw ~2400 -> calibrated ~4500 > MessageBudget (~3500),
	// triggering pre-flight truncation instead of blowing past the window.
	ev2, err := runner.RunTurn(testContext(t), chunk)
	if err != nil {
		t.Fatalf("turn 2: %v", err)
	}
	got2 := collectEvents(t, ev2)
	truncated := false
	for _, ev := range got2 {
		if ev.Type == ui.StreamInfo && (strings.Contains(ev.Text, "Context exceeded") || strings.Contains(ev.Text, "Context budget exceeded")) {
			truncated = true
		}
	}
	if !truncated {
		t.Fatalf("expected calibrated enforceRequestBudget to truncate turn 2, events = %#v", got2)
	}

	// ResetModelScopedTelemetry resets learned calibration back to 1.0x.
	runner.ResetModelScopedTelemetry()
	raw := contextmgmt.EstimateTokens([]provider.Part{{Text: chunk}})
	if got := mgr.EstimateTokens([]provider.Part{{Text: chunk}}); got != raw {
		t.Fatalf("after ResetModelScopedTelemetry EstimateTokens = %d, want raw %d", got, raw)
	}
}

// TestContextManagerUsesLiveModelNotCompressionModelForBudgets guards
// Bugbot #3: when sagittarius.compression.model overrides summarization onto a
// smaller/older model (claude-opus-4-5), main-turn budget math (ContextLimit,
// ReservedResponseTokens, EstimateScale) must still resolve against
// Runner.Model() (claude-opus-5-5).
func TestContextManagerUsesLiveModelNotCompressionModelForBudgets(t *testing.T) {
	t.Parallel()

	opus55Limit := 1_000_000
	opus55MaxOut := 128_000
	opus45Limit := 200_000
	opus45MaxOut := 16_000

	settings := &config.Settings{
		Providers: &config.ProvidersSettings{
			Active: "anthropic",
			Custom: map[string]config.CustomProviderDefinition{
				"anthropic": {
					BaseURL:      "https://api.anthropic.com/v1/messages",
					WireFormat:   config.WireFormatAnthropic,
					DefaultModel: "claude-opus-5-5",
				},
			},
			Extra: map[string]json.RawMessage{
				"anthropic": func() json.RawMessage {
					b, err := json.Marshal(config.ProviderInstanceConfig{
						Model:        "claude-opus-5-5",
						ActiveModels: []string{"claude-opus-5-5", "claude-opus-4-5"},
						Models: map[string]config.ProviderModelConfig{
							"claude-opus-5-5": {ContextLimit: &opus55Limit, MaxOutputTokens: &opus55MaxOut},
							"claude-opus-4-5": {ContextLimit: &opus45Limit, MaxOutputTokens: &opus45MaxOut},
						},
					})
					if err != nil {
						t.Fatal(err)
					}
					return b
				}(),
			},
		},
		Sagittarius: &config.SagittariusSettings{
			Compression: &config.SagittariusUtilityConfig{Model: "claude-opus-4-5"},
		},
	}

	runner, err := NewRunner(RunnerConfig{
		Generator:   &fakeGenerator{},
		Model:       "claude-opus-5-5",
		WorkDir:     t.TempDir(),
		Settings:    settings,
		ModelPinned: true,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	if got := runner.CompressionModel(); got != "claude-opus-4-5" {
		t.Fatalf("precondition: CompressionModel = %q, want claude-opus-4-5", got)
	}

	mgr := NewContextManager(settings, &fakeGenerator{}, runner.Model, runner.CompressionModel,
		runner.ActiveProviderID, func() string { return runner.InteractionMode().String() },
		"sess-split", nil, nil)
	if mgr == nil {
		t.Fatal("expected anthropic context manager")
	}

	if got := mgr.ContextLimit(); got != opus55Limit {
		t.Fatalf("ContextLimit = %d, want live model limit %d (not summarizer %d)", got, opus55Limit, opus45Limit)
	}
	// BudgetLimit = 850,000; Opus 5.5 reserves 128,000 -> MessageBudget(0) = 722,000.
	if got := mgr.MessageBudget(0); got != 722_000 {
		t.Fatalf("MessageBudget(0) = %d, want 722000 (Opus 5.5 128k reservation)", got)
	}
	// Opus 5.5 uses 1.5x cold-start scale: 4000 chars = 1000 raw -> 1500 scaled.
	sample := []provider.Part{{Text: strings.Repeat("a", 4000)}}
	if got := mgr.EstimateTokens(sample); got != 1500 {
		t.Fatalf("EstimateTokens = %d, want 1500 (Opus 5.5 1.5x scale, not Opus 4.5 1.0x)", got)
	}
}

// denseGeminiFakeGenerator simulates Gemini's SentencePiece tokenizer at a
// fixed multiplier over raw chars/4 estimates and rejects any non-summarizer
// request whose true token count exceeds windowLimit with the exact 400
// INVALID_ARGUMENT wording from the production incident.
type denseGeminiFakeGenerator struct {
	ratio       float64
	windowLimit int
	forceFirst  bool
	mainCalls   int
	mainReqs    []*provider.GenerateRequest
}

func (g *denseGeminiFakeGenerator) GenerateContentStream(_ context.Context, req *provider.GenerateRequest) (<-chan provider.StreamResponse, error) {
	// Summarizer turns use DefaultCompressionPrompt; auto-title turns pass no tools.
	if strings.Contains(req.SystemInstruction, "<state_snapshot>") || len(req.Tools) == 0 {
		ch := make(chan provider.StreamResponse, 2)
		ch <- provider.StreamResponse{TextDelta: "<state_snapshot>resumed summary</state_snapshot>"}
		ch <- provider.StreamResponse{Done: true, Usage: &provider.Usage{InputTokens: 1000, OutputTokens: 50}}
		close(ch)
		return ch, nil
	}

	g.mainCalls++
	g.mainReqs = append(g.mainReqs, req)

	rawEst := estimateMessageTokens(req.Messages) +
		contextmgmt.EstimateRequestOverhead(req.SystemInstruction, req.Tools)
	actual := int(float64(rawEst) * g.ratio)
	if g.forceFirst && g.mainCalls == 1 && actual <= g.windowLimit {
		actual = g.windowLimit + 26_763 // 1,075,339 on a 1,048,576 window
	}
	if actual > g.windowLimit {
		return nil, provider.MapAPIError(genai.APIError{
			Code:   400,
			Status: "INVALID_ARGUMENT",
			Message: fmt.Sprintf(
				"The input token count exceeds the maximum number of tokens allowed (%d); input token count: %d.",
				g.windowLimit, actual,
			),
		})
	}

	ch := make(chan provider.StreamResponse, 2)
	ch <- provider.StreamResponse{TextDelta: "next phase started"}
	ch <- provider.StreamResponse{Done: true, Usage: &provider.Usage{InputTokens: actual, OutputTokens: 40}}
	close(ch)
	return ch, nil
}

func (g *denseGeminiFakeGenerator) Close() error { return nil }

func TestGeminiResumedLongSessionFitsAndPersistsCompaction(t *testing.T) {
	t.Parallel()

	// Scale the 1M-token / 5M-raw-history incident down 10x for fast test
	// execution while keeping every fraction and the 1.33x tokenizer ratio
	// identical: window = 104,857, raw history ≈ 500,000 raw tokens (665,000
	// real tokens). Previously, PreserveFraction=0.2 kept ~100,000 raw tokens
	// (133,000 real tokens > 104,857) and 400'd.
	const window = 104_857
	chatsDir := t.TempDir()
	rec := session.NewRecorder(chatsDir, "sess-gemini-long", "hash", "main")

	chunk := strings.Repeat("func editSpriteBank() { return 42 }\n", 560) // ~20,160 chars ≈ 5,040 raw tokens
	for turn := 0; turn < 50; turn++ {
		rec.RecordUserMessage(fmt.Sprintf("turn %d: %s", turn, chunk))
		rec.RecordModelMessage(fmt.Sprintf("ack %d: %s", turn, chunk), nil, &session.RoundTelemetry{
			Provider:      "gemini-apikey",
			Model:         "gemini-4-carbon",
			InputTokens:   50_000,
			EstimateScale: 1.33,
		})
	}

	loaded, err := session.LoadSession(rec.FilePath())
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	initialHistory := session.ConvertToProviderHistory(loaded)

	winCopy := window
	settings := &config.Settings{
		Providers: &config.ProvidersSettings{
			Active: "gemini-apikey",
			GeminiAPIKey: &config.ProviderInstanceConfig{
				Model:        "gemini-4-carbon",
				ContextLimit: &winCopy,
			},
		},
	}

	gen := &denseGeminiFakeGenerator{ratio: 1.33, windowLimit: window}
	runner, err := NewRunner(RunnerConfig{
		Generator:       gen,
		Model:           "gemini-4-carbon",
		WorkDir:         t.TempDir(),
		Settings:        settings,
		SessionRecorder: rec,
		InitialHistory:  initialHistory,
		ModelPinned:     true,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	mgr := NewContextManager(settings, gen, runner.Model, runner.CompressionModel,
		runner.ActiveProviderID, func() string { return runner.InteractionMode().String() },
		"sess-gemini-long", runner.RecordUsage, nil)
	runner.SetContextManager(mgr)
	runner.SeedCalibrationFromRecord(loaded)

	if got := mgr.EstimateScale(); got != 1.33 {
		t.Fatalf("seeded EstimateScale = %v, want 1.33", got)
	}

	events := collectEvents(t, mustRunTurn(t, runner, "Perfect. move on to the next phase"))
	for _, ev := range events {
		if ev.Type == ui.StreamError {
			t.Fatalf("unexpected StreamError: %+v", ev)
		}
	}
	if gen.mainCalls != 1 {
		t.Fatalf("mainCalls = %d, want 1 (fitted pre-flight without overflow)", gen.mainCalls)
	}

	// Re-loading the session after compaction must rebuild the compacted history,
	// not all 100+ raw messages.
	reloaded, err := session.LoadSession(rec.FilePath())
	if err != nil {
		t.Fatalf("LoadSession after turn: %v", err)
	}
	if reloaded.LastCompaction == nil {
		t.Fatal("expected $compact marker recorded in session JSONL")
	}
	resumedAgain := session.ConvertToProviderHistory(reloaded)
	if len(resumedAgain) >= len(initialHistory) {
		t.Fatalf("re-resumed history len = %d, want compacted << %d", len(resumedAgain), len(initialHistory))
	}
}

func TestGeminiExactOverflowErrorRecalibratesAndRetriesPrecisely(t *testing.T) {
	t.Parallel()

	const window = 1_048_576
	winCopy := window
	settings := &config.Settings{
		Providers: &config.ProvidersSettings{
			Active: "gemini-apikey",
			GeminiAPIKey: &config.ProviderInstanceConfig{
				Model:        "gemini-4-carbon",
				ContextLimit: &winCopy,
			},
		},
	}

	// Build 16 medium turns (~320K raw tokens total) and disable compression
	// (nil generator passed to NewContextManager) so turn 1 goes straight to
	// the provider; forceFirst triggers the exact Gemini 400 string on call 1.
	var history []provider.Message
	turnBody := strings.Repeat("token ", 13_000) // ~78,000 chars ≈ 19,500 raw tokens
	for i := 0; i < 16; i++ {
		history = append(history,
			provider.Message{Role: provider.RoleUser, Parts: []provider.Part{{Text: turnBody}}},
			provider.Message{Role: provider.RoleModel, Parts: []provider.Part{{Text: turnBody}}},
		)
	}

	gen := &denseGeminiFakeGenerator{ratio: 1.33, windowLimit: window, forceFirst: true}
	chatsDir := t.TempDir()
	rec := session.NewRecorder(chatsDir, "sess-overflow-exact", "hash", "main")
	runner, err := NewRunner(RunnerConfig{
		Generator:       gen,
		Model:           "gemini-4-carbon",
		WorkDir:         t.TempDir(),
		Settings:        settings,
		SessionRecorder: rec,
		InitialHistory:  history,
		ModelPinned:     true,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	mgr := NewContextManager(settings, nil, runner.Model, runner.CompressionModel,
		runner.ActiveProviderID, func() string { return runner.InteractionMode().String() },
		"sess-overflow-exact", nil, nil)
	runner.SetContextManager(mgr)

	got := collectEvents(t, mustRunTurn(t, runner, "final prompt"))
	if gen.mainCalls != 2 {
		t.Fatalf("mainCalls = %d, want 2 (initial overflow + 1 calibrated retry)", gen.mainCalls)
	}
	sawInfo := false
	for _, ev := range got {
		if ev.Type == ui.StreamError {
			t.Fatalf("unexpected raw error surfaced to UI: %+v", ev)
		}
		if ev.Type == ui.StreamInfo && strings.Contains(ev.Text, "limit 1048576") {
			sawInfo = true
		}
	}
	if !sawInfo {
		t.Fatalf("expected StreamInfo naming provider token counts, got %+v", got)
	}
	if mgr.EstimateScale() <= 1.25 {
		t.Fatalf("expected ObserveOverflow to raise EstimateScale above cold-start 1.25, got %v", mgr.EstimateScale())
	}
}
