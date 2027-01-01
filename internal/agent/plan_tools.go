package agent

import (
	"context"
	"fmt"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/planflow"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

// presentPlanTool lets the model hand a completed plan file to the user as a
// structured review card (ui.StreamPlanReady). It is non-blocking and only
// permitted in plan and team-lead modes (see tools.InteractionModeAllowTool).
type presentPlanTool struct {
	runner *Runner
}

func (t *presentPlanTool) Name() string               { return tools.PresentPlanToolName }
func (t *presentPlanTool) RequiresConfirmation() bool { return false }

func (t *presentPlanTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{
		Name: tools.PresentPlanToolName,
		Description: "Present a finished plan file from the active project plans directory to the user for review and approval. " +
			"Call this only after writing or updating the plan file, then stop your turn and wait for the user to proceed or send feedback.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				tools.PresentPlanParamPath: map[string]any{
					"type":        "string",
					"description": "Path to the plan file in the active plans directory (full path, ~/... path, or bare filename like my-feature.md).",
				},
				tools.PresentPlanParamTitle: map[string]any{
					"type":        "string",
					"description": "Short single-line title for the plan card.",
				},
				tools.PresentPlanParamSummary: map[string]any{
					"type":        "string",
					"description": "Concise 1-3 sentence summary of what the plan changes and how it will be verified.",
				},
			},
			"required": []string{
				tools.PresentPlanParamPath,
				tools.PresentPlanParamTitle,
				tools.PresentPlanParamSummary,
			},
		},
	}
}

// Execute satisfies the plain Tool interface for callers that bypass the
// scheduler's InteractiveTool dispatch.
func (t *presentPlanTool) Execute(ctx context.Context, args map[string]any) (map[string]any, error) {
	return t.ExecuteInteractive(ctx, args, false, nil)
}

func (t *presentPlanTool) ExecuteInteractive(
	_ context.Context,
	args map[string]any,
	_ bool,
	emit func(ui.StreamEvent),
) (map[string]any, error) {
	rawPath, _ := args[tools.PresentPlanParamPath].(string)
	rawTitle, _ := args[tools.PresentPlanParamTitle].(string)
	rawSummary, _ := args[tools.PresentPlanParamSummary].(string)

	card, err := planflow.Normalize(planflow.Card{
		Path:    rawPath,
		Title:   rawTitle,
		Summary: rawSummary,
	})
	if err != nil {
		return nil, err
	}

	ws := t.runner.workspace
	if ws == nil {
		return nil, fmt.Errorf("present_plan requires a workspace")
	}
	rp, err := ws.ResolvePlanTarget(card.Path, tools.PlanResolveOptions{
		AllowBareName:      true,
		AllowTeam:          true,
		AllowLegacyDocs:    true,
		AllowMigratedRemap: true,
	})
	if err != nil {
		return nil, err
	}
	info, err := rp.Host.Stat(rp.AbsPath)
	if err != nil {
		return nil, fmt.Errorf("plan file %s not found: write it before calling present_plan", rp.DisplayPath)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("plan path %s is a directory, not a plan file", rp.DisplayPath)
	}

	card.Path = rp.DisplayPath
	cardCopy := card
	if emit != nil {
		emit(ui.StreamEvent{
			Type: ui.StreamPlanReady,
			Plan: &cardCopy,
		})
	}

	return map[string]any{
		"status":  "presented",
		"path":    card.Path,
		"title":   card.Title,
		"summary": card.Summary,
		"message": "Plan presented to the user. End your turn now and wait for approval or feedback.",
	}, nil
}

// LatestPlan scans the session history for the most recent successfully
// completed present_plan invocation and returns its Card.
// Runs under the runner's history lock with no disk or network I/O.
func (r *Runner) LatestPlan() (planflow.Card, bool) {
	return LatestPlanFromHistory(r.History())
}

// LatestPlanFromHistory extracts the most recent successfully presented plan
// card from a conversation history slice. Shared by Runner.LatestPlan and the
// daemon snapshot builder so both follow identical pairing rules.
func LatestPlanFromHistory(history []provider.Message) (planflow.Card, bool) {
	cards := PresentedPlansFromHistory(history)
	if len(cards) == 0 {
		return planflow.Card{}, false
	}
	return cards[len(cards)-1], true
}

// PresentedPlansFromHistory returns every successfully presented plan card in
// chronological order, indexed by the model FunctionCall that produced it.
// Calls whose paired FunctionResponse returned an error are skipped.
func PresentedPlansFromHistory(history []provider.Message) []planflow.Card {
	var out []planflow.Card
	byID, byOrder := collectPlanResponses(history)
	orderIdx := 0
	for _, msg := range history {
		if msg.Role != provider.RoleModel {
			continue
		}
		for _, p := range msg.Parts {
			if p.FunctionCall == nil || p.FunctionCall.Name != tools.PresentPlanToolName {
				continue
			}
			var resp map[string]any
			if p.FunctionCall.ID != "" {
				resp = byID[p.FunctionCall.ID]
			} else if orderIdx < len(byOrder) {
				resp = byOrder[orderIdx]
				orderIdx++
			}
			if card, ok := PlanCardFromCallAndResponse(p.FunctionCall, resp); ok {
				out = append(out, card)
			}
		}
	}
	return out
}

// PlanCardFromCallAndResponse extracts a normalized planflow.Card from a
// present_plan FunctionCall and its paired FunctionResponse map, returning
// ok=false when the call failed or has no matching successful response.
func PlanCardFromCallAndResponse(call *provider.ToolCall, resp map[string]any) (planflow.Card, bool) {
	if call == nil || call.Name != tools.PresentPlanToolName || resp == nil {
		return planflow.Card{}, false
	}
	if errMsg, hasErr := resp["error"].(string); hasErr && strings.TrimSpace(errMsg) != "" {
		return planflow.Card{}, false
	}
	status, _ := resp["status"].(string)
	if status != "presented" {
		return planflow.Card{}, false
	}
	rawPath, _ := resp["path"].(string)
	if rawPath == "" {
		rawPath, _ = call.Args[tools.PresentPlanParamPath].(string)
	}
	rawTitle, _ := resp["title"].(string)
	if rawTitle == "" {
		rawTitle, _ = call.Args[tools.PresentPlanParamTitle].(string)
	}
	rawSummary, _ := resp["summary"].(string)
	if rawSummary == "" {
		rawSummary, _ = call.Args[tools.PresentPlanParamSummary].(string)
	}
	card, err := planflow.Normalize(planflow.Card{
		Path:    rawPath,
		Title:   rawTitle,
		Summary: rawSummary,
	})
	if err != nil {
		return planflow.Card{}, false
	}
	return card, true
}

func collectPlanResponses(history []provider.Message) (byID map[string]map[string]any, byOrder []map[string]any) {
	byID = make(map[string]map[string]any)
	for _, msg := range history {
		for _, p := range msg.Parts {
			if p.FunctionResponse != nil && p.FunctionResponse.Name == tools.PresentPlanToolName {
				if p.FunctionResponse.CallID != "" {
					byID[p.FunctionResponse.CallID] = p.FunctionResponse.Response
				} else {
					byOrder = append(byOrder, p.FunctionResponse.Response)
				}
			}
		}
	}
	return byID, byOrder
}

func registerPlanTools(runner *Runner, registry *tools.Registry) {
	registry.Register(&presentPlanTool{runner: runner})
}
