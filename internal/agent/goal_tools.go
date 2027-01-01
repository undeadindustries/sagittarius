package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/goal"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

type getGoalTool struct {
	runner *Runner
}

func (t *getGoalTool) Name() string               { return "get_goal" }
func (t *getGoalTool) RequiresConfirmation() bool { return false }
func (t *getGoalTool) ReadOnlyHint() bool         { return true }
func (t *getGoalTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{
		Name:        "get_goal",
		Description: "Returns the current autonomous goal objective, state, spec path, acceptance criteria checklist, and notes.",
		Parameters: map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		},
	}
}

func (t *getGoalTool) Execute(ctx context.Context, args map[string]any) (map[string]any, error) {
	g := t.runner.Goal()
	if g == nil {
		return map[string]any{"result": "No active goal."}, nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Objective: %s\nStatus: %s\nTurns: %d/%d",
		g.Objective, string(g.Status), g.TurnCount, g.MaxTurns)
	if g.SpecPath != "" {
		fmt.Fprintf(&b, "\nSpec: %s", g.SpecPath)
	}
	if passed, total := g.CriteriaProgress(); total > 0 {
		fmt.Fprintf(&b, "\nCriteria (%d/%d passed):\n", passed, total)
		for _, c := range g.Criteria {
			mark := "[ ]"
			if c.Passed {
				mark = "[x]"
			}
			fmt.Fprintf(&b, "- %s [%s] (%s) %s — verify: %s\n", mark, c.ID, c.Category, c.Description, c.Verification)
		}
	}
	if g.LastReason != "" {
		fmt.Fprintf(&b, "\nLast Evaluator Reason: %s", g.LastReason)
	}
	if g.Note != "" {
		fmt.Fprintf(&b, "\nNote: %s", g.Note)
	}
	return map[string]any{"result": b.String()}, nil
}

type updateGoalTool struct {
	runner *Runner
}

func (t *updateGoalTool) Name() string { return "update_goal" }

// RequiresConfirmation skips generic scheduler confirmation during the
// interviewing->active handoff (which presents its own structured Proceed card
// in non-yolo interactive modes) while preserving ApprovalDefault safety on
// active-goal state changes.
func (t *updateGoalTool) RequiresConfirmation() bool {
	if g := t.runner.Goal(); g != nil && g.Status == goal.StatusInterviewing {
		return false
	}
	return true
}

func (t *updateGoalTool) Declaration() provider.ToolDeclaration {
	props := map[string]any{
		"status": map[string]any{
			"type":        "string",
			"enum":        []string{"active", "blocked", "paused"},
			"description": "Goal status (completion is decided by the Goal Evaluator).",
		},
		"note": map[string]any{
			"type":        "string",
			"description": "Progress summary or blocker explanation.",
		},
	}
	desc := "Update autonomous goal status or progress note. Completion is decided by the Goal Evaluator."
	if g := t.runner.Goal(); g != nil && g.Status == goal.StatusInterviewing {
		desc = "Finalize discovery interview: pass status='active', note, spec_markdown, and criteria to write the goal spec and start autonomous execution."
		props["spec_markdown"] = map[string]any{
			"type":        "string",
			"description": "Specification and milestone plan markdown.",
		}
		props["criteria"] = map[string]any{
			"type":        "array",
			"description": "Atomic acceptance criteria (locked once active).",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":           map[string]any{"type": "string"},
					"category":     map[string]any{"type": "string", "enum": []string{"functional", "visual", "check"}},
					"description":  map[string]any{"type": "string"},
					"verification": map[string]any{"type": "string"},
				},
				"required": []string{"id", "category", "description", "verification"},
			},
		}
	}
	return provider.ToolDeclaration{
		Name:        "update_goal",
		Description: desc,
		Parameters: map[string]any{
			"type":       "object",
			"properties": props,
			"required":   []string{"status", "note"},
		},
	}
}

func (t *updateGoalTool) Execute(ctx context.Context, args map[string]any) (map[string]any, error) {
	return t.ExecuteInteractive(ctx, args, false, nil)
}

func (t *updateGoalTool) ExecuteInteractive(
	ctx context.Context,
	args map[string]any,
	interactive bool,
	emit func(ui.StreamEvent),
) (map[string]any, error) {
	statusRaw, ok := args["status"]
	if !ok {
		return nil, fmt.Errorf("missing required parameter 'status'")
	}
	statusStr, ok := statusRaw.(string)
	if !ok {
		return nil, fmt.Errorf("parameter 'status' must be a string")
	}

	noteRaw, ok := args["note"]
	if !ok {
		return nil, fmt.Errorf("missing required parameter 'note'")
	}
	noteStr, ok := noteRaw.(string)
	if !ok || strings.TrimSpace(noteStr) == "" {
		return nil, fmt.Errorf("parameter 'note' must be a non-empty string explaining progress or blocker")
	}

	g := t.runner.Goal()
	if g == nil {
		return map[string]any{"result": "No active goal to update."}, nil
	}

	newStatus := goal.Status(strings.ToLower(strings.TrimSpace(statusStr)))
	if newStatus == goal.StatusComplete {
		// Prevent worker self-approval from bypassing evaluateGoalTurn.
		_ = t.runner.UpdateGoal(func(cur *goal.Goal) error {
			cur.Note = noteStr
			return nil
		})
		return map[string]any{
			"result": "Worker cannot mark a goal complete directly. Progress note recorded; end your turn so the independent Goal Evaluator verifies completion.",
		}, nil
	}
	switch newStatus {
	case goal.StatusActive, goal.StatusBlocked, goal.StatusPaused:
	default:
		return nil, fmt.Errorf("invalid status: %q (want active, blocked, or paused)", statusStr)
	}

	if g.Status == goal.StatusInterviewing && newStatus == goal.StatusActive {
		return t.transitionInterviewToActive(ctx, g, noteStr, args, interactive, emit)
	}

	// Active/paused/blocked transition: criteria are immutable once active, and a
	// worker may never flip a user/system-paused, blocked, or budget_limited goal
	// back to active without /goal resume.
	var keptSuspended goal.Status
	if err := t.runner.UpdateGoal(func(cur *goal.Goal) error {
		cur.Note = noteStr
		if newStatus == goal.StatusActive && cur.Status != goal.StatusActive {
			keptSuspended = cur.Status
			return nil
		}
		cur.Status = newStatus
		return nil
	}); err != nil {
		return nil, err
	}
	t.runner.syncContextGauge()
	if emit != nil {
		emit(ui.StreamEvent{Type: ui.StreamStatusSync})
	}
	if keptSuspended != "" {
		return map[string]any{
			"result": fmt.Sprintf("Goal is currently %s; only the user (/goal resume) can resume it. Progress note recorded.", keptSuspended),
			"status": string(keptSuspended),
		}, nil
	}
	return map[string]any{"result": fmt.Sprintf("Goal status updated to %s.", newStatus)}, nil
}

func (t *updateGoalTool) transitionInterviewToActive(
	ctx context.Context,
	g *goal.Goal,
	noteStr string,
	args map[string]any,
	interactive bool,
	emit func(ui.StreamEvent),
) (map[string]any, error) {
	specMD, _ := args["spec_markdown"].(string)
	specMD = strings.TrimSpace(specMD)
	if specMD == "" {
		return nil, fmt.Errorf("transitioning from interviewing to active requires non-empty 'spec_markdown'")
	}
	criteria, err := parseGoalCriteriaArg(args["criteria"])
	if err != nil {
		return nil, err
	}

	specFileName := goal.SpecFileNameForObjective(g.Objective)
	specDisplayPath := goal.SpecPathForObjective(g.Objective)
	fullSpec := ""
	if t.runner.workspace != nil {
		rp, err := t.runner.workspace.ResolvePlanTarget(specFileName, tools.PlanResolveOptions{
			AllowBareName: true,
			ForWrite:      true,
		})
		if err != nil {
			return nil, fmt.Errorf("resolve goal spec path %s: %w", specFileName, err)
		}
		specDisplayPath = rp.DisplayPath
		fullSpec = formatGoalSpecDocument(g.Objective, specDisplayPath, specMD, criteria)
		if err := rp.Host.MkdirAll(filepath.Dir(rp.AbsPath), rp.DirPerm); err != nil {
			return nil, fmt.Errorf("create goal spec directory: %w", err)
		}
		if t.runner.snap != nil {
			t.runner.snap.CaptureWrite(rp.AbsPath)
		}
		if err := rp.Host.WriteFile(rp.AbsPath, []byte(fullSpec), rp.FilePerm); err != nil {
			return nil, fmt.Errorf("write goal spec %s: %w", specDisplayPath, err)
		}
		if t.runner.snap != nil {
			t.runner.snap.CommitWrite(rp.AbsPath, "update_goal", "")
		}
		if t.runner.fileState != nil {
			t.runner.fileState.RecordWrite(t.runner.agentID, rp.AbsPath)
		}
	} else {
		fullSpec = formatGoalSpecDocument(g.Objective, specDisplayPath, specMD, criteria)
	}

	sum := sha256.Sum256([]byte(fullSpec))
	specHash := hex.EncodeToString(sum[:])

	// Persist SpecPath before prompting so Desktop "Open Spec" and Plan Viewer
	// see the generated spec while the Proceed prompt is on screen.
	_ = t.runner.UpdateGoal(func(cur *goal.Goal) error {
		cur.SpecPath = specDisplayPath
		cur.SpecSHA256 = specHash
		cur.Note = noteStr
		return nil
	})
	t.runner.syncContextGauge()
	if emit != nil {
		emit(ui.StreamEvent{Type: ui.StreamStatusSync, Paths: []string{specDisplayPath}})
	}

	// In non-yolo interactive sessions, offer a single-click Proceed gate so
	// the user can review the generated spec before autonomous edits begin.
	if interactive && emit != nil && t.runner.ApprovalMode() != ApprovalYolo {
		replyCh := make(chan ui.AskAnswer, 1)
		emit(ui.StreamEvent{
			Type:        ui.StreamAskUser,
			AskQuestion: fmt.Sprintf("Goal spec written to %s (%d acceptance criteria). Start autonomous execution?", specDisplayPath, len(criteria)),
			AskOptions: []ui.AskOption{
				{Label: "Proceed with Goal", Description: "Start the autonomous /goal loop against these locked criteria"},
				{Label: "Keep Refining", Description: "Stay in discovery interview to adjust the spec or criteria"},
			},
			AskRecommended: 0,
			AskReply:       replyCh,
		})
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case ans := <-replyCh:
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if ans.Index < 0 && strings.TrimSpace(ans.Text) == "" {
				return nil, &tools.ToolError{
					Code:    tools.ErrCodeApprovalTimeout,
					Message: "goal proceed confirmation timed out",
				}
			}
			if ans.Index != 0 {
				feedback := strings.TrimSpace(ans.Text)
				if feedback == "" || strings.EqualFold(feedback, "Keep Refining") {
					feedback = "User requested further refinement before starting autonomous execution."
				}
				return map[string]any{
					"result":    "Staying in discovery interview. User feedback: " + feedback,
					"spec_path": specDisplayPath,
					"status":    string(goal.StatusInterviewing),
				}, nil
			}
		}
	}

	var pausedWhilePrompting goal.Status
	if err := t.runner.UpdateGoal(func(cur *goal.Goal) error {
		cur.Note = noteStr
		cur.SpecPath = specDisplayPath
		cur.SpecSHA256 = specHash
		cur.Criteria = criteria
		cur.StallCount = 0
		if cur.Status != goal.StatusInterviewing {
			pausedWhilePrompting = cur.Status
			cur.InterviewPending = false
			return nil
		}
		cur.Status = goal.StatusActive
		cur.InterviewPending = false
		return nil
	}); err != nil {
		return nil, err
	}
	t.runner.syncContextGauge()
	if emit != nil {
		emit(ui.StreamEvent{Type: ui.StreamStatusSync})
	}
	if pausedWhilePrompting != "" {
		return map[string]any{
			"result":    fmt.Sprintf("Goal spec saved to %s, but goal is currently %s; wait for /goal resume before executing.", specDisplayPath, pausedWhilePrompting),
			"spec_path": specDisplayPath,
			"status":    string(pausedWhilePrompting),
		}, nil
	}

	return map[string]any{
		"result":         fmt.Sprintf("Goal spec saved to %s with %d locked acceptance criteria. Autonomous execution is now ACTIVE — begin implementing milestone 1 immediately without asking the user for further input.", specDisplayPath, len(criteria)),
		"spec_path":      specDisplayPath,
		"criteria_count": len(criteria),
		"status":         string(goal.StatusActive),
	}, nil
}

func parseGoalCriteriaArg(raw any) ([]goal.Criterion, error) {
	items, ok := raw.([]any)
	if !ok || len(items) == 0 {
		return nil, fmt.Errorf("transitioning from interviewing to active requires a non-empty 'criteria' array")
	}
	seen := make(map[string]bool, len(items))
	out := make([]goal.Criterion, 0, len(items))
	for i, entry := range items {
		m, ok := entry.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("criteria[%d] must be an object", i)
		}
		id := strings.TrimSpace(fmt.Sprint(m["id"]))
		if id == "" || id == "<nil>" {
			id = fmt.Sprintf("c%d", i+1)
		}
		if seen[id] {
			return nil, fmt.Errorf("duplicate criterion id %q", id)
		}
		seen[id] = true

		catStr := strings.ToLower(strings.TrimSpace(fmt.Sprint(m["category"])))
		var cat goal.CriterionCategory
		switch goal.CriterionCategory(catStr) {
		case goal.CategoryFunctional, goal.CategoryVisual, goal.CategoryCheck:
			cat = goal.CriterionCategory(catStr)
		default:
			cat = goal.CategoryFunctional
		}

		desc, _ := m["description"].(string)
		desc = strings.TrimSpace(desc)
		if desc == "" {
			return nil, fmt.Errorf("criteria[%d] (%s) missing non-empty 'description'", i, id)
		}
		verify, _ := m["verification"].(string)
		verify = strings.TrimSpace(verify)
		if verify == "" {
			return nil, fmt.Errorf("criteria[%d] (%s) missing non-empty 'verification'", i, id)
		}
		out = append(out, goal.Criterion{
			ID:           id,
			Category:     cat,
			Description:  desc,
			Verification: verify,
			Passed:       false,
		})
	}
	return out, nil
}

func formatGoalSpecDocument(objective, specPath, body string, criteria []goal.Criterion) string {
	var b strings.Builder
	if !strings.HasPrefix(strings.TrimSpace(body), "#") {
		fmt.Fprintf(&b, "# Goal Specification: %s\n\n", objective)
	}
	b.WriteString(strings.TrimRight(body, "\n"))
	b.WriteString("\n\n## Acceptance Criteria (Locked)\n\n")
	for _, c := range criteria {
		fmt.Fprintf(&b, "- [ ] `[%s]` **(%s)** %s — *Verify:* %s\n", c.ID, c.Category, c.Description, c.Verification)
	}
	b.WriteByte('\n')
	return b.String()
}

func registerGoalTools(runner *Runner, registry *tools.Registry) {
	registry.Register(&getGoalTool{runner: runner})
	registry.Register(&updateGoalTool{runner: runner})
}
