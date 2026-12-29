package agent

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/goal"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

func TestNewRunnerPreservesGoalTurnCountAndNormalizesOrphanedActive(t *testing.T) {
	t.Parallel()
	snap := &goal.Snapshot{
		Objective: "Ship v1",
		Status:    string(goal.StatusActive),
		TurnCount: 7,
		MaxTurns:  25,
	}
	r, err := NewRunner(RunnerConfig{
		WorkDir:     t.TempDir(),
		Model:       "test-model",
		InitialGoal: snap,
		Generator:   &staticGenerator{},
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	g := r.Goal()
	if g == nil {
		t.Fatal("expected restored goal")
	}
	if g.TurnCount != 7 {
		t.Fatalf("TurnCount = %d, want 7", g.TurnCount)
	}
	if g.Status != goal.StatusPaused {
		t.Fatalf("Status = %q, want %q for orphaned active goal on cold reload", g.Status, goal.StatusPaused)
	}
}

func TestGoalClearSurvivesColdReload(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	rec := session.NewRecorder(dir, "sess-goal-clear", "proj-hash", "test")
	if err := rec.SetGoal(&goal.Snapshot{
		Objective: "Temporary objective",
		Status:    string(goal.StatusActive),
		TurnCount: 2,
		MaxTurns:  10,
	}); err != nil {
		t.Fatalf("SetGoal: %v", err)
	}
	if err := rec.SetGoal(nil); err != nil {
		t.Fatalf("SetGoal(nil): %v", err)
	}
	fp := rec.LiveFilePath()

	conv, err := session.LoadSession(fp)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if conv.Goal != nil {
		t.Fatalf("expected cleared goal after reload, got %+v", conv.Goal)
	}
}

func TestTeamSnapshotPauseAndPendingResultsRoundTrip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	rec := session.NewRecorder(dir, "sess-team-pause", "proj-hash", "test")
	rec.RecordUserMessage("coordinate project")
	active := true
	if err := rec.SetTeamState(&session.TeamSnapshot{
		TeamID:          "team-1",
		Active:          &active,
		MemberTurnsUsed: 12,
		MemberSessionIDs: []string{
			"mem-1",
		},
		Members: []session.TeamMemberSnapshot{
			{
				SessionID: "mem-1",
				Name:      "lead-coder",
				PendingQuestion: &session.TeamQuestionSnapshot{
					Question: "Use option A or B?",
					Options:  []string{"A", "B"},
				},
			},
		},
		Pause: &session.TeamPauseSnapshot{
			PausedAt:      "2026-12-28T10:00:00Z",
			DaemonBootID:  "boot-abc",
			WroteInTurn:   true,
			WasGoalActive: true,
			WasMidTurn:    true,
			Note:          "rebooting",
		},
		PendingResults: []session.TeamPendingResultSnapshot{
			{
				MemberSessionID: "mem-1",
				MemberName:      "lead-coder",
				Outcome:         "done",
				ChangedFiles:    []string{"main.go"},
			},
		},
	}); err != nil {
		t.Fatalf("SetTeamState: %v", err)
	}
	fp := rec.LiveFilePath()

	conv, err := session.LoadSession(fp)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if conv.TeamState == nil || conv.TeamState.Pause == nil {
		t.Fatalf("expected persisted Pause snapshot, got %+v", conv.TeamState)
	}
	if conv.TeamState.MemberTurnsUsed != 12 || !conv.TeamState.Pause.WroteInTurn || conv.TeamState.Pause.DaemonBootID != "boot-abc" {
		t.Fatalf("unexpected TeamState: %+v", conv.TeamState)
	}
	if len(conv.TeamState.PendingResults) != 1 || conv.TeamState.PendingResults[0].MemberName != "lead-coder" {
		t.Fatalf("unexpected PendingResults: %+v", conv.TeamState.PendingResults)
	}
	if len(conv.TeamState.Members) != 1 || conv.TeamState.Members[0].PendingQuestion == nil || conv.TeamState.Members[0].PendingQuestion.Question != "Use option A or B?" {
		t.Fatalf("unexpected PendingQuestion: %+v", conv.TeamState.Members)
	}

	infos, err := session.ListSessions(filepath.Dir(fp), "")
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(infos) != 1 || !infos[0].IsPaused || !infos[0].IsTeamLead {
		t.Fatalf("expected SessionInfo.IsPaused=true, got %+v", infos)
	}

	// Clearing Pause via a subsequent SetTeamState($set) must clear IsPaused on reload.
	if err := rec.SetTeamState(&session.TeamSnapshot{
		TeamID:           "team-1",
		Active:           &active,
		MemberTurnsUsed:  12,
		MemberSessionIDs: []string{"mem-1"},
		Pause:            nil,
		PendingResults:   nil,
	}); err != nil {
		t.Fatalf("SetTeamState(clear pause): %v", err)
	}
	convCleared, err := session.LoadSession(fp)
	if err != nil {
		t.Fatalf("LoadSession(after clear): %v", err)
	}
	if convCleared.TeamState == nil || convCleared.TeamState.Pause != nil || len(convCleared.TeamState.PendingResults) != 0 {
		t.Fatalf("expected cleared Pause and PendingResults, got %+v", convCleared.TeamState)
	}
	infosCleared, err := session.ListSessions(filepath.Dir(fp), "")
	if err != nil {
		t.Fatalf("ListSessions(after clear): %v", err)
	}
	if len(infosCleared) != 1 || infosCleared[0].IsPaused {
		t.Fatalf("expected SessionInfo.IsPaused=false after clear, got %+v", infosCleared)
	}
}

func TestBuildPausedResumePromptIncludesRestartAndPendingResults(t *testing.T) {
	t.Parallel()
	g := &goal.Goal{
		Objective: "Finish Wave 1",
		Status:    goal.StatusActive,
		TurnCount: 4,
		MaxTurns:  20,
	}
	prompt := BuildPausedResumePrompt(
		&session.TeamPauseSnapshot{WasMidTurn: true, WroteInTurn: true},
		g,
		true,
		[]session.TeamPendingResultSnapshot{
			{MemberName: "lead-coder", Outcome: "done", ChangedFiles: []string{"combat.luau"}, Response: "Done"},
		},
		"focus on QA next",
	)
	for _, want := range []string{
		"restarted while paused",
		"lead-coder: done (1 changed file(s): combat.luau)",
		"Active /goal (Turn 4/20): Finish Wave 1",
		"focus on QA next",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q:\n%s", want, prompt)
		}
	}
}

type staticGenerator struct{}

func (s *staticGenerator) GenerateContentStream(_ context.Context, _ *provider.GenerateRequest) (<-chan provider.StreamResponse, error) {
	ch := make(chan provider.StreamResponse, 1)
	ch <- provider.StreamResponse{TextDelta: "ok", Done: true}
	close(ch)
	return ch, nil
}

func TestRunnerPauseParksAfterToolRound(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var r *Runner
	calls := 0
	gen := &funcGenerator{fn: func(_ context.Context, _ *provider.GenerateRequest) (<-chan provider.StreamResponse, error) {
		calls++
		ch := make(chan provider.StreamResponse, 1)
		ch <- provider.StreamResponse{
			ToolCalls: []provider.ToolCall{{ID: "c1", Name: "trigger_pause", Args: map[string]any{}}},
			Done:      true,
		}
		close(ch)
		return ch, nil
	}}
	var err error
	r, err = NewRunner(RunnerConfig{
		WorkDir:      dir,
		Model:        "test-model",
		Generator:    gen,
		ApprovalMode: ApprovalYolo,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	r.Registry().Register(&pauseTriggerTool{onRun: func() {
		r.RequestPause("time to reboot")
	}})
	drained := false
	r.SetPauseDrainHook(func(_ context.Context, _ func(ui.StreamEvent)) error {
		drained = true
		return nil
	})
	r.SetGoal(&goal.Goal{Objective: "Long run", Status: goal.StatusActive, TurnCount: 2, MaxTurns: 10})

	ch, err := r.RunTurn(context.Background(), "start")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	for range ch {
	}

	if calls != 1 {
		t.Fatalf("expected exactly 1 LLM round before parking, got %d", calls)
	}
	if !drained {
		t.Fatal("expected pauseDrainHook to run before parking")
	}
	out := r.LastTurnPauseOutcome()
	if !out.Paused || !out.WasMidTurn || !out.WasGoalActive || out.Note != "time to reboot" {
		t.Fatalf("unexpected PauseOutcome: %+v", out)
	}
	if g := r.Goal(); g == nil || g.Status != goal.StatusPaused || g.Note != "Paused by user: time to reboot" {
		t.Fatalf("expected goal paused cleanly by user with preserved note, got %+v", g)
	}
}

type funcGenerator struct {
	fn func(context.Context, *provider.GenerateRequest) (<-chan provider.StreamResponse, error)
}

func (f *funcGenerator) GenerateContentStream(ctx context.Context, req *provider.GenerateRequest) (<-chan provider.StreamResponse, error) {
	return f.fn(ctx, req)
}

type pauseTriggerTool struct{ onRun func() }

func (p *pauseTriggerTool) Name() string               { return "trigger_pause" }
func (p *pauseTriggerTool) Description() string        { return "triggers pause" }
func (p *pauseTriggerTool) RequiresConfirmation() bool { return false }
func (p *pauseTriggerTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{Name: p.Name(), Parameters: map[string]any{"type": "object"}}
}
func (p *pauseTriggerTool) Execute(_ context.Context, _ map[string]any) (map[string]any, error) {
	if p.onRun != nil {
		p.onRun()
	}
	return map[string]any{"result": "step done"}, nil
}

func TestClearPauseRequestOnErrorExitDoesNotLeakIntoNextTurn(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	turnNum := 0
	var r *Runner
	gen := &funcGenerator{fn: func(_ context.Context, _ *provider.GenerateRequest) (<-chan provider.StreamResponse, error) {
		turnNum++
		if turnNum == 1 {
			r.RequestPause("paused right before stream error")
			return nil, context.DeadlineExceeded
		}
		ch := make(chan provider.StreamResponse, 1)
		ch <- provider.StreamResponse{TextDelta: "completed second turn", Done: true}
		close(ch)
		return ch, nil
	}}
	var err error
	r, err = NewRunner(RunnerConfig{
		WorkDir:      dir,
		Model:        "test-model",
		Generator:    gen,
		ApprovalMode: ApprovalYolo,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	ch1, err := r.RunTurn(context.Background(), "turn 1")
	if err != nil {
		t.Fatalf("RunTurn 1: %v", err)
	}
	for range ch1 {
	}
	if req, _ := r.PauseRequested(); req {
		t.Fatal("expected pauseRequested cleared after errored turn exit")
	}

	ch2, err := r.RunTurn(context.Background(), "turn 2")
	if err != nil {
		t.Fatalf("RunTurn 2: %v", err)
	}
	for range ch2 {
	}
	if r.LastTurnPauseOutcome().Paused {
		t.Fatal("second turn must not pause unasked from leaked pauseRequested")
	}
}

func TestSeedResumedTurnStatePreservesWroteInTurnAgainstGoalStall(t *testing.T) {
	t.Parallel()
	var r *Runner
	call := 0
	gen := &funcGenerator{fn: func(_ context.Context, _ *provider.GenerateRequest) (<-chan provider.StreamResponse, error) {
		call++
		ch := make(chan provider.StreamResponse, 1)
		switch call {
		case 1:
			// Resumed worker round finishes with text only (write already happened pre-pause).
			ch <- provider.StreamResponse{TextDelta: "Step 1 verified; moving to step 2.", Done: true}
		case 2:
			// Goal Evaluator returns not-done; recordGoalDecision must see seeded wroteInTurn=true!
			ch <- provider.StreamResponse{TextDelta: `{"done": false, "reason": "step 2 still pending"}`, Done: true}
		default:
			// Next outer /goal turn: request pause so RunTurn parks cleanly.
			r.RequestPause("park after evaluator check")
			ch <- provider.StreamResponse{TextDelta: "parking", Done: true}
		}
		close(ch)
		return ch, nil
	}}
	var err error
	r, err = NewRunner(RunnerConfig{
		WorkDir:   t.TempDir(),
		Model:     "test-model",
		Generator: gen,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	r.SetGoal(&goal.Goal{
		Objective:  "Multi-step goal",
		Status:     goal.StatusActive,
		TurnCount:  3,
		MaxTurns:   20,
		StallCount: 4, // One stall away from maxGoalStallTurns (5)!
	})
	r.SeedResumedTurnState(true)

	ch, err := r.RunTurn(context.Background(), "resume without new writes")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	for range ch {
	}
	g := r.Goal()
	if g == nil || g.StallCount != 0 {
		t.Fatalf("expected StallCount reset to 0 from pre-pause write, got %+v", g)
	}
}
