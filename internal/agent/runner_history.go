package agent

import (
	"context"
	"errors"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/contextmgmt"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
)

// dropUnreplayedReasoning clears stored reasoning when the live model will not
// receive it, so context budgeting only counts tokens that go on the wire.
// History gains reasoning only under a model that replays it, so this matters
// after a switch to a model that does not, or after --resume restores
// recorded reasoning. Reasoning is excluded from prefix fingerprints when
// replay is off, so the strip never registers as a cache break.
func (r *Runner) dropUnreplayedReasoning() {
	r.modelMu.RLock()
	model := r.model
	r.modelMu.RUnlock()
	settings := r.settingsSnapshot()
	pid := config.NormalizeProviderID(r.activeProviderID())
	if config.ResolveModelWireFormat(settings, pid, model) == config.WireFormatAnthropic {
		// Anthropic tool loops must always keep thinking + redacted_thinking
		// blocks in history; a "none" policy only omits completed earlier
		// turns on the wire (see messagesToAnthropicMessages).
		return
	}
	if keep, _, _ := config.ResolveReasoningHistory(settings, pid, model); keep {
		return
	}
	r.historyMu.Lock()
	defer r.historyMu.Unlock()
	// Strip only same-provider (or legacy unprovenanced) messages so switching
	// Anthropic -> Gemini -> Anthropic never destroys Anthropic thinking blocks;
	// FilterHistoryForTarget handles cross-provider isolation on the wire.
	var updated []provider.Message
	for i, msg := range r.history {
		if msg.Role != provider.RoleModel || msg.Wire == config.WireFormatAnthropic {
			if updated != nil {
				updated = append(updated, msg)
			}
			continue
		}
		normMsgProv := config.NormalizeProviderID(msg.Provider)
		if normMsgProv != "" && pid != "" && normMsgProv != pid {
			if updated != nil {
				updated = append(updated, msg)
			}
			continue
		}
		single, n := contextmgmt.StripAllReasoning([]provider.Message{msg})
		if n > 0 {
			if updated == nil {
				updated = make([]provider.Message, i, len(r.history))
				copy(updated, r.history[:i])
			}
			updated = append(updated, single[0])
		} else if updated != nil {
			updated = append(updated, msg)
		}
	}
	if updated != nil {
		r.history = updated
	}
}

func (r *Runner) appendModelMessageWithReasoning(
	text, reasoning string,
	toolCalls []provider.ToolCall,
	providerID, model string,
	wire config.WireFormat,
	telemetry ...*session.RoundTelemetry,
) {
	parts := make([]provider.Part, 0, 1+len(toolCalls))
	if text != "" || reasoning != "" {
		parts = append(parts, provider.Part{Text: text, Reasoning: reasoning})
	}
	for _, call := range toolCalls {
		callCopy := call
		parts = append(parts, provider.Part{FunctionCall: &callCopy})
	}
	if len(parts) == 0 {
		// Preserve round telemetry (tokens, reasoning count, latency, cost) in
		// the session recorder even when nothing replayable goes into r.history
		// (e.g. reasoning-only turn with KeepReasoningHistory == false).
		if r.sessionRecorder != nil && len(telemetry) > 0 && telemetry[0] != nil {
			r.sessionRecorder.RecordModelMessage(text, toolCalls, telemetry...)
		}
		return
	}
	r.historyMu.Lock()
	r.history = append(r.history, provider.Message{
		Role:     provider.RoleModel,
		Parts:    parts,
		Provider: config.NormalizeProviderID(providerID),
		Model:    model,
		Wire:     wire,
	})
	r.historyMu.Unlock()
	if r.sessionRecorder != nil {
		r.sessionRecorder.RecordModelMessage(text, toolCalls, telemetry...)
	}
}

// recordBranch samples the git branch for the workspace at the start of a turn
// and appends a $set line only when it changed since the last recorded value.
// It is best-effort: a non-git workspace yields "" (recorded once so the
// metadata reflects "no branch") and a recorder failure is never surfaced,
// since the branch is display-only metadata.
func (r *Runner) recordBranch() {
	if r.sessionRecorder == nil {
		return
	}
	branch := session.CurrentBranch(r.workDir)
	if branch == r.lastBranch {
		return
	}
	if err := r.sessionRecorder.SetBranch(branch); err == nil {
		r.lastBranch = branch
	}
}

// appendModelParts stores the provider's verbatim model parts (preserving
// Gemini/Anthropic signatures) in history along with provider/model/wire
// provenance. text and toolCalls are passed through to the session recorder,
// which persists the provider-neutral projection; signatures are not yet
// persisted across resume (tracked separately).
func (r *Runner) appendModelParts(
	parts []provider.Part,
	text string,
	toolCalls []provider.ToolCall,
	providerID, model string,
	wire config.WireFormat,
	telemetry ...*session.RoundTelemetry,
) {
	if len(parts) == 0 {
		// Preserve round telemetry (tokens, reasoning count, latency, cost) in
		// the session recorder even when nothing replayable goes into r.history
		// (e.g. reasoning-only turn with KeepReasoningHistory == false).
		if r.sessionRecorder != nil && len(telemetry) > 0 && telemetry[0] != nil {
			r.sessionRecorder.RecordModelMessage(text, toolCalls, telemetry...)
		}
		return
	}
	r.historyMu.Lock()
	r.history = append(r.history, provider.Message{
		Role:     provider.RoleModel,
		Parts:    parts,
		Provider: config.NormalizeProviderID(providerID),
		Model:    model,
		Wire:     wire,
	})
	r.historyMu.Unlock()
	if r.sessionRecorder != nil {
		r.sessionRecorder.RecordModelMessage(text, toolCalls, telemetry...)
	}
}

// completeInterruptedToolResponses returns one FunctionResponse per call in
// calls' exact order (AD-052). Completed calls keep their partial results;
// interrupted or unstarted calls receive a synthetic error response so the
// model's FunctionCall message in history stays paired across providers.
func completeInterruptedToolResponses(
	calls []provider.ToolCall,
	partial []provider.FunctionResponse,
	cause error,
) []provider.FunctionResponse {
	if len(calls) == 0 {
		return nil
	}
	byID := make(map[string]provider.FunctionResponse, len(partial))
	byName := make(map[string][]provider.FunctionResponse, len(partial))
	for _, resp := range partial {
		if resp.CallID != "" {
			if _, exists := byID[resp.CallID]; !exists {
				byID[resp.CallID] = resp
			}
			continue
		}
		if resp.Name != "" {
			byName[resp.Name] = append(byName[resp.Name], resp)
		}
	}
	msg := "tool execution canceled by user"
	if cause != nil && !errors.Is(cause, context.Canceled) {
		msg = cause.Error()
	}
	out := make([]provider.FunctionResponse, 0, len(calls))
	for _, call := range calls {
		if call.ID != "" {
			if resp, ok := byID[call.ID]; ok {
				out = append(out, resp)
				continue
			}
		} else if call.Name != "" {
			if queue := byName[call.Name]; len(queue) > 0 {
				out = append(out, queue[0])
				if len(queue) == 1 {
					delete(byName, call.Name)
				} else {
					byName[call.Name] = queue[1:]
				}
				continue
			}
		}
		out = append(out, provider.FunctionResponse{
			Name:     call.Name,
			CallID:   call.ID,
			Response: map[string]any{"error": msg},
		})
	}
	return out
}

func (r *Runner) appendFunctionResponses(responses []provider.FunctionResponse) {
	if len(responses) == 0 {
		return
	}
	parts := make([]provider.Part, 0, len(responses))
	toolResults := make([]session.ToolResultTelemetry, 0, len(responses))
	for _, resp := range responses {
		respCopy := resp
		parts = append(parts, provider.Part{FunctionResponse: &respCopy})

		tr := session.ToolResultTelemetry{
			ID:         resp.CallID,
			Name:       resp.Name,
			DurationMs: resp.Duration.Milliseconds(),
			Status:     "ok",
		}
		if _, hasErr := resp.Response["error"]; hasErr {
			tr.Status = "error"
		}
		if code, ok := resp.Response["code"].(string); ok && code != "" {
			tr.Code = code
			if code == "HOOK_DENIED" || code == "MODE_RESTRICTION" || code == "PROJECT_BOUNDARY_DENIED" || code == "PERMISSION_DENIED" {
				tr.Status = "denied"
			}
		}
		if exitCode, ok := resp.Response["exit_code"].(int); ok {
			tr.ExitCode = &exitCode
		} else if exitCodeF, ok := resp.Response["exit_code"].(float64); ok {
			ec := int(exitCodeF)
			tr.ExitCode = &ec
		}
		toolResults = append(toolResults, tr)
	}
	r.historyMu.Lock()
	r.history = append(r.history, provider.Message{
		Role:  provider.RoleUser,
		Parts: parts,
	})
	r.historyMu.Unlock()
	if r.sessionRecorder != nil {
		r.sessionRecorder.RecordFunctionResponses(responses, toolResults)
	}
}

func (r *Runner) setState(state State) {
	r.stateMu.Lock()
	r.state = state
	r.stateMu.Unlock()
}

// ClearHistory wipes the in-memory conversation history so the next turn starts fresh.
func (r *Runner) ClearHistory() {
	r.historyMu.Lock()
	defer r.historyMu.Unlock()
	r.history = r.history[:0]
	r.turnCounter = 0
	r.hookTurnIndex = 0
	r.userTurnCount = 0
	r.resetSubagentAttempts()
	r.prefixDet.reset()
	r.metrics.resetCacheBreaks()
	r.metrics.setContextTokens(0)
}

// History returns a defensive copy of the current conversation history. The
// copy is shallow (Part slices are shared), which is sufficient for read-only
// consumers such as /chat share and /chat debug; callers must not mutate the
// returned messages in place. Safe to call concurrently with a streaming turn:
// historyMu guards the slice header against the turn goroutine's appends.
func (r *Runner) History() []provider.Message {
	r.historyMu.RLock()
	defer r.historyMu.RUnlock()
	return append([]provider.Message(nil), r.history...)
}

// lastAssistantText returns the concatenated text of the most recent model
// message in history, or "" when there is none. Tool-call and tool-response
// parts (which carry no Text) are ignored.
func lastAssistantText(history []provider.Message) string {
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].Role != provider.RoleModel {
			continue
		}
		var b strings.Builder
		for _, p := range history[i].Parts {
			if p.Text != "" {
				if b.Len() > 0 {
					b.WriteString("\n")
				}
				b.WriteString(p.Text)
			}
		}
		if b.Len() > 0 {
			return b.String()
		}
	}
	return ""
}

// LastAssistantText returns the text of the most recent assistant (model) turn,
// or "" when none exists. historyMu is held for the read so it is safe to call
// concurrently with a streaming turn.
func (r *Runner) LastAssistantText() string {
	r.historyMu.RLock()
	defer r.historyMu.RUnlock()
	return lastAssistantText(r.history)
}

// FinalAssistantTurnText returns the text of the final message in history when
// it is a model turn, or "" when the turn ended without appending assistant
// text (for example after an empty reply following a tool call or harness
// nudge). Used by subagent hand-off classification so preamble text emitted
// alongside an earlier tool call cannot mask an empty closing reply.
func (r *Runner) FinalAssistantTurnText() string {
	r.historyMu.RLock()
	defer r.historyMu.RUnlock()
	if len(r.history) == 0 || r.history[len(r.history)-1].Role != provider.RoleModel {
		return ""
	}
	var b strings.Builder
	for _, p := range r.history[len(r.history)-1].Parts {
		if p.Text != "" {
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// firstUserText returns the text of the first user message in history, used as
// the request half of the exchange the auto-title is generated from.
func (r *Runner) firstUserText() string {
	r.historyMu.RLock()
	defer r.historyMu.RUnlock()
	for _, m := range r.history {
		if m.Role != provider.RoleUser {
			continue
		}
		var b strings.Builder
		for _, p := range m.Parts {
			if p.Text != "" {
				if b.Len() > 0 {
					b.WriteString("\n")
				}
				b.WriteString(p.Text)
			}
		}
		if b.Len() > 0 {
			return b.String()
		}
	}
	return ""
}

// ReplaceHistory swaps the in-memory conversation history for a copy of h,
// resets the context turn counter, and optionally sets the session grants.
// Between-turns contract, like ClearHistory.
func (r *Runner) ReplaceHistory(h []provider.Message, grants []string) {
	r.historyMu.Lock()
	r.history = append([]provider.Message(nil), h...)
	r.turnCounter = 0
	turns := countUserTurns(r.history)
	r.hookTurnIndex = turns
	r.userTurnCount = turns
	r.historyMu.Unlock()
	if turns > 0 {
		r.firstTurnOnce.Do(func() {})
	}
	r.regMu.Lock()
	r.initialSessionGrants = append([]string(nil), grants...)
	r.regMu.Unlock()
	r.attachInteractionModeGate() // Recreate scheduler to adopt new grants
	r.syncContextGauge()
}

// SessionGrants returns a copy of the current session tool grants.
func (r *Runner) SessionGrants() []string {
	r.regMu.RLock()
	defer r.regMu.RUnlock()
	if r.scheduler == nil {
		return nil
	}
	return r.scheduler.SessionGrants()
}
