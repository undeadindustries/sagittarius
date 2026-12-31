package agent

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/contextmgmt"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

const requestBudgetDroppedFmt = "Context exceeded the model window. Dropped %d oldest messages to continue; /clear starts fresh."

// prepareContext applies the local-context defenses (ejection, masking, and
// over-budget compression) to history before each generate request. It runs at
// the top of every tool round, so it acts as both the pre-turn and post-tool
// hook. Defenses degrade gracefully: on error the runner proceeds with whatever
// history PrepareTurn returns. A nil ContextManager makes this a no-op.
//
// out, when non-nil, receives one line naming a compression failure. A rejected
// summarizer request (a malformed replayed tool call, an over-window
// summarizer prompt) used to be a slog line only, so the user saw a session
// that simply stopped shrinking and then started failing.
func (r *Runner) prepareContext(ctx context.Context, out chan<- ui.StreamEvent) {
	mgr := r.contextManager()
	if mgr == nil {
		return
	}
	// Snapshot under the lock, run PrepareTurn (which may do network I/O for
	// compression) off-lock, then publish the result under the lock. Keeping the
	// critical sections to header reads/writes avoids holding historyMu across I/O.
	r.historyMu.RLock()
	current := r.history
	counter := r.turnCounter
	r.historyMu.RUnlock()

	prepared, rep, err := mgr.PrepareTurnWithReport(ctx, current, counter)

	r.historyMu.Lock()
	r.turnCounter++
	if prepared != nil {
		if delta := len(current) - len(prepared); delta > 0 {
			r.turnStartHistoryIdx = max(0, r.turnStartHistoryIdx-delta)
		}
		r.history = prepared
	}
	r.historyMu.Unlock()
	if rep.Compressed {
		r.recordCompressionOutcome(prepared, rep.CompressionInfo, "auto")
		r.refreshSystemAtRebuild("compression")
	} else if reason := rep.PrimaryBreakReason(); reason != "" {
		r.prefixDet.noteExpectedBreak(reason)
	}
	if err != nil {
		// PrepareTurn already logged; proceed with the (best-effort) history.
		// The latch means this fires once: after it, Compress takes the
		// truncation-only path and returns no error.
		if out != nil {
			ev := ui.StreamEvent{
				Type: ui.StreamInfo,
				Text: fmt.Sprintf("Context compression failed: %v. Falling back to truncation for this session.\n", err),
			}
			// Never block a cancelled turn on a consumer that has stopped
			// reading; the failure is already in the log.
			select {
			case <-ctx.Done():
			case out <- ev:
			}
		}
		return
	}
	r.syncContextGauge()
}

func (r *Runner) attachContextManagerHooks(mgr *contextmgmt.Manager) {
	if mgr == nil {
		return
	}
	mgr.SetRequestOverheadFn(r.currentRequestOverhead)
	if !mgr.HasSaveTruncated() {
		mgr.SetSaveTruncatedFn(r.saveSpillOffload)
	}
}

func (r *Runner) mintSpillOffloadPath() string {
	return tools.NewSpillPath(r.spillDir)
}

func (r *Runner) flushPendingOffloads(offloads []contextmgmt.PendingOffload) {
	if len(offloads) == 0 {
		return
	}
	host := r.workspace.Host()
	for _, item := range offloads {
		if item.Path == "" {
			continue
		}
		if err := tools.WriteSpillArtifact(host, item.Path, []byte(item.Content)); err != nil {
			slog.Warn("context: write spill offload failed", "path", item.Path, "error", err)
		}
	}
}

func (r *Runner) saveSpillOffload(content, _ string) (string, error) {
	p := r.mintSpillOffloadPath()
	if p == "" {
		return "", nil
	}
	if err := tools.WriteSpillArtifact(r.workspace.Host(), p, []byte(content)); err != nil {
		slog.Warn("context: write compressed tool offload failed", "path", p, "error", err)
		return "", nil
	}
	return p, nil
}

// SetContextManager swaps the active context manager. It is called after a
// provider change so local-context defenses match the new wire format: a nil
// manager (e.g. switching to openai-responses) makes context management a pure
// pass-through.
func (r *Runner) SetContextManager(mgr *contextmgmt.Manager) {
	r.attachContextManagerHooks(mgr)
	r.ctxMgrMu.Lock()
	r.ctxMgr = mgr
	r.ctxMgrMu.Unlock()
	// A model/provider switch builds a fresh manager; reset anyway so a
	// reused instance does not keep a prior summarizer-failure latch or stale
	// tokenizer calibration.
	mgr.ResetCompressionFailure()
	mgr.ResetCalibration()
	// Before the first turn reports provider InputTokens (e.g. immediately
	// after --resume), re-sync the context gauge so the footer reflects the
	// manager's cold-start tokenizer scale (such as Opus 5.5's 1.5x).
	if r.metrics != nil && r.metrics.snapshot().LastInputTokens == 0 {
		r.syncContextGauge()
	}
}

// SeedCalibrationFromRecord seeds the active context manager's tokenizer
// calibration from the latest round in rec that ran against the same provider
// and model. When a session is resumed on the same endpoint, turn one keeps the
// learned ratio instead of dropping back to a cold-start guess.
func (r *Runner) SeedCalibrationFromRecord(rec *session.ConversationRecord) {
	if r == nil || rec == nil {
		return
	}
	mgr := r.contextManager()
	if mgr == nil || !mgr.Enabled() {
		return
	}
	activeProv := config.NormalizeProviderID(r.activeProviderID())
	activeModel := strings.TrimSpace(r.Model())
	if activeModel == "" {
		return
	}
	for i := len(rec.Messages) - 1; i >= 0; i-- {
		rnd := rec.Messages[i].Round
		if rnd == nil || rnd.EstimateScale <= 0 {
			continue
		}
		if config.NormalizeProviderID(rnd.Provider) == activeProv && strings.TrimSpace(rnd.Model) == activeModel {
			mgr.SeedCalibration(rnd.EstimateScale)
			r.syncContextGauge()
			return
		}
	}
}

func (r *Runner) currentRequestOverhead() int {
	raw := int(r.cachedRawOverhead.Load())
	if raw <= 0 {
		r.modelMu.RLock()
		sys := r.system
		toolsDisabled := r.toolsDisabled
		r.modelMu.RUnlock()
		var decls []provider.ToolDeclaration
		if !toolsDisabled {
			decls = r.toolRegistry().ListDeclarationsForMode(r.InteractionMode())
		}
		raw = contextmgmt.EstimateRequestOverhead(sys, decls)
		if raw > 0 {
			r.cachedRawOverhead.Store(int64(raw))
		}
	}
	if mgr := r.contextManager(); mgr != nil && mgr.Enabled() && raw > 0 {
		scale := mgr.EstimateScale()
		if scale > 1.0 {
			return int(math.Ceil(float64(raw) * scale))
		}
	}
	return raw
}

func (r *Runner) recordCompressionOutcome(history []provider.Message, info contextmgmt.CompressionInfo, reason string) {
	if r.sessionRecorder == nil {
		return
	}
	r.sessionRecorder.RecordEvent("compression", map[string]any{
		"reason":          reason,
		"status":          int(info.Status),
		"original_tokens": info.OriginalTokenCount,
		"new_tokens":      info.NewTokenCount,
		"chunks_dropped":  info.ChunksDropped,
		"kept_messages":   info.KeptCount,
	})
	if info.Status == contextmgmt.Compressed && info.Summary != "" {
		r.sessionRecorder.RecordCompaction(info.Summary, info.KeptCount, reason)
		return
	}
	r.recordHistoryCompactionMarker(history, reason)
}

func (r *Runner) recordHistoryCompactionMarker(history []provider.Message, reason string) {
	if r.sessionRecorder == nil || len(history) == 0 {
		return
	}
	if summary, ok := contextmgmt.ExtractCompactedSummary(history); ok {
		r.sessionRecorder.RecordCompaction(summary, len(history)-2, reason)
		return
	}
	r.sessionRecorder.RecordCompaction("", len(history), reason)
}

func (r *Runner) contextManager() *contextmgmt.Manager {
	r.ctxMgrMu.RLock()
	defer r.ctxMgrMu.RUnlock()
	return r.ctxMgr
}

func (r *Runner) estimateFn() contextmgmt.EstimateFn {
	if mgr := r.contextManager(); mgr != nil && mgr.Enabled() {
		return mgr.EstimateTokens
	}
	return contextmgmt.EstimateTokens
}

func (r *Runner) estimateMessages(messages []provider.Message) int {
	est := r.estimateFn()
	total := 0
	for i := range messages {
		total += est(messages[i].Parts)
	}
	return total
}

func (r *Runner) estimateRequestOverhead(system string, decls []provider.ToolDeclaration) int {
	if mgr := r.contextManager(); mgr != nil && mgr.Enabled() {
		return mgr.EstimateOverhead(system, decls)
	}
	return contextmgmt.EstimateRequestOverhead(system, decls)
}

// enforceRequestBudget executes the pre-flight budget ladder before sending a request.
// It counts system instruction, tool declarations, and reserved response tokens,
// and truncates or caps history to ensure the outbound request fits the model window.
func (r *Runner) enforceRequestBudget(req *provider.GenerateRequest, out chan<- ui.StreamEvent) *provider.GenerateRequest {
	if req == nil {
		return req
	}
	mgr := r.contextManager()
	if mgr == nil || !mgr.Enabled() {
		return req
	}
	rawOverhead := contextmgmt.EstimateRequestOverhead(req.SystemInstruction, req.Tools)
	if rawOverhead > 0 {
		r.cachedRawOverhead.Store(int64(rawOverhead))
	}
	overhead := r.estimateRequestOverhead(req.SystemInstruction, req.Tools)
	target := mgr.MessageBudget(overhead)
	if target <= 0 {
		return req
	}
	est := r.estimateFn()
	if r.estimateMessages(req.Messages) <= target {
		return req
	}

	r.historyMu.Lock()
	res := contextmgmt.TruncateHistoryToFit(r.history, target, est)
	if res.DroppedCount > 0 {
		r.history = res.NewHistory
		if r.sessionRecorder != nil {
			r.sessionRecorder.RecordEvent("truncation", map[string]any{
				"dropped_count":   res.DroppedCount,
				"new_token_count": res.NewTokenCount,
				"target_tokens":   target,
			})
		}
	}

	cappedCount := 0
	var offloads []contextmgmt.PendingOffload
	if res.NewTokenCount > target {
		cappedCount, offloads = r.capOversizedHistoryLocked(target)
		if cappedCount > 0 && r.sessionRecorder != nil {
			r.sessionRecorder.RecordEvent("capping", map[string]any{
				"capped_count":  cappedCount,
				"target_tokens": target,
			})
		}
	}
	r.historyMu.Unlock()

	r.flushPendingOffloads(offloads)

	if res.DroppedCount == 0 && cappedCount == 0 {
		return req
	}
	if res.DroppedCount > 0 {
		r.historyMu.RLock()
		snap := append([]provider.Message(nil), r.history...)
		r.historyMu.RUnlock()
		r.recordHistoryCompactionMarker(snap, "truncation")
	}
	r.refreshSystemAtRebuild("truncation")

	var infoText string
	switch {
	case res.DroppedCount > 0 && cappedCount > 0:
		infoText = fmt.Sprintf("Context budget exceeded: dropped %d oldest message(s) and capped %d oversized message(s) to fit model window.", res.DroppedCount, cappedCount)
	case res.DroppedCount > 0:
		infoText = fmt.Sprintf(requestBudgetDroppedFmt, res.DroppedCount)
	case cappedCount > 0 && len(offloads) > 0:
		infoText = fmt.Sprintf("Context budget exceeded: capped %d oversized message(s) with file offload to fit model window.", cappedCount)
	case cappedCount > 0:
		infoText = fmt.Sprintf("Context budget exceeded: capped %d oversized message(s) to fit model window.", cappedCount)
	}

	if out != nil && infoText != "" {
		out <- ui.StreamEvent{
			Type: ui.StreamInfo,
			Text: infoText,
		}
	}
	r.syncContextGauge()
	return r.buildGenerateRequest()
}

// capOversizedHistoryLocked is the last budget rung, for when dropping whole
// turns cannot fit the window because the current turn itself is too large.
// It returns how many messages were capped and any pending spill offloads to
// persist after releasing historyMu. Callers must hold historyMu.
func (r *Runner) capOversizedHistoryLocked(target int) (int, []contextmgmt.PendingOffload) {
	capRes := contextmgmt.CapOversizedMessages(r.history, target, r.estimateFn(), r.mintSpillOffloadPath)
	if capRes.CappedCount > 0 {
		r.history = capRes.NewHistory
	}
	return capRes.CappedCount, capRes.Offloads
}

func (r *Runner) buildGenerateRequest() *provider.GenerateRequest {
	r.modelMu.RLock()
	model := r.model
	system := r.system
	toolsDisabled := r.toolsDisabled
	r.modelMu.RUnlock()
	settings := r.settingsSnapshot()
	providerID := r.activeProviderID()
	r.historyMu.RLock()
	messages := append([]provider.Message(nil), r.history...)
	r.historyMu.RUnlock()
	messages, trimmed := trimTrailingModelText(messages)
	if trimmed > 0 {
		r.prefixDet.noteExpectedBreak("trailing-model-trim")
		slog.Warn("request: dropped trailing assistant text; a request must end on a user or tool message",
			"count", trimmed, "provider", providerID, "model", model)
	}
	targetWire := config.ResolveModelWireFormat(settings, providerID, model)
	messages = provider.FilterHistoryForTarget(messages, providerID, model, targetWire)
	if notice, ok := r.takeScratchpadClearedNotice(); ok {
		if n := len(messages); n > 0 && messages[n-1].Role == provider.RoleUser && len(messages[n-1].Parts) > 0 {
			lastParts := append([]provider.Part(nil), messages[n-1].Parts...)
			if lastParts[len(lastParts)-1].Text != "" {
				lastParts[len(lastParts)-1].Text += "\n\n" + notice
			} else {
				lastParts = append(lastParts, provider.Part{Text: notice})
			}
			messages[n-1].Parts = lastParts
		} else {
			messages = append(messages, provider.Message{
				Role:  provider.RoleUser,
				Parts: []provider.Part{{Text: notice}},
			})
		}
	}
	var reqTools []provider.ToolDeclaration
	if !toolsDisabled {
		reqTools = r.toolRegistry().ListDeclarationsForMode(r.InteractionMode())
	}
	req := &provider.GenerateRequest{
		Model:             model,
		SystemInstruction: system,
		Messages:          messages,
		Tools:             reqTools,
	}
	if settings != nil {
		if inst := settings.ProviderInstance(providerID); inst != nil {
			if mc, ok := config.LookupModelConfig(inst, model); ok {
				if mc.MaxOutputTokens != nil && *mc.MaxOutputTokens > 0 {
					req.ModelMaxOutputTokens = *mc.MaxOutputTokens
				}
				switch targetWire {
				case config.WireFormatAnthropic:
					req.ModelThinkingTypes = mc.ThinkingTypes
					req.ModelSupportedEfforts = mc.ReasoningEfforts
				case config.WireFormatOpenAIChat:
					req.ModelSupportedEfforts = mc.ReasoningEfforts
					req.ModelReasoningSupportsMaxTokens = mc.ReasoningSupportsMaxTokens
				}
			}
		}
	}
	// Resolve temperature against the live model so mid-session model changes
	// (mode routing) apply the right sampling without rebuilding the generator.
	req.Temperature = config.ResolveEffectiveTemperature(settings, providerID, model)
	keepReasoning, _, templateKwargs := config.ResolveReasoningHistory(settings, providerID, model)
	req.KeepReasoningHistory = keepReasoning
	req.ChatTemplateKwargs = templateKwargs
	// Resolve adaptive/fixed reasoning defaults per round so a mid-session
	// model or /reasoning change takes effect on the very next request; see
	// config.ResolveReasoningRequest for the precedence order.
	if resolution := config.ResolveReasoningRequest(settings, providerID, model, r.reasoningEffortOverride); resolution != nil {
		req.Reasoning = &provider.ReasoningRequest{Effort: resolution.Effort, Enabled: resolution.Enabled}
	}
	// Ask for readable reasoning text whenever reasoning is actually enabled for
	// this round, not only when the thinking box happens to be visible. The UI
	// infers "Thinking…" from arriving reasoning deltas, so gating the request on
	// display made the status label lie whenever the box was collapsed, and made
	// Ctrl+T mutate the request body instead of just toggling a view. This costs
	// nothing: both Gemini and OpenAI bill the full reasoning trace whether or
	// not the summary is returned. ResolveShowThinking is kept as an additional
	// trigger so a model with no reasoning rule (config.ModelReasoningRule
	// matches families, not every id) does not lose thoughts it receives today.
	req.IncludeThoughts = config.ResolveShowThinking(settings, providerID, model) ||
		req.Reasoning.ProducesReasoning()
	// Advertise any configured budget on every request, whether or not it is
	// also enforced client-side: a server that enforces it natively steers the
	// model into wrapping up mid-generation, which is always better than
	// cutting a stream after the fact.
	budgetTokens, _ := config.ResolveThinkingBudget(settings, providerID, model)
	req.ThinkingBudgetTokens = budgetTokens
	if note, ok := r.peekThinkingCut(); ok {
		req.Messages = append(req.Messages, provider.Message{
			Role:  provider.RoleUser,
			Parts: []provider.Part{{Text: note}},
		})
		req.IncludeThoughts = false
		req.ThinkingBudgetTokens = 0
		if effort, mandatory := mandatoryThinkingRetryEffort(settings, providerID, model); mandatory {
			if effort != "" {
				req.Reasoning = &provider.ReasoningRequest{Effort: effort, Enabled: true}
			}
		} else {
			req.SuppressThinking = true
		}
	}
	effectiveMaxOut := 0
	if req.MaxOutputTokens != nil && *req.MaxOutputTokens > 0 {
		effectiveMaxOut = int(*req.MaxOutputTokens)
	} else if req.ModelMaxOutputTokens > 0 {
		effectiveMaxOut = req.ModelMaxOutputTokens
	} else if targetWire == config.WireFormatAnthropic {
		effectiveMaxOut = provider.AnthropicDefaultMaxTokens
	}
	if effectiveMaxOut > 0 {
		if mgr := r.contextManager(); mgr != nil && mgr.ContextLimit() > 0 {
			estIn := r.estimateMessages(req.Messages) + r.estimateRequestOverhead(req.SystemInstruction, req.Tools)
			clamped := provider.ClampMaxOutputTokens(mgr.ContextLimit(), estIn, effectiveMaxOut)
			if clamped > 0 && clamped < effectiveMaxOut {
				v := int32(clamped)
				req.MaxOutputTokens = &v
			}
		}
	}
	return req
}

// observeRoundPrefix records the outbound request's prefix fingerprint, logs
// any break, and enforces sagittarius.debug.assertPromptCache when enabled.
func (r *Runner) observeRoundPrefix(req *provider.GenerateRequest) (prefixObservation, error) {
	obs := r.prefixDet.observe(req)
	if !obs.Broken {
		return obs, nil
	}
	r.metrics.recordCacheBreak(obs.Round, obs.Reason, obs.BreakIndex)
	if obs.Unexpected {
		slog.Warn("unexpected prompt cache prefix break",
			"round", obs.Round, "reason", obs.Reason, "position", obs.BreakIndex)
		if config.ResolveAssertPromptCache(r.settingsSnapshot()) {
			return obs, fmt.Errorf("prompt cache assertion failed on round %d: %s at position %d",
				obs.Round, obs.Reason, obs.BreakIndex)
		}
	} else {
		slog.Debug("prompt cache prefix break",
			"round", obs.Round, "reason", obs.Reason, "position", obs.BreakIndex)
	}
	return obs, nil
}

// ContextCompressionAvailable reports whether manual /compress can run for the
// active provider. It is false for non openai-chat providers, whose context
// manager is nil or disabled.
func (r *Runner) ContextCompressionAvailable() bool {
	return r.contextManager().CompressionAvailable()
}

// ForceCompress summarizes the current conversation history immediately via the
// context manager, replacing r.history in place, and returns the compression
// info for UI reporting. It is a no-op (CompressionNoOp) when compression is
// unavailable.
//
// Manager.ForceCompress hands back the input history on a no-op, so history is
// replaced and a compaction recorded only when the status says history really
// changed. Recording a no-op as a compaction would write a bogus $compact
// marker and make resume skip messages that were never summarized.
//
// It must be called between turns. historyMu guards the snapshot and the
// publish; the compression call itself (which may do network I/O) runs off-lock.
func (r *Runner) ForceCompress(ctx context.Context) (contextmgmt.CompressionInfo, error) {
	r.historyMu.RLock()
	current := r.history
	r.historyMu.RUnlock()
	newHistory, info, err := r.contextManager().ForceCompress(ctx, current)
	if err != nil {
		return info, err
	}
	if newHistory != nil && compressionChangedHistory(info.Status) {
		r.historyMu.Lock()
		r.history = newHistory
		r.historyMu.Unlock()
		r.recordCompressionOutcome(newHistory, info, "manual")
		r.refreshSystemAtRebuild("compression")
		r.refreshContextGaugeAfterCompress(info)
	}
	return info, nil
}

// syncContextGauge re-estimates context fill from the live history so the footer
// reflects masking/compression/resume/clear without waiting for the next
// provider prompt_tokens.
func (r *Runner) syncContextGauge() {
	r.historyMu.RLock()
	msgs := r.history
	r.historyMu.RUnlock()
	if len(msgs) == 0 {
		r.metrics.setContextTokens(0)
		return
	}
	tok := r.estimateMessages(msgs)
	r.metrics.setContextTokens(tok)
}

// ContextFitNotice returns one line describing an over-window history, or ""
// when the conversation fits the live model, the history is empty, or the
// provider manages context server-side. Fitting stays lazy — the next turn
// compresses or truncates — so a switch tells the user what is coming instead of
// blocking on a summarizer call.
func (r *Runner) ContextFitNotice() string {
	budget := r.contextManager().BudgetLimit()
	if budget <= 0 {
		return ""
	}
	model := r.Model()
	r.historyMu.RLock()
	msgs := r.history
	r.historyMu.RUnlock()
	if len(msgs) == 0 {
		return ""
	}
	tokens := r.estimateMessages(msgs)
	if tokens <= budget {
		return ""
	}
	return fmt.Sprintf("History is about %s tokens; %s's usable window is about %s. It will be compressed or truncated on your next turn.",
		ui.CompactCount(tokens), model, ui.CompactCount(budget))
}

// compressionChangedHistory reports whether a compression status means the
// returned history differs from its input. Every other status returns the
// input unchanged, so callers must not publish or record it as a compaction.
func compressionChangedHistory(status contextmgmt.CompressionStatus) bool {
	return status == contextmgmt.Compressed || status == contextmgmt.ContentTruncated
}

// refreshContextGaugeAfterCompress updates the footer gauge from compression
// telemetry when available, matching gemini-cli's post-compress token refresh.
func (r *Runner) refreshContextGaugeAfterCompress(info contextmgmt.CompressionInfo) {
	if info.NewTokenCount > 0 && compressionChangedHistory(info.Status) {
		r.metrics.setContextTokens(info.NewTokenCount)
		return
	}
	r.syncContextGauge()
}
