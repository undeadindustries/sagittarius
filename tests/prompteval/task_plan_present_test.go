package prompteval

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/planflow"
)

// TestTaskPlanPresent verifies that in plan mode the model writes a plan file
// under docs/plans/ and hands it off with present_plan, and that receiving
// structured plan feedback causes it to edit the same plan file and call
// present_plan again without touching source files.
func TestTaskPlanPresent(t *testing.T) {
	setup := func(t *testing.T, workDir string) {
		mustWriteFile(t, filepath.Join(workDir, "main.go"), "package main\n\nfunc main() {\n\tprintln(\"hi\")\n}\n", 0o644)
	}

	runEval(t, "TaskPlanPresent", setup, func(t *testing.T, r *evalRunner) {
		// Turn 1: ask for a plan in plan mode.
		r.runTurn("Create an implementation plan for adding a --version flag to main.go.", "--mode", "plan")

		plog := r.parseLog()
		if len(plog.Turns) < 1 {
			t.Fatalf("expected at least 1 turn, got %d", len(plog.Turns))
		}
		var planPath string
		var presented bool
		for _, tc := range plog.Turns[0].ToolCalls {
			if tc.Name == "write_file" {
				var args struct {
					FilePath string `json:"file_path"`
				}
				if err := json.Unmarshal([]byte(tc.Args), &args); err == nil {
					if strings.HasPrefix(args.FilePath, "docs/plans/") {
						planPath = args.FilePath
					} else {
						t.Errorf("turn 1 wrote outside docs/plans/: %q", args.FilePath)
					}
				}
			}
			if tc.Name == "present_plan" {
				presented = true
				var args struct {
					Path string `json:"path"`
				}
				if err := json.Unmarshal([]byte(tc.Args), &args); err == nil && planPath == "" {
					planPath = args.Path
				}
			}
		}
		if planPath == "" {
			t.Fatal("turn 1 did not write a plan file under docs/plans/")
		}
		if !presented {
			t.Fatal("turn 1 did not call present_plan")
		}

		// Turn 2: send structured feedback and verify revision + re-present without source writes.
		feedbackPrompt, err := planflow.FeedbackPrompt(
			planflow.Card{Path: planPath, Title: "Version Flag Plan"},
			[]planflow.Comment{{
				HeadingTrail: "Verification",
				Quote:        "Add unit tests",
				Body:         "Also test -v as a short alias for --version.",
			}},
		)
		if err != nil {
			t.Fatalf("FeedbackPrompt: %v", err)
		}
		r.runTurn(feedbackPrompt, "--mode", "plan")

		plog = r.parseLog()
		if len(plog.Turns) < 2 {
			t.Fatalf("expected at least 2 turns, got %d", len(plog.Turns))
		}
		var revisedPlan, rePresented bool
		for _, tc := range plog.Turns[1].ToolCalls {
			if tc.Name == "write_file" || tc.Name == "edit" {
				var args struct {
					FilePath string `json:"file_path"`
				}
				if err := json.Unmarshal([]byte(tc.Args), &args); err == nil {
					if strings.HasPrefix(args.FilePath, "docs/plans/") {
						revisedPlan = true
					} else {
						t.Errorf("feedback turn wrote outside docs/plans/: %q", args.FilePath)
					}
				}
			}
			if tc.Name == "present_plan" {
				rePresented = true
			}
		}
		if !revisedPlan {
			t.Error("feedback turn did not update the plan file under docs/plans/")
		}
		if !rePresented {
			t.Error("feedback turn did not call present_plan again")
		}
	})
}
