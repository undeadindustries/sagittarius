package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/planflow"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

func TestPresentPlanTool(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	plansDir := filepath.Join(root, tools.SagittariusDirName, tools.PlansSubdirName)
	if err := os.MkdirAll(plansDir, 0o755); err != nil {
		t.Fatal(err)
	}
	planFile := filepath.Join(plansDir, "add-flag.md")
	if err := os.WriteFile(planFile, []byte("# Add Flag\n\nDetails."), 0o644); err != nil {
		t.Fatal(err)
	}
	legacyDir := filepath.Join(root, tools.PlansDirRelative)
	if err := os.MkdirAll(legacyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, "legacy.md"), []byte("# Legacy\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	ws, err := tools.NewWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	tool := &presentPlanTool{runner: &Runner{workspace: ws}}

	t.Run("presents existing plan and emits StreamPlanReady", func(t *testing.T) {
		var gotEvents []ui.StreamEvent
		res, execErr := tool.ExecuteInteractive(context.Background(), map[string]any{
			tools.PresentPlanParamPath:    "add-flag.md",
			tools.PresentPlanParamTitle:   "Add Version Flag",
			tools.PresentPlanParamSummary: "Adds --version and unit tests.",
		}, true, func(ev ui.StreamEvent) {
			gotEvents = append(gotEvents, ev)
		})
		if execErr != nil {
			t.Fatalf("ExecuteInteractive: %v", execErr)
		}
		if res["status"] != "presented" || res["path"] != ".sagittarius/plans/add-flag.md" {
			t.Fatalf("unexpected result: %+v", res)
		}
		if len(gotEvents) != 1 || gotEvents[0].Type != ui.StreamPlanReady || gotEvents[0].Plan == nil {
			t.Fatalf("expected 1 StreamPlanReady event, got %+v", gotEvents)
		}
		if gotEvents[0].Plan.Path != ".sagittarius/plans/add-flag.md" || gotEvents[0].Plan.Title != "Add Version Flag" {
			t.Errorf("unexpected plan card: %+v", gotEvents[0].Plan)
		}
	})

	t.Run("presents legacy docs/plans file explicitly", func(t *testing.T) {
		res, execErr := tool.ExecuteInteractive(context.Background(), map[string]any{
			tools.PresentPlanParamPath:    "docs/plans/legacy.md",
			tools.PresentPlanParamTitle:   "Legacy Plan",
			tools.PresentPlanParamSummary: "Still supported.",
		}, true, nil)
		if execErr != nil {
			t.Fatalf("ExecuteInteractive legacy: %v", execErr)
		}
		if res["path"] != "docs/plans/legacy.md" {
			t.Fatalf("unexpected legacy path: %+v", res)
		}
	})

	t.Run("errors when plan file does not exist", func(t *testing.T) {
		_, execErr := tool.ExecuteInteractive(context.Background(), map[string]any{
			tools.PresentPlanParamPath:    "docs/plans/missing.md",
			tools.PresentPlanParamTitle:   "Missing",
			tools.PresentPlanParamSummary: "Nope.",
		}, true, nil)
		if execErr == nil {
			t.Fatal("expected error for non-existent plan file")
		}
	})

	t.Run("errors when path escapes docs/plans", func(t *testing.T) {
		_, execErr := tool.ExecuteInteractive(context.Background(), map[string]any{
			tools.PresentPlanParamPath:    "../secret.md",
			tools.PresentPlanParamTitle:   "Escape",
			tools.PresentPlanParamSummary: "Nope.",
		}, true, nil)
		if execErr == nil {
			t.Fatal("expected error for escaping path")
		}
	})
}

func TestLatestPlanFromHistory(t *testing.T) {
	t.Parallel()

	history := []provider.Message{
		{
			Role: provider.RoleModel,
			Parts: []provider.Part{
				{FunctionCall: &provider.ToolCall{
					ID:   "c1",
					Name: tools.PresentPlanToolName,
					Args: map[string]any{"path": "docs/plans/v1.md", "title": "Plan v1", "summary": "First"},
				}},
			},
		},
		{
			Role: provider.RoleUser,
			Parts: []provider.Part{
				{FunctionResponse: &provider.FunctionResponse{
					CallID: "c1",
					Name:   tools.PresentPlanToolName,
					Response: map[string]any{
						"status":  "presented",
						"path":    "docs/plans/v1.md",
						"title":   "Plan v1",
						"summary": "First",
					},
				}},
			},
		},
		{
			Role: provider.RoleModel,
			Parts: []provider.Part{
				{FunctionCall: &provider.ToolCall{
					ID:   "c2",
					Name: tools.PresentPlanToolName,
					Args: map[string]any{"path": "docs/plans/missing.md", "title": "Failed", "summary": "Err"},
				}},
			},
		},
		{
			Role: provider.RoleUser,
			Parts: []provider.Part{
				{FunctionResponse: &provider.FunctionResponse{
					CallID:   "c2",
					Name:     tools.PresentPlanToolName,
					Response: map[string]any{"error": "plan file not found"},
				}},
			},
		},
	}

	got, ok := LatestPlanFromHistory(history)
	if !ok {
		t.Fatal("expected latest plan to be found")
	}
	want := planflow.Card{Path: "docs/plans/v1.md", Title: "Plan v1", Summary: "First"}
	if got != want {
		t.Fatalf("LatestPlanFromHistory = %+v, want %+v", got, want)
	}
}
