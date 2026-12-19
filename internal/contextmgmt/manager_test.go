package contextmgmt

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
)

// maskableHistory returns a history whose first entry is a bulky, non-exempt
// tool output (above the protection-window floor) and whose latest turn is a
// protected user message.
func maskableHistory() []Message {
	return []Message{
		outMsg("read_file", strings.Repeat("data ", 4_000)), // ~20000 chars ≈ 5000 tokens
		textEntry("user", "what did that file say?"),
	}
}

func enabledMaskingManager(t *testing.T, enabled bool) *Manager {
	t.Helper()
	return NewManager(ManagerConfig{
		Enabled:                  enabled,
		ContextLimit:             20_000,
		MaskingEnabled:           true,
		MaskingProtectLatestTurn: true,
		OutputDir:                t.TempDir(),
	})
}

func TestManagerMaskingAppliedOnOpenAIChat(t *testing.T) {
	t.Parallel()
	history := maskableHistory()
	before := EstimateTokens(flattenParts(history))

	m := enabledMaskingManager(t, true)
	got, err := m.PrepareTurn(context.Background(), cloneHistory(history), 0)
	if err != nil {
		t.Fatalf("PrepareTurn: %v", err)
	}

	after := EstimateTokens(flattenParts(got))
	if after >= before {
		t.Fatalf("expected masking to reduce tokens: before=%d after=%d", before, after)
	}
	if !historyContains(got, "Earlier tool output compacted to save context.") {
		t.Fatalf("expected a masked marker in history, got %+v", got)
	}
	if historyContains(got, ToolOutputsDir) {
		t.Fatalf("masked marker must not dangle an unreadable temp path: %+v", got)
	}
}

func TestManagerMaskingNotAppliedWhenDisabled(t *testing.T) {
	t.Parallel()
	// A disabled manager models the gemini-native and openai-responses paths,
	// which the agent constructs as nil/disabled (AD-014/AD-015): a pure
	// pass-through with no masking or compression.
	history := maskableHistory()
	before := EstimateTokens(flattenParts(history))

	m := enabledMaskingManager(t, false)
	got, err := m.PrepareTurn(context.Background(), cloneHistory(history), 0)
	if err != nil {
		t.Fatalf("PrepareTurn: %v", err)
	}

	after := EstimateTokens(flattenParts(got))
	if after != before {
		t.Fatalf("disabled manager must not change tokens: before=%d after=%d", before, after)
	}
	if len(got) != len(history) {
		t.Fatalf("disabled manager must not change history length: got %d want %d", len(got), len(history))
	}
}

func TestManagerLatchesFailedCompression(t *testing.T) {
	t.Parallel()
	// A summarizer that always inflates the token count. The first non-forced
	// compression must latch hasFailedCompression so subsequent non-forced turns
	// skip re-summarization entirely (truncation only), matching the fork.
	q := &queuedSummarizer{responses: []string{"x", strings.Repeat("a", 8_000), "x", strings.Repeat("a", 8_000)}}
	history := []Message{
		msg("user", strings.Repeat("alpha ", 8)),
		msg("model", strings.Repeat("beta ", 8)),
		msg("user", strings.Repeat("gamma ", 8)),
		msg("model", strings.Repeat("delta ", 8)),
	}

	m := NewManager(ManagerConfig{
		Enabled:              true,
		ContextLimit:         50, // threshold 0.4 -> fires at 20 tokens; history is larger
		CompressionThreshold: 0.4,
		PreserveFraction:     0.3,
		Summarize:            q.fn,
	})

	if _, err := m.PrepareTurn(context.Background(), cloneHistory(history), 0); err != nil {
		t.Fatalf("first PrepareTurn: %v", err)
	}
	if !m.hasFailedCompression {
		t.Fatal("expected hasFailedCompression to latch after an inflated summary")
	}
	if len(q.calls) == 0 {
		t.Fatal("expected summarizer to run on the first turn")
	}
	firstCalls := len(q.calls)

	if _, err := m.PrepareTurn(context.Background(), cloneHistory(history), 1); err != nil {
		t.Fatalf("second PrepareTurn: %v", err)
	}
	if len(q.calls) != firstCalls {
		t.Fatalf("summarizer calls after second turn = %d, want %d (no re-summarization)", len(q.calls), firstCalls)
	}
}

// ejectionHistory places a bulky write_file call in an ejectable position
// (after the leading entries, before the protected latest turn).
func ejectionHistory() []Message {
	return []Message{
		textEntry("user", "lead 1"),
		textEntry("model", "lead 2"),
		writeFileCall("/big.ts", bigContent()),
		textEntry("model", "wrote it"),
		textEntry("user", "now make another file"),
		textEntry("model", "latest"),
	}
}

func ejectionManager(contextLimit int) *Manager {
	return NewManager(ManagerConfig{
		Enabled:                  true,
		ContextLimit:             contextLimit,
		EjectionEnabled:          true,
		EjectionMinAgeTurns:      1,
		EjectionMinTokensPerCall: 100,
		WriteFileToolName:        writeFileTool,
	})
}

// TestManagerEjectionUnderPressureLeavesNoCopyableMarker is the regression for
// the write_file rejection loop (AD-067): when ejection fires under budget
// pressure it must drop the content arg entirely, leaving no marker string the
// model could copy into its next write_file call.
func TestManagerEjectionUnderPressureLeavesNoCopyableMarker(t *testing.T) {
	t.Parallel()
	history := ejectionHistory()
	// Small limit so historyTokens >= 0.6*limit -> ejection fires.
	m := ejectionManager(200)
	got, err := m.PrepareTurn(context.Background(), cloneHistory(history), 3)
	if err != nil {
		t.Fatalf("PrepareTurn: %v", err)
	}
	// The write_file call's content arg must be gone.
	if _, present := got[2].Parts[0].FunctionCall.Args["content"]; present {
		t.Errorf("content arg still present after ejection; want it dropped")
	}
	// No copyable marker anywhere in the outbound history.
	for _, bad := range []string{"[sagittarius omitted", "<file_written", "omitted write_file content"} {
		if historyContains(got, bad) {
			t.Errorf("outbound history contains copyable marker %q", bad)
		}
	}
}

// TestManagerEjectionSkippedWithHeadroom proves Fix A: with plenty of context
// budget, ejection does not fire and the model keeps its written content.
func TestManagerEjectionSkippedWithHeadroom(t *testing.T) {
	t.Parallel()
	history := ejectionHistory()
	m := ejectionManager(1_000_000) // 0.6*1e6 >> history tokens -> no ejection
	got, err := m.PrepareTurn(context.Background(), cloneHistory(history), 3)
	if err != nil {
		t.Fatalf("PrepareTurn: %v", err)
	}
	if callContent(got[2]) != bigContent() {
		t.Errorf("write_file content was ejected despite headroom; want it preserved")
	}
}

func TestManagerBudgetLimitUsesSafetyFactor(t *testing.T) {
	t.Parallel()
	m := NewManager(ManagerConfig{Enabled: true, ContextLimit: 1000})
	if m.ContextLimit() != 1000 {
		t.Fatalf("ContextLimit = %d, want 1000", m.ContextLimit())
	}
	if got := m.BudgetLimit(); got != 850 {
		t.Fatalf("BudgetLimit = %d, want 850", got)
	}
	m.cfg.EstimateSafetyFactor = 0.5
	if got := m.BudgetLimit(); got != 500 {
		t.Fatalf("BudgetLimit with 0.5 = %d, want 500", got)
	}
}

// TestManagerContextLimitFollowsLiveModel proves the window is re-resolved on
// every read. A manager outlives a model switch, so a limit captured at
// construction is how a large-window conversation reached a small-window model
// with the wrong budget.
func TestManagerContextLimitFollowsLiveModel(t *testing.T) {
	t.Parallel()
	limit := 262_144
	m := NewManager(ManagerConfig{
		Enabled:        true,
		ContextLimit:   limit,
		ContextLimitFn: func() int { return limit },
	})
	if got := m.ContextLimit(); got != 262_144 {
		t.Fatalf("ContextLimit = %d, want 262144", got)
	}
	limit = 131_000
	if got := m.ContextLimit(); got != 131_000 {
		t.Fatalf("ContextLimit after model switch = %d, want 131000", got)
	}
	if got := m.BudgetLimit(); got != 111_350 {
		t.Fatalf("BudgetLimit after model switch = %d, want 111350", got)
	}
}

// TestManagerContextLimitFallsBackToSeed pins the fallback: a resolver that
// cannot determine a window (unknown model, nil model accessor) must not
// disable the defenses by reporting 0.
func TestManagerContextLimitFallsBackToSeed(t *testing.T) {
	t.Parallel()
	cases := map[string]func() int{
		"nil fn":   nil,
		"zero":     func() int { return 0 },
		"negative": func() int { return -1 },
	}
	for name, fn := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := NewManager(ManagerConfig{Enabled: true, ContextLimit: 32_768, ContextLimitFn: fn})
			if got := m.ContextLimit(); got != 32_768 {
				t.Fatalf("ContextLimit = %d, want 32768", got)
			}
		})
	}
}

func TestManagerLatchesSummarizerError(t *testing.T) {
	t.Parallel()
	calls := 0
	summarize := func(ctx context.Context, contents []Message, systemInstruction string) (string, error) {
		calls++
		return "", fmt.Errorf("gemini api error (400 INVALID_ARGUMENT): exceeds 1048576")
	}
	history := []Message{
		msg("user", strings.Repeat("alpha ", 8)),
		msg("model", strings.Repeat("beta ", 8)),
		msg("user", strings.Repeat("gamma ", 8)),
		msg("model", strings.Repeat("delta ", 8)),
	}
	m := NewManager(ManagerConfig{
		Enabled:              true,
		ContextLimit:         50,
		CompressionThreshold: 0.4,
		PreserveFraction:     0.3,
		Summarize:            summarize,
	})
	if _, err := m.PrepareTurn(context.Background(), cloneHistory(history), 0); err == nil {
		t.Fatal("expected summarizer error")
	}
	if !m.hasFailedCompression {
		t.Fatal("expected hasFailedCompression to latch after a provider error")
	}
	firstCalls := calls
	if _, err := m.PrepareTurn(context.Background(), cloneHistory(history), 1); err != nil {
		t.Fatalf("second PrepareTurn: %v", err)
	}
	if calls != firstCalls {
		t.Fatalf("summarizer calls after latch = %d, want %d (truncation only)", calls, firstCalls)
	}
	m.ResetCompressionFailure()
	if m.hasFailedCompression {
		t.Fatal("ResetCompressionFailure left the latch set")
	}
}

func TestManagerNilIsPassThrough(t *testing.T) {
	t.Parallel()
	var m *Manager
	history := maskableHistory()
	got, err := m.PrepareTurn(context.Background(), history, 0)
	if err != nil {
		t.Fatalf("nil manager PrepareTurn: %v", err)
	}
	if len(got) != len(history) {
		t.Fatalf("nil manager must pass history through unchanged")
	}
}

func TestManagerLatchesEmptySummary(t *testing.T) {
	t.Parallel()
	// When summarizer returns an empty summary (e.g. thinking-only model),
	// the compression status is CompressionFailedEmptySummary and must latch.
	calls := 0
	summarize := func(ctx context.Context, contents []Message, systemInstruction string) (string, error) {
		calls++
		return "<scratchpad>thinking</scratchpad>", nil // extractSnapshot yields empty summary
	}
	history := []Message{
		msg("user", strings.Repeat("alpha ", 10)),
		msg("model", strings.Repeat("beta ", 10)),
		msg("user", strings.Repeat("gamma ", 10)),
		msg("model", strings.Repeat("delta ", 10)),
	}
	m := NewManager(ManagerConfig{
		Enabled:              true,
		ContextLimit:         50,
		CompressionThreshold: 0.4,
		PreserveFraction:     0.3,
		Summarize:            summarize,
	})
	if _, err := m.PrepareTurn(context.Background(), cloneHistory(history), 0); err != nil {
		t.Fatalf("PrepareTurn: %v", err)
	}
	if !m.hasFailedCompression {
		t.Fatal("expected hasFailedCompression to latch on empty summary")
	}
}

func TestManagerLatchesSub10PercentReduction(t *testing.T) {
	t.Parallel()
	// OpenCode's loop guard: a compression that succeeds but achieves <10% reduction
	// must latch hasFailedCompression to prevent burning summarizer calls repeatedly.
	history := []Message{
		msg("user", strings.Repeat("alpha ", 10)),
		msg("model", strings.Repeat("beta ", 10)),
		msg("user", strings.Repeat("gamma ", 10)),
		msg("model", strings.Repeat("delta ", 10)),
	}
	origTok := EstimateTokens(flattenParts(history))
	// Return a summary that is barely smaller (95% of original tokens -> only 5% reduction).
	hugeSummary := "<state_snapshot>" + strings.Repeat("a", int(float64(origTok*4)*0.95)) + "</state_snapshot>"
	q := &queuedSummarizer{responses: []string{hugeSummary}}

	m := NewManager(ManagerConfig{
		Enabled:              true,
		ContextLimit:         origTok * 2,
		CompressionThreshold: 0.4,
		PreserveFraction:     0.2,
		Summarize:            q.fn,
	})
	if _, err := m.PrepareTurn(context.Background(), cloneHistory(history), 0); err != nil {
		t.Fatalf("PrepareTurn: %v", err)
	}
	if !m.hasFailedCompression {
		t.Fatal("expected hasFailedCompression to latch when compression achieves <10% reduction")
	}
}

func TestManagerLatchesRespectedByBudgetTriggered(t *testing.T) {
	t.Parallel()
	// A proactive budget-triggered compression (BudgetTriggered: true) must respect
	// the failure latch and not invoke the summarizer when a prior failure occurred.
	calls := 0
	summarize := func(ctx context.Context, contents []Message, systemInstruction string) (string, error) {
		calls++
		return "<state_snapshot>ok</state_snapshot>", nil
	}
	history := []Message{
		msg("user", strings.Repeat("alpha ", 20)),
		msg("model", strings.Repeat("beta ", 20)),
	}
	m := NewManager(ManagerConfig{
		Enabled:                true,
		ContextLimit:           100,
		BudgetEnabled:          true,
		ProactiveCompressAt:    0.3, // triggers budget compression
		ReservedResponseTokens: 20,
		Summarize:              summarize,
	})
	m.hasFailedCompression = true // latch already set

	got, err := m.PrepareTurn(context.Background(), cloneHistory(history), 0)
	if err != nil {
		t.Fatalf("PrepareTurn: %v", err)
	}
	if calls != 0 {
		t.Fatalf("summarizer called %d times; want 0 (budget-triggered must respect latch)", calls)
	}
	_ = got
}

func TestManagerConcurrentResetVsPrepare(t *testing.T) {
	t.Parallel()
	// Race check: ResetCompressionFailure from UI thread vs PrepareTurn on runner thread.
	q := &queuedSummarizer{responses: []string{"<state_snapshot>summary</state_snapshot>"}}
	history := []Message{
		msg("user", "hello"),
		msg("model", "world"),
	}
	m := NewManager(ManagerConfig{
		Enabled:              true,
		ContextLimit:         100,
		CompressionThreshold: 0.1,
		Summarize:            q.fn,
	})

	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			m.ResetCompressionFailure()
		}
	}()

	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			_, _ = m.PrepareTurn(context.Background(), cloneHistory(history), i)
		}
	}()

	wg.Wait()
}

func TestManagerMessageBudget(t *testing.T) {
	t.Parallel()
	m := NewManager(ManagerConfig{
		Enabled:                true,
		ContextLimit:           1000,
		EstimateSafetyFactor:   0.85, // budget limit = 850
		ReservedResponseTokens: 200,
	})

	// Normal overhead: 850 - 150 - 200 = 500
	if got := m.MessageBudget(150); got != 500 {
		t.Errorf("MessageBudget(150) = %d, want 500", got)
	}

	// Overhead exceeds budget: 850 - 700 - 200 = -50 -> clamped to 1
	if got := m.MessageBudget(700); got != 1 {
		t.Errorf("MessageBudget(700) = %d, want 1 (clamped)", got)
	}

	// Nil / disabled manager returns 0
	var nilMgr *Manager
	if got := nilMgr.MessageBudget(100); got != 0 {
		t.Errorf("nilMgr.MessageBudget = %d, want 0", got)
	}
}

func TestManagerCalibrationAndDynamicReservedTokens(t *testing.T) {
	t.Parallel()

	reserved := 128_000
	coldScale := 1.5
	m := NewManager(ManagerConfig{
		Enabled:                  true,
		ContextLimit:             1_000_000,
		EstimateSafetyFactor:     0.85,
		ReservedResponseTokensFn: func() int { return reserved },
		DefaultEstimateScaleFn:   func() float64 { return coldScale },
	})

	// MessageBudget subtracts dynamic ReservedResponseTokens (128k).
	if got := m.MessageBudget(10_000); got != 712_000 {
		t.Fatalf("MessageBudget = %d, want 712000 (850000 - 10000 - 128000)", got)
	}
	reserved = 32_000
	if got := m.MessageBudget(10_000); got != 808_000 {
		t.Fatalf("MessageBudget after model switch = %d, want 808000", got)
	}

	// Cold start scales chars/4 by 1.5x. 4000 ASCII chars = 1000 raw -> 1500 scaled.
	sample := []Part{{Text: strings.Repeat("a", 4000)}}
	if got := m.EstimateTokens(sample); got != 1500 {
		t.Fatalf("cold-start EstimateTokens = %d, want 1500", got)
	}
	if got := m.EstimateOverhead(strings.Repeat("b", 400), nil); got != 150 {
		t.Fatalf("cold-start EstimateOverhead = %d, want 150", got)
	}

	// Small samples (< 1000 raw) are ignored and leave cold-start scale intact.
	m.ObserveUsage(500, 1200)
	if got := m.EstimateTokens(sample); got != 1500 {
		t.Fatalf("small sample should not alter scale; got %d, want 1500", got)
	}

	// First real sample snaps calibration: ratio = 2000 / 1000 = 2.0.
	m.ObserveUsage(1000, 2000)
	if got := m.EstimateTokens(sample); got != 2000 {
		t.Fatalf("post-first-sample EstimateTokens = %d, want 2000", got)
	}

	// Subsequent sample blends via EMA (alpha = 0.5): 0.5*1.2 + 0.5*2.0 = 1.6.
	m.ObserveUsage(1000, 1200)
	if got := m.EstimateTokens(sample); got != 1600 {
		t.Fatalf("post-EMA EstimateTokens = %d, want 1600", got)
	}

	// Extreme ratios clamp to [1.0, 2.5].
	m.ResetCalibration()
	m.ObserveUsage(1000, 9999)
	if got := m.EstimateTokens(sample); got != 2500 {
		t.Fatalf("upper clamp EstimateTokens = %d, want 2500 (2.5x)", got)
	}
	m.ResetCalibration()
	m.ObserveUsage(1000, 400)
	if got := m.EstimateTokens(sample); got != 1000 {
		t.Fatalf("lower clamp EstimateTokens = %d, want 1000 (1.0x)", got)
	}

	// ResetCalibration restores DefaultEstimateScaleFn for the new model.
	coldScale = 1.0
	m.ResetCalibration()
	if got := m.EstimateTokens(sample); got != 1000 {
		t.Fatalf("after reset EstimateTokens = %d, want 1000", got)
	}

	// SeedCalibration sets scale directly and survives until ObserveUsage updates it.
	m.SeedCalibration(1.4)
	if got := m.EstimateTokens(sample); got != 1400 {
		t.Fatalf("seeded EstimateTokens = %d, want 1400", got)
	}

	// ObserveOverflow jumps immediately without EMA damping and never lowers scale.
	m.ObserveOverflow(1000, 1800)
	if got := m.EstimateTokens(sample); got != 1800 {
		t.Fatalf("post-overflow EstimateTokens = %d, want 1800", got)
	}
	m.ObserveOverflow(1000, 1200)
	if got := m.EstimateTokens(sample); got != 1800 {
		t.Fatalf("lower overflow sample must not reduce scale; got %d, want 1800", got)
	}
}

func TestManagerIncludesRequestOverheadInCompressionTrigger(t *testing.T) {
	t.Parallel()

	// BudgetLimit = 10,000 * 1.0 = 10,000. CompressionThreshold = 0.5 (5,000 tokens).
	// History alone is ~4,500 tokens (< 5,000), so without RequestOverheadFn it
	// would not compress. Adding 1,000 tokens of system+tools overhead pushes
	// total prompt tokens to ~5,500 (>= 5,000) and triggers compression.
	history := []Message{
		msg("user", strings.Repeat("a", 8_000)),  // 2,000 tokens
		msg("model", strings.Repeat("b", 8_000)), // 2,000 tokens
		msg("user", strings.Repeat("c", 2_000)),  // 500 tokens
	}

	qNoOverhead := &queuedSummarizer{responses: []string{"<state_snapshot>s</state_snapshot>", "<state_snapshot>s</state_snapshot>"}}
	mNoOverhead := NewManager(ManagerConfig{
		Enabled:              true,
		ContextLimit:         10_000,
		EstimateSafetyFactor: 1.0,
		CompressionThreshold: 0.5,
		Summarize:            qNoOverhead.fn,
	})
	_, repNo, err := mNoOverhead.PrepareTurnWithReport(context.Background(), cloneHistory(history), 0)
	if err != nil {
		t.Fatalf("PrepareTurnWithReport without overhead: %v", err)
	}
	if repNo.Compressed {
		t.Fatal("expected no compression when history alone is below threshold")
	}

	qWithOverhead := &queuedSummarizer{responses: []string{"<state_snapshot>s</state_snapshot>", "<state_snapshot>s</state_snapshot>"}}
	mWithOverhead := NewManager(ManagerConfig{
		Enabled:              true,
		ContextLimit:         10_000,
		EstimateSafetyFactor: 1.0,
		CompressionThreshold: 0.5,
		RequestOverheadFn:    func() int { return 1_000 },
		Summarize:            qWithOverhead.fn,
	})
	_, repWith, err := mWithOverhead.PrepareTurnWithReport(context.Background(), cloneHistory(history), 0)
	if err != nil {
		t.Fatalf("PrepareTurnWithReport with overhead: %v", err)
	}
	if !repWith.Compressed {
		t.Fatal("expected compression when history + request overhead exceeds threshold")
	}
	if repWith.CompressionInfo.Summary != "<state_snapshot>s</state_snapshot>" {
		t.Fatalf("CompressionInfo.Summary = %q", repWith.CompressionInfo.Summary)
	}
}
