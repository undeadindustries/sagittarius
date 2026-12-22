package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/goal"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

func TestGoalInterviewPolicyAndUpdateGoalTransition(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	runner, err := NewRunner(RunnerConfig{
		Generator:    &fakeGenerator{},
		Model:        "test-model",
		WorkDir:      dir,
		ApprovalMode: ApprovalDefault,
		Interactive:  true,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	defer func() { _ = runner.Close() }()

	runner.SetGoal(&goal.Goal{
		Objective: "Build a Roblox obby",
		Status:    goal.StatusInterviewing,
		MaxTurns:  10,
	})

	if got := runner.readOnlyPolicy(); got != tools.PolicyGoalInterview {
		t.Fatalf("readOnlyPolicy = %v, want PolicyGoalInterview", got)
	}
	if !strings.Contains(runner.SystemPrompt(), "Autonomous Goal Discovery Interview") {
		t.Fatalf("expected interview directive in system prompt")
	}

	// Direct write_file must be blocked while interviewing.
	resps, err := runner.toolScheduler().Execute(context.Background(), []provider.ToolCall{{
		ID:   "c_write",
		Name: tools.WriteFileToolName,
		Args: map[string]any{"file_path": "x.txt", "content": "hi"},
	}}, func(ui.StreamEvent) {})
	if err != nil {
		t.Fatalf("Execute write_file: %v", err)
	}
	if errText, _ := resps[0].Response["error"].(string); !strings.Contains(errText, "goal interview") {
		t.Fatalf("expected goal interview deny, got: %+v", resps[0].Response)
	}

	// Calling update_goal(status=active) in ApprovalDefault emits StreamAskUser.
	// First decline ("Keep Refining"), then accept ("Proceed with Goal").
	args := map[string]any{
		"status":        "active",
		"note":          "Scope confirmed",
		"spec_markdown": "# Roblox Obby Spec\n\nBuild 5 floating platforms.",
		"criteria": []any{
			map[string]any{
				"id":           "c1",
				"category":     "visual",
				"description":  "5 distinct neon platforms visible in viewport",
				"verification": "Capture viewport screenshot and verify 5 floating platforms",
			},
			map[string]any{
				"id":           "c2",
				"category":     "check",
				"description":  "Luau scripts lint clean",
				"verification": "Run project checks",
			},
		},
	}

	// Keep Refining keeps StatusInterviewing.
	resps, err = runner.toolScheduler().Execute(context.Background(), []provider.ToolCall{{
		ID:   "c_refine",
		Name: "update_goal",
		Args: args,
	}}, func(ev ui.StreamEvent) {
		if ev.Type == ui.StreamAskUser && ev.AskReply != nil {
			ev.AskReply <- ui.AskAnswer{Index: 1, Text: "Add lava traps too"}
		}
	})
	if err != nil {
		t.Fatalf("Execute update_goal refine: %v", err)
	}
	if g := runner.Goal(); g.Status != goal.StatusInterviewing {
		t.Fatalf("after Keep Refining status = %q, want interviewing", g.Status)
	}
	if resStr, _ := resps[0].Response["result"].(string); !strings.Contains(resStr, "Add lava traps too") {
		t.Fatalf("expected feedback returned, got %+v", resps[0].Response)
	}

	// Proceed with Goal activates StatusActive and writes docs/plans/<slug>-goal.md.
	resps, err = runner.toolScheduler().Execute(context.Background(), []provider.ToolCall{{
		ID:   "c_go",
		Name: "update_goal",
		Args: args,
	}}, func(ev ui.StreamEvent) {
		if ev.Type == ui.StreamAskUser && ev.AskReply != nil {
			ev.AskReply <- ui.AskAnswer{Index: 0, Text: "Proceed with Goal"}
		}
	})
	if err != nil {
		t.Fatalf("Execute update_goal proceed: %v", err)
	}
	if statusStr, _ := resps[0].Response["status"].(string); statusStr != string(goal.StatusActive) {
		t.Fatalf("update_goal proceed response status = %q, want active", statusStr)
	}
	g := runner.Goal()
	if g.Status != goal.StatusActive {
		t.Fatalf("after Proceed status = %q, want active", g.Status)
	}
	if len(g.Criteria) != 2 || g.SpecPath == "" || g.SpecSHA256 == "" {
		t.Fatalf("expected locked criteria and spec path, got %+v", g)
	}
	specData, err := os.ReadFile(filepath.Join(dir, g.SpecPath))
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", g.SpecPath, err)
	}
	if !strings.Contains(string(specData), "5 distinct neon platforms") {
		t.Fatalf("spec file missing criteria content:\n%s", string(specData))
	}
	if got := runner.readOnlyPolicy(); got != tools.PolicyNone {
		t.Fatalf("after Proceed readOnlyPolicy = %v, want PolicyNone", got)
	}
	if strings.Contains(runner.SystemPrompt(), "Autonomous Goal Discovery Interview") {
		t.Fatalf("interview directive should be lifted once goal is active")
	}

	// Worker cannot self-complete via update_goal once active.
	resps, err = runner.toolScheduler().Execute(context.Background(), []provider.ToolCall{{
		ID:   "c_cheat",
		Name: "update_goal",
		Args: map[string]any{"status": "complete", "note": "trust me I am done"},
	}}, func(ev ui.StreamEvent) {
		if ev.Type == ui.StreamToolConfirm && ev.ConfirmReply != nil {
			ev.ConfirmReply <- ui.ConfirmOnce
		}
	})
	if err != nil {
		t.Fatalf("Execute update_goal complete: %v", err)
	}
	if g := runner.Goal(); g.Status != goal.StatusActive {
		t.Fatalf("worker update_goal(complete) must not bypass evaluator; got status %q", g.Status)
	}
	if resStr, _ := resps[0].Response["result"].(string); !strings.Contains(resStr, "independent Goal Evaluator") {
		t.Fatalf("unexpected worker self-complete response: %+v", resps[0].Response)
	}
}
