package agent

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/goal"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

func TestLatestTurnToolImagesCollectsOnlyCurrentTurnInMemory(t *testing.T) {
	t.Parallel()
	runner, err := NewRunner(RunnerConfig{
		Generator: &fakeGenerator{},
		Model:     "test-model",
		WorkDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	defer func() { _ = runner.Close() }()

	oldPNG := []byte{0x89, 'P', 'N', 'G', 1}
	curPNG1 := []byte{0x89, 'P', 'N', 'G', 2}
	curPNG2 := []byte{0x89, 'P', 'N', 'G', 3}

	runner.historyMu.Lock()
	runner.history = []provider.Message{
		{Role: provider.RoleUser, Parts: []provider.Part{{Text: "turn 1"}}},
		{Role: provider.RoleUser, Parts: []provider.Part{{FunctionResponse: &provider.FunctionResponse{
			Name:   "mcp_blender_snap",
			Images: []provider.InlineData{{MIMEType: "image/png", Data: oldPNG}},
		}}}},
		{Role: provider.RoleUser, Parts: []provider.Part{{Text: "[Goal continuation] turn 2"}}},
		{Role: provider.RoleUser, Parts: []provider.Part{{FunctionResponse: &provider.FunctionResponse{
			Name:   "mcp_blender_snap",
			Images: []provider.InlineData{{MIMEType: "image/png", Data: curPNG1}},
		}}}},
		{Role: provider.RoleUser, Parts: []provider.Part{{FunctionResponse: &provider.FunctionResponse{
			Name:   "read_file",
			Images: []provider.InlineData{{MIMEType: "image/png", Data: curPNG2}},
		}}}},
	}
	runner.historyMu.Unlock()

	imgs := runner.latestTurnToolImages(4)
	if len(imgs) != 2 {
		t.Fatalf("expected 2 images from current turn only, got %d", len(imgs))
	}
	if imgs[0].Data[4] != 2 || imgs[1].Data[4] != 3 {
		t.Fatalf("expected chronological current-turn images [2, 3], got [%d, %d]", imgs[0].Data[4], imgs[1].Data[4])
	}
}

func TestGoalStallCircuitBreakerAndContinuationReanchoring(t *testing.T) {
	t.Parallel()
	runner, err := NewRunner(RunnerConfig{
		Generator: &fakeGenerator{},
		Model:     "test-model",
		WorkDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	defer func() { _ = runner.Close() }()

	g := &goal.Goal{
		Objective: "Build UI",
		Status:    goal.StatusActive,
		TurnCount: 3,
		MaxTurns:  25,
		SpecPath:  "docs/plans/build-ui-goal.md",
		Criteria: []goal.Criterion{
			{ID: "c1", Category: goal.CategoryCheck, Description: "tests pass", Verification: "go test", Passed: true},
			{ID: "c2", Category: goal.CategoryVisual, Description: "header centered", Verification: "inspect screenshot", Passed: false},
		},
	}
	runner.SetGoal(g)

	prompt := buildGoalContinuationPrompt(g, "header is still misaligned", true)
	for _, want := range []string{
		"Turn 3/25",
		"docs/plans/build-ui-goal.md",
		"1/2 passed",
		"[c2] (visual) header centered",
		"authoritative acceptance criteria remain locked",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("continuation prompt missing %q:\n%s", want, prompt)
		}
	}

	// Simulate 4 stalled turns (no writes, no criterion progress): still active.
	for i := 0; i < maxGoalStallTurns-1; i++ {
		_, stalled, snap := runner.recordGoalDecision(goal.Decision{Done: false, Reason: "still broken"}, false)
		if stalled || snap.Status != goal.StatusActive {
			t.Fatalf("turn %d prematurely stalled: stalled=%v status=%s", i+1, stalled, snap.Status)
		}
	}

	// A turn with a write resets StallCount to 0.
	_, stalled, snap := runner.recordGoalDecision(goal.Decision{Done: false, Reason: "still broken"}, true)
	if stalled || snap.StallCount != 0 {
		t.Fatalf("expected write turn to reset stall count, got stalled=%v count=%d", stalled, snap.StallCount)
	}

	// Now 5 consecutive stalled turns must pause the goal.
	for i := 0; i < maxGoalStallTurns; i++ {
		_, stalled, snap = runner.recordGoalDecision(goal.Decision{Done: false, Reason: "no change"}, false)
	}
	if !stalled || snap.Status != goal.StatusPaused {
		t.Fatalf("expected stall circuit breaker to pause goal after %d turns, got stalled=%v status=%s", maxGoalStallTurns, stalled, snap.Status)
	}
}

func TestApplyAndClearEvaluatorMaxToolRoundsSetting(t *testing.T) {
	t.Parallel()
	s := &config.Settings{}
	if err := applySettingValue(s, "sagittarius.goal.evaluatorMaxToolRounds", "15"); err != nil {
		t.Fatalf("applySettingValue(15): %v", err)
	}
	if s.Sagittarius == nil || s.Sagittarius.Goal == nil || s.Sagittarius.Goal.EvaluatorMaxToolRounds == nil || *s.Sagittarius.Goal.EvaluatorMaxToolRounds != 15 {
		t.Fatalf("EvaluatorMaxToolRounds not applied: %+v", s.Sagittarius)
	}
	if err := applySettingValue(s, "sagittarius.goal.evaluatorMaxToolRounds", "99"); err == nil {
		t.Fatal("expected out-of-range evaluatorMaxToolRounds=99 to error")
	}
	if err := clearSettingValue(s, "sagittarius.goal.evaluatorMaxToolRounds"); err != nil {
		t.Fatalf("clearSettingValue: %v", err)
	}
	if s.Sagittarius.Goal.EvaluatorMaxToolRounds != nil {
		t.Fatal("EvaluatorMaxToolRounds not cleared")
	}
}

func TestBoundedTailWriterConcurrentAndUTF8Safe(t *testing.T) {
	t.Parallel()
	w := &boundedTailWriter{max: 32}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 50 {
				_, _ = w.Write([]byte("line-✓-世-界\n"))
			}
		})
	}
	wg.Wait()
	out := w.String()
	if !utf8.ValidString(out) {
		t.Fatalf("boundedTailWriter produced invalid UTF-8: %q", out)
	}
	if !strings.HasPrefix(out, "... (earlier output truncated)\n") {
		t.Fatalf("expected truncation prefix, got %q", out)
	}
}

func TestEvaluatorRunnerOmitsRawBase64InJSONLAndSkipsAtMentionExpansion(t *testing.T) {
	t.Parallel()
	workDir := t.TempDir()
	chatsDir := t.TempDir()
	rec := session.NewRecorder(chatsDir, "parent-sess", session.ProjectHash(workDir), "")

	img := image.NewRGBA(image.Rect(0, 0, 12, 8))
	img.Set(0, 0, color.RGBA{R: 200, G: 100, B: 50, A: 255})
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}

	gen := &fakeGenerator{
		batches: [][]provider.StreamResponse{{
			{TextDelta: `{"evidence":["checked image"],"reason":"looks good","done":true}`, Done: true},
		}},
	}
	runner, err := NewRunner(RunnerConfig{
		Generator:       gen,
		Model:           "test-model",
		WorkDir:         workDir,
		ApprovalMode:    ApprovalYolo,
		SessionRecorder: rec,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	defer func() { _ = runner.Close() }()

	g := &goal.Goal{Objective: "Inspect UI", Status: goal.StatusActive, TurnCount: 1, MaxTurns: 5}
	// Include @skill:nonexistent and @../outside.txt in transcript to prove
	// evaluator child skips parent @mention expansion.
	dec, warn, err := runner.runEvaluatorAgent(
		context.Background(),
		g,
		"User:\nchecked @skill:nonexistent and @../outside.txt\n",
		"",
		[]ui.Image{{MIMEType: "image/png", Data: pngBuf.Bytes(), Width: 12, Height: 8}},
	)
	if err != nil {
		t.Fatalf("runEvaluatorAgent failed on @mention transcript or image: %v (warn=%q)", err, warn)
	}
	if !dec.Done {
		t.Fatalf("expected Done=true, got %+v", dec)
	}

	entries, err := os.ReadDir(chatsDir)
	if err != nil {
		t.Fatalf("ReadDir(chatsDir): %v", err)
	}
	foundEvalLog := false
	for _, ent := range entries {
		if !strings.HasSuffix(ent.Name(), ".jsonl") || strings.Contains(ent.Name(), "parent-sess") {
			continue
		}
		foundEvalLog = true
		raw, rErr := os.ReadFile(filepath.Join(chatsDir, ent.Name()))
		if rErr != nil {
			t.Fatalf("ReadFile(%s): %v", ent.Name(), rErr)
		}
		if strings.Contains(string(raw), "iVBOR") {
			t.Fatalf("evaluator JSONL leaked raw base64 PNG bytes:\n%s", string(raw))
		}
	}
	if !foundEvalLog {
		t.Fatal("expected evaluator session JSONL file to be created")
	}
}

func TestPauseResumePreservesInterviewPendingAndTokenBudgetStopsLoop(t *testing.T) {
	t.Parallel()
	runner, err := NewRunner(RunnerConfig{
		Generator: &fakeGenerator{},
		Model:     "test-model",
		WorkDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	defer func() { _ = runner.Close() }()

	app := &App{runner: runner}
	hooks := &appHooks{app: app}
	if err := hooks.StartGoalInterview("Clarify shader pipeline", nil); err != nil {
		t.Fatalf("StartGoalInterview: %v", err)
	}
	if err := hooks.PauseGoal("lunch break"); err != nil {
		t.Fatalf("PauseGoal: %v", err)
	}
	resumePrompt, err := hooks.ResumeGoal("back")
	if err != nil {
		t.Fatalf("ResumeGoal: %v", err)
	}
	if !strings.Contains(resumePrompt, "Continue the discovery interview") || !strings.Contains(resumePrompt, "back") {
		t.Fatalf("unexpected interview resume prompt: %q", resumePrompt)
	}
	if g := runner.Goal(); g == nil || g.Status != goal.StatusInterviewing || !g.InterviewPending {
		t.Fatalf("expected ResumeGoal to restore StatusInterviewing while InterviewPending, got %+v", g)
	}

	// Token budget enforcement transitions active goal to StatusBudgetLimited.
	budget := 500
	runner.SetGoal(&goal.Goal{
		Objective:      "Bounded run",
		Status:         goal.StatusActive,
		MaxTurns:       10,
		TokenBudget:    &budget,
		TokensBaseline: 0,
	})
	runner.metrics.mu.Lock()
	runner.metrics.inputTokens = 600
	runner.metrics.mu.Unlock()

	out := make(chan ui.StreamEvent, 8)
	cont := runner.evaluateGoalTurn(context.Background(), out, "done step", false)
	if cont {
		t.Fatal("expected evaluateGoalTurn to stop when TokenBudget is exceeded")
	}
	if g := runner.Goal(); g == nil || g.Status != goal.StatusBudgetLimited {
		t.Fatalf("expected StatusBudgetLimited after token cap hit, got %+v", g)
	}
}

func TestOuterLoopResetsWroteInTurnAcrossGoalTurns(t *testing.T) {
	t.Parallel()
	workDir := t.TempDir()

	// Turn 1: worker calls write_file (wroteInTurn=true), then ends turn -> evaluator says not done.
	// Turns 2..6 (5 turns): worker replies without writing -> evaluator says not done.
	// Without resetting wroteInTurn on continue outerLoop, the loop would run to MaxTurns=20.
	batches := [][]provider.StreamResponse{
		// Turn 1 worker round 0: write a file
		{{
			ToolCalls: []provider.ToolCall{{
				ID:   "w1",
				Name: "write_file",
				Args: map[string]any{"file_path": "hello.txt", "content": "v1"},
			}},
			Done: true,
		}},
		// Turn 1 worker round 1: finish turn
		{{TextDelta: "wrote v1", Done: true}},
		// Turn 1 evaluator
		{{TextDelta: `{"evidence":["checked"],"reason":"not finished","done":false}`, Done: true}},
	}
	for range maxGoalStallTurns {
		batches = append(batches,
			[]provider.StreamResponse{{TextDelta: "thinking with no writes", Done: true}},
			[]provider.StreamResponse{{TextDelta: `{"evidence":["none"],"reason":"still stuck","done":false}`, Done: true}},
		)
	}

	runner, err := NewRunner(RunnerConfig{
		Generator:    &fakeGenerator{batches: batches},
		Model:        "test-model",
		WorkDir:      workDir,
		ApprovalMode: ApprovalYolo,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	defer func() { _ = runner.Close() }()

	runner.SetGoal(&goal.Goal{
		Objective: "Complete feature",
		Status:    goal.StatusActive,
		MaxTurns:  20,
	})

	if err := runner.RunHeadless(context.Background(), "start goal", nil); err != nil {
		t.Fatalf("RunHeadless: %v", err)
	}
	g := runner.Goal()
	if g == nil || g.Status != goal.StatusPaused {
		t.Fatalf("expected outerLoop stall circuit breaker to pause goal after 1 write turn + %d stalled turns, got %+v", maxGoalStallTurns, g)
	}
	if g.TurnCount != 1+maxGoalStallTurns {
		t.Fatalf("TurnCount = %d, want %d", g.TurnCount, 1+maxGoalStallTurns)
	}
}

type failingGenerator struct {
	err error
}

func (f *failingGenerator) GenerateContentStream(context.Context, *provider.GenerateRequest) (<-chan provider.StreamResponse, error) {
	return nil, f.err
}

func TestGoalEvaluatorTimeoutPausesWithActionableOptions(t *testing.T) {
	t.Parallel()
	runner, err := NewRunner(RunnerConfig{
		Generator: &failingGenerator{err: context.DeadlineExceeded},
		Model:     "test-model",
		WorkDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	defer func() { _ = runner.Close() }()

	runner.SetGoal(&goal.Goal{
		Objective: "Finish Phase 1",
		Status:    goal.StatusActive,
		MaxTurns:  10,
	})

	out := make(chan ui.StreamEvent, 16)
	cont := runner.evaluateGoalTurn(context.Background(), out, "all done", true)
	close(out)
	if cont {
		t.Fatal("expected evaluateGoalTurn to stop on DeadlineExceeded")
	}

	g := runner.Goal()
	if g == nil || g.Status != goal.StatusPaused {
		t.Fatalf("expected goal to auto-pause on evaluator timeout, got %+v", g)
	}

	var errText string
	for ev := range out {
		if ev.Type == ui.StreamError && ev.Err != nil {
			errText = ev.Err.Error()
		}
	}
	for _, want := range []string{"/goal resume", "/goal done", "/goal clear", "sagittarius.goal.evaluatorTimeout"} {
		if !strings.Contains(errText, want) {
			t.Errorf("error message %q missing %q", errText, want)
		}
	}

	// Verify /goal resume produces a continuation prompt instructing not to redo completed work.
	app := &App{runner: runner}
	hooks := &appHooks{app: app}
	prompt, resumeErr := hooks.ResumeGoal("")
	if resumeErr != nil {
		t.Fatalf("ResumeGoal: %v", resumeErr)
	}
	if !strings.Contains(prompt, "do not redo finished work") {
		t.Errorf("resume prompt missing anti-redo guidance:\n%s", prompt)
	}
}

func TestGoalOneAndDoneHidesCompletedBadgeAndAutoPausesOnStreamError(t *testing.T) {
	t.Parallel()
	runner, err := NewRunner(RunnerConfig{
		Generator: &failingGenerator{err: context.Canceled},
		Model:     "test-model",
		WorkDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	defer func() { _ = runner.Close() }()

	app := &App{runner: runner}
	runner.SetGoal(&goal.Goal{
		Objective: "Build castle",
		Status:    goal.StatusActive,
		MaxTurns:  5,
	})

	// Interrupted RunTurn auto-pauses the goal so normal chat isn't hijacked.
	_ = runner.RunHeadless(context.Background(), "start", nil)
	if g := runner.Goal(); g == nil || g.Status != goal.StatusPaused {
		t.Fatalf("expected interrupted turn to auto-pause active goal, got %+v", g)
	}
	if got := app.ComposerStatus().GoalStatusText; !strings.Contains(got, "paused") {
		t.Fatalf("ComposerStatus().GoalStatusText = %q, want paused badge", got)
	}

	// Once complete, the badge disappears (one-and-done).
	runner.SetGoal(&goal.Goal{
		Objective: "Build castle",
		Status:    goal.StatusComplete,
		TurnCount: 2,
		MaxTurns:  5,
	})
	cs := app.ComposerStatus()
	if cs.GoalActive || cs.GoalStatusText != "" || cs.GoalReason != "" {
		t.Fatalf("expected completed goal badge to hide, got GoalActive=%v GoalStatusText=%q GoalReason=%q", cs.GoalActive, cs.GoalStatusText, cs.GoalReason)
	}
}

func TestComposerStatusGoalReason(t *testing.T) {
	t.Parallel()

	runner, err := NewRunner(RunnerConfig{
		Generator: &fakeGenerator{},
		Model:     "test-model",
		WorkDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	defer func() { _ = runner.Close() }()
	app := &App{runner: runner}

	longReason := strings.Repeat("x", maxGoalStatusReasonRunes+50)
	cases := []struct {
		name       string
		lastReason string
		note       string
		want       string
	}{
		{
			name:       "evaluator error only",
			lastReason: "evaluator failed: malformed tool call",
			want:       "evaluator failed: malformed tool call",
		},
		{
			name: "note only",
			note: "Canceled — run '/goal resume' to continue",
			want: "Canceled — run '/goal resume' to continue",
		},
		{
			name:       "distinct reason and note combined",
			lastReason: "missing tests",
			note:       "Paused by user",
			want:       "missing tests\nPaused by user",
		},
		{
			name:       "identical reason and note deduplicated",
			lastReason: "same text",
			note:       "same text",
			want:       "same text",
		},
		{
			name:       "long reason truncated cleanly",
			lastReason: longReason,
			want:       strings.Repeat("x", maxGoalStatusReasonRunes-1) + "…",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner.SetGoal(&goal.Goal{
				Objective:  "test objective",
				Status:     goal.StatusPaused,
				TurnCount:  1,
				MaxTurns:   10,
				LastReason: tc.lastReason,
				Note:       tc.note,
			})
			if got := app.ComposerStatus().GoalReason; got != tc.want {
				t.Fatalf("ComposerStatus().GoalReason = %q (len %d), want %q (len %d)", got, len([]rune(got)), tc.want, len([]rune(tc.want)))
			}
		})
	}
}
