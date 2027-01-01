package slash_test

import (
	"context"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/goal"
	"github.com/undeadindustries/sagittarius/internal/slash"
)

func TestGoalStartAnnouncesEvaluator(t *testing.T) {
	t.Parallel()
	deps, _, hooks := testDeps(t, nil)
	hooks.evaluatorLabel = "openrouter / qwen/qwen3.5-122b (worker is grading its own work)"
	p := slash.NewProcessor()

	result := p.Process(context.Background(), "/goal fix the auth bug", deps)
	if result.Err != nil {
		t.Fatalf("Process: %v", result.Err)
	}
	joined := strings.Join(result.Messages, "\n")
	if !strings.Contains(joined, "Evaluator: "+hooks.evaluatorLabel) {
		t.Fatalf("start messages missing evaluator label:\n%s", joined)
	}
}

func TestGoalStartHandlesSkillPrefixesAndInterviewFlag(t *testing.T) {
	t.Parallel()
	p := slash.NewProcessor()

	t.Run("skill prefix before --interview", func(t *testing.T) {
		t.Parallel()
		deps, _, hooks := testDeps(t, nil)
		res := p.Process(context.Background(), `/goal @skill:golang @skill:my\ skill --interview build a CLI`, deps)
		if res.Err != nil {
			t.Fatalf("Process: %v", res.Err)
		}
		if hooks.goal == nil || hooks.goal.Status != goal.StatusInterviewing {
			t.Fatalf("goal = %+v, want interviewing", hooks.goal)
		}
		wantObj := `@skill:golang @skill:my\ skill build a CLI`
		if hooks.goal.Objective != wantObj {
			t.Fatalf("Objective = %q, want %q", hooks.goal.Objective, wantObj)
		}
	})

	t.Run("rejects empty objective when only @skill: prefix is passed", func(t *testing.T) {
		t.Parallel()
		deps, _, _ := testDeps(t, nil)
		res := p.Process(context.Background(), `/goal @skill:golang`, deps)
		if res.Err == nil {
			t.Fatal("expected usage error when objective text is empty")
		}
	})
}

func TestGoalStatusShowsEvaluator(t *testing.T) {
	t.Parallel()
	deps, _, hooks := testDeps(t, nil)
	hooks.goal = &goal.Goal{
		Objective:  "fix the auth bug",
		Status:     goal.StatusActive,
		TurnCount:  2,
		MaxTurns:   25,
		LastReason: "tests still fail",
	}
	hooks.evaluatorLabel = "openrouter / qwen/qwen3.5-122b (worker is grading its own work)"
	p := slash.NewProcessor()

	result := p.Process(context.Background(), "/goal status", deps)
	if result.Err != nil {
		t.Fatalf("Process: %v", result.Err)
	}
	joined := strings.Join(result.Messages, "\n")
	if !strings.Contains(joined, "Evaluator: "+hooks.evaluatorLabel) {
		t.Fatalf("status missing evaluator line:\n%s", joined)
	}
	if !strings.Contains(joined, "Last evaluator reason: tests still fail") {
		t.Fatalf("status missing last reason:\n%s", joined)
	}
}

func TestGoalStartReplacesPreviousGoalWithoutError(t *testing.T) {
	t.Parallel()
	deps, _, hooks := testDeps(t, nil)
	hooks.goal = &goal.Goal{
		Objective: "phase 1 goal",
		Status:    goal.StatusPaused,
		TurnCount: 1,
		MaxTurns:  25,
	}
	p := slash.NewProcessor()

	result := p.Process(context.Background(), "/goal phase 2 art pass", deps)
	if result.Err != nil {
		t.Fatalf("expected /goal to replace paused goal without error, got: %v", result.Err)
	}
	if result.SubmitPrompt != "phase 2 art pass" {
		t.Fatalf("SubmitPrompt = %q, want %q", result.SubmitPrompt, "phase 2 art pass")
	}
	if hooks.goal == nil || hooks.goal.Objective != "phase 2 art pass" {
		t.Fatalf("hooks.goal = %+v, want replaced goal", hooks.goal)
	}
	joined := strings.Join(result.Messages, "\n")
	if !strings.Contains(joined, `Replaced previous paused goal ("phase 1 goal").`) {
		t.Fatalf("expected replacement notice in messages, got:\n%s", joined)
	}
}

func TestGoalResumeSubmitsContinuationPrompt(t *testing.T) {
	t.Parallel()
	deps, _, hooks := testDeps(t, nil)
	hooks.goal = &goal.Goal{
		Objective: "phase 1 goal",
		Status:    goal.StatusPaused,
		TurnCount: 1,
		MaxTurns:  25,
	}
	hooks.evaluatorLabel = "gemini-apikey / gemini-4-carbon"
	p := slash.NewProcessor()

	result := p.Process(context.Background(), "/goal resume check M8 only", deps)
	if result.Err != nil {
		t.Fatalf("Process(/goal resume): %v", result.Err)
	}
	if strings.TrimSpace(result.SubmitPrompt) == "" {
		t.Fatal("expected /goal resume to return a non-empty SubmitPrompt")
	}
	if hooks.goal.Status != goal.StatusActive {
		t.Fatalf("status = %s, want active", hooks.goal.Status)
	}
	if hooks.goal.Note != "check M8 only" {
		t.Fatalf("note = %q, want %q", hooks.goal.Note, "check M8 only")
	}
}
