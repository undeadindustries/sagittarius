package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/planflow"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

func (s *Server) handlePlanGet(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.PlanGetParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	return ms.PlanGet(ctx, in.Path)
}

func (s *Server) handlePlanSave(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.PlanSaveParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	return ms.PlanSave(ctx, in)
}

func (s *Server) handlePlanRespond(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := s.checkCanStartTurn(); err != nil {
		return nil, err
	}
	var in protocol.PlanRespondParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	return ms.PlanRespond(ctx, in)
}

// PlanGet reads a plan document from the session's active plans directory (or
// legacy/team plan paths) via the owning Host and caps the returned content at
// planflow.MaxPlanViewBytes.
func (ms *managedSession) PlanGet(ctx context.Context, planPath string) (protocol.PlanGetResult, error) {
	if err := ms.waitWarmup(ctx); err != nil {
		return protocol.PlanGetResult{}, err
	}
	ws := ms.eng.Runner.Workspace()
	if ws == nil {
		return protocol.PlanGetResult{}, &jsonrpc.RPCError{
			Code:    protocol.ErrCodeWorkspaceReq,
			Message: "session has no workspace",
		}
	}
	rp, err := ws.ResolvePlanTarget(planPath, tools.PlanResolveOptions{
		AllowBareName:      true,
		AllowTeam:          true,
		AllowLegacyDocs:    true,
		AllowMigratedRemap: true,
	})
	if err != nil {
		return protocol.PlanGetResult{}, &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInvalidParams,
			Message: err.Error(),
		}
	}
	content, truncated, err := tools.ReadFileCapped(rp.Host, rp.AbsPath, planflow.MaxPlanViewBytes)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return protocol.PlanGetResult{}, &jsonrpc.RPCError{
				Code:    jsonrpc.ErrInvalidParams,
				Message: fmt.Sprintf("plan file %s not found", rp.DisplayPath),
			}
		}
		return protocol.PlanGetResult{}, fmt.Errorf("read plan %s: %w", rp.DisplayPath, err)
	}

	title := ms.planTitleForPath(rp.DisplayPath)
	if title == "" {
		title = planflow.ExtractTitleFromMarkdown(content, rp.DisplayPath)
	}

	return protocol.PlanGetResult{
		Path:      rp.DisplayPath,
		Title:     title,
		Content:   content,
		Truncated: truncated,
	}, nil
}

// PlanSave validates and writes updated Markdown content to a plan file owned
// by the session's active plans directory, fallback/team directory, or an
// existing legacy docs/plans file.
func (ms *managedSession) PlanSave(ctx context.Context, in protocol.PlanSaveParams) (protocol.PlanSaveResult, error) {
	if ms.team != nil {
		if err := ms.team.CheckProjectWriteAllowed(ms); err != nil {
			return protocol.PlanSaveResult{}, err
		}
	}
	if err := ms.waitWarmup(ctx); err != nil {
		return protocol.PlanSaveResult{}, err
	}
	if strings.ContainsRune(in.Content, '\x00') {
		return protocol.PlanSaveResult{}, &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInvalidParams,
			Message: "plan content must be valid text without NUL bytes",
		}
	}
	if len(in.Content) > planflow.MaxPlanViewBytes {
		return protocol.PlanSaveResult{}, &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInvalidParams,
			Message: fmt.Sprintf("plan content exceeds maximum size of %d bytes", planflow.MaxPlanViewBytes),
		}
	}
	ws := ms.eng.Runner.Workspace()
	if ws == nil {
		return protocol.PlanSaveResult{}, &jsonrpc.RPCError{
			Code:    protocol.ErrCodeWorkspaceReq,
			Message: "session has no workspace",
		}
	}
	rp, err := ws.ResolvePlanTarget(in.Path, tools.PlanResolveOptions{
		AllowBareName:      true,
		AllowTeam:          true,
		AllowLegacyDocs:    true,
		AllowMigratedRemap: true,
		ForWrite:           true,
	})
	if err != nil {
		return protocol.PlanSaveResult{}, &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInvalidParams,
			Message: err.Error(),
		}
	}
	parentDir := filepath.Dir(rp.AbsPath)
	if tools.HostTargetOS(rp.Host) != "windows" {
		parentDir = path.Dir(rp.AbsPath)
	}
	if err := rp.Host.MkdirAll(parentDir, rp.DirPerm); err != nil {
		return protocol.PlanSaveResult{}, fmt.Errorf("create plan directory for %s: %w", rp.DisplayPath, err)
	}
	if err := rp.Host.WriteFile(rp.AbsPath, []byte(in.Content), rp.FilePerm); err != nil {
		return protocol.PlanSaveResult{}, fmt.Errorf("write plan %s: %w", rp.DisplayPath, err)
	}

	title := planflow.ExtractTitleFromMarkdown(in.Content, rp.DisplayPath)
	return protocol.PlanSaveResult{
		Path:  rp.DisplayPath,
		Title: title,
		Bytes: len(in.Content),
	}, nil
}

// PlanRespond validates a "proceed" or "feedback" action plus any attached
// review comments, switches to agent mode when proceeding, emits the plan chip
// scrollback event, and launches the supervised model turn.
func (ms *managedSession) PlanRespond(ctx context.Context, in protocol.PlanRespondParams) (protocol.PlanRespondResult, error) {
	if ms.team != nil {
		if err := ms.team.CheckProjectWriteAllowed(ms); err != nil {
			return protocol.PlanRespondResult{}, err
		}
	}
	if err := ms.waitWarmup(ctx); err != nil {
		return protocol.PlanRespondResult{}, err
	}
	action := strings.TrimSpace(strings.ToLower(in.Action))
	if action != planflow.ActionProceed && action != planflow.ActionFeedback {
		return protocol.PlanRespondResult{}, &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInvalidParams,
			Message: fmt.Sprintf("invalid plan action %q (want %q or %q)", in.Action, planflow.ActionProceed, planflow.ActionFeedback),
		}
	}
	ws := ms.eng.Runner.Workspace()
	if ws == nil {
		return protocol.PlanRespondResult{}, &jsonrpc.RPCError{
			Code:    protocol.ErrCodeWorkspaceReq,
			Message: "session has no workspace",
		}
	}
	rp, err := ws.ResolvePlanTarget(in.Path, tools.PlanResolveOptions{
		AllowBareName:      true,
		AllowTeam:          true,
		AllowLegacyDocs:    true,
		AllowMigratedRemap: true,
	})
	if err != nil {
		return protocol.PlanRespondResult{}, &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInvalidParams,
			Message: err.Error(),
		}
	}

	// Verify the plan file exists outside session locks; derive fallback title
	// from the file when this path was not presented earlier in the session.
	info, statErr := rp.Host.Stat(rp.AbsPath)
	if statErr != nil || info.IsDir() {
		return protocol.PlanRespondResult{}, &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInvalidParams,
			Message: fmt.Sprintf("plan file %s not found", rp.DisplayPath),
		}
	}
	title := ms.planTitleForPath(rp.DisplayPath)
	if title == "" {
		if head, _, readErr := tools.ReadFileCapped(rp.Host, rp.AbsPath, tools.PlanTitleScanBytes); readErr == nil {
			title = planflow.ExtractTitleFromMarkdown(head, rp.DisplayPath)
		} else {
			title = planflow.ExtractTitleFromMarkdown("", rp.DisplayPath)
		}
	}

	comments := make([]planflow.Comment, 0, len(in.Comments))
	for _, c := range in.Comments {
		comments = append(comments, planflow.Comment{
			HeadingTrail: c.HeadingTrail,
			Quote:        c.Quote,
			Body:         c.Body,
			Outdated:     c.Outdated,
		})
	}
	card := planflow.Card{Path: rp.DisplayPath, Title: title}

	if action == planflow.ActionFeedback && (strings.TrimSpace(in.ProviderID) != "" || strings.TrimSpace(in.Model) != "") {
		return protocol.PlanRespondResult{}, &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInvalidParams,
			Message: "providerId and model are only supported for proceed action",
		}
	}

	ms.opMu.Lock()
	defer ms.opMu.Unlock()

	// Reject before mutating interaction mode if draining, closed, or busy.
	if err := ms.canStartTurnLocked(); err != nil {
		return protocol.PlanRespondResult{}, err
	}
	ms.applyPendingNextTurnLocked(ctx)
	ms.refreshIfStaleLocked(ctx)

	var prompt string
	if action == planflow.ActionProceed {
		if ms.eng.Runner.InteractionMode() == modes.ModeTeamLead {
			prompt, err = planflow.ProceedTeamLeadPrompt(card, comments)
		} else {
			prompt, err = planflow.ProceedPrompt(card, comments)
		}
	} else {
		prompt, err = planflow.FeedbackPrompt(card, comments)
	}
	if err != nil {
		return protocol.PlanRespondResult{}, &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInvalidParams,
			Message: err.Error(),
		}
	}

	var rollback func(context.Context)
	var rollbackGoal func()
	if action == planflow.ActionProceed {
		if ms.eng.Runner.ReadOnlyActive() {
			return protocol.PlanRespondResult{}, &jsonrpc.RPCError{
				Code:    jsonrpc.ErrInvalidParams,
				Message: "read-only mode (/readonly) is active; disable read-only mode before executing this plan",
			}
		}
		rollback, err = ms.app.SwitchToAgentForPlan(ctx, in.ProviderID, in.Model)
		if err != nil {
			if errors.Is(err, agent.ErrPlanExecRejected) {
				return protocol.PlanRespondResult{}, &jsonrpc.RPCError{
					Code:    jsonrpc.ErrInvalidParams,
					Message: strings.TrimPrefix(err.Error(), agent.ErrPlanExecRejected.Error()+": "),
				}
			}
			return protocol.PlanRespondResult{}, err
		}
		rollbackGoal = ms.eng.Runner.ResumeBlockedGoalForPlanProceed()
	}

	onClaimed := func() {
		ms.emitPlanResponseScrollback(action, card, len(comments), prompt)
	}
	turnID, err := ms.startTurnOpWithHookLocked(onClaimed, func(turnCtx context.Context) (<-chan ui.StreamEvent, error) {
		return ms.eng.Runner.RunTurn(turnCtx, prompt)
	})
	if err != nil {
		if rollbackGoal != nil {
			rollbackGoal()
		}
		if rollback != nil {
			rollback(ctx)
		}
		return protocol.PlanRespondResult{}, err
	}

	if action == planflow.ActionProceed {
		if notice := strings.TrimSpace(ms.eng.Runner.ContextFitNotice()); notice != "" {
			ms.emit(protocol.Event{
				Type: protocol.EventInfo,
				Text: notice + "\n",
			})
		}
	}

	snap := ms.statusSnapshot()
	ms.emit(protocol.Event{
		Type:   protocol.EventStatus,
		Status: &snap,
	})

	return protocol.PlanRespondResult{
		TurnID: turnID,
		Mode:   ms.eng.Runner.InteractionMode().String(),
	}, nil
}

func (ms *managedSession) emitPlanResponseScrollback(action string, card planflow.Card, commentCount int, rawPrompt string) {
	role := planScrollbackRole(action)
	ms.emit(protocol.Event{
		Type:           protocol.EventScrollback,
		ScrollbackRole: role,
		Text:           rawPrompt,
		Plan: &protocol.PlanCard{
			Path:     card.Path,
			Title:    card.Title,
			Comments: commentCount,
		},
	})
}

func planScrollbackRole(action string) string {
	if action == planflow.ActionFeedback {
		return "plan_feedback"
	}
	return "plan_proceed"
}

func (ms *managedSession) planTitleForPath(relPath string) string {
	cards := agent.PresentedPlansFromHistory(ms.eng.Runner.History())
	for i := len(cards) - 1; i >= 0; i-- {
		if cards[i].Path == relPath && cards[i].Title != "" {
			return cards[i].Title
		}
	}
	return ""
}

// buildSnapshotTranscript maps Runner history into Protocol v2 TranscriptEntry
// items, reconstructing plan presentation cards ("plan") from succeeded
// present_plan tool calls and plan review chips ("plan_proceed",
// "plan_feedback") from Go-templated user prompts.
func buildSnapshotTranscript(hist []provider.Message) []protocol.TranscriptEntry {
	byID := make(map[string]map[string]any)
	var byOrder []map[string]any
	for _, msg := range hist {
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
	orderIdx := 0

	transcript := make([]protocol.TranscriptEntry, 0, len(hist))
	for _, msg := range hist {
		var textParts []string
		for _, p := range msg.Parts {
			if p.Text != "" {
				textParts = append(textParts, p.Text)
			}
		}
		joined := strings.TrimSpace(strings.Join(textParts, "\n"))

		if msg.Role == provider.RoleUser {
			if msg.Origin == session.OriginHarness || joined == "" {
				continue
			}
			if kind, card, count, ok := planflow.ParseResponse(joined); ok {
				transcript = append(transcript, protocol.TranscriptEntry{
					Role: planScrollbackRole(kind),
					Text: joined,
					Plan: &protocol.PlanCard{
						Path:     card.Path,
						Title:    card.Title,
						Comments: count,
					},
				})
				continue
			}
			origin := ""
			switch msg.Origin {
			case session.OriginTeamLead, session.OriginGoogleChat:
				origin = msg.Origin
			}
			transcript = append(transcript, protocol.TranscriptEntry{Role: "user", Origin: origin, Text: joined})
			continue
		}

		if joined != "" {
			transcript = append(transcript, protocol.TranscriptEntry{Role: "assistant", Text: joined})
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
			if card, ok := agent.PlanCardFromCallAndResponse(p.FunctionCall, resp); ok {
				transcript = append(transcript, protocol.TranscriptEntry{
					Role: "plan",
					Text: card.Title,
					Plan: &protocol.PlanCard{
						Path:    card.Path,
						Title:   card.Title,
						Summary: card.Summary,
					},
				})
			}
		}
	}
	return transcript
}
