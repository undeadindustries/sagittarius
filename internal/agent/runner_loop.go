package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/atmention"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/contextmgmt"
	"github.com/undeadindustries/sagittarius/internal/hooks"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/promptimg"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

// emptyModelReplyMsg is emitted when a turn's first reply has no text, no
// tool calls, and no reasoning. A silent StreamDone is how an over-window
// request looks on providers that return 200 with an empty body (AD-094 /
// AD-126). After tool work an empty reply is normal (Gemini often ends a tool
// loop that way), so that case gets emptySummaryNudge instead.
const emptyModelReplyMsg = "The model returned no content. This often means the request was larger than the model's context window."

// emptySummaryNudge asks once for the closing summary a model skipped after
// tool work, so the user learns what was done.
const emptySummaryNudge = "Your last reply was empty. In a few sentences, summarize what you did and the result."

// emptyCodingContinueNudge nudges a leased coding subagent that produced an
// empty (or reasoning-only) reply before writing any files to continue
// implementing its assigned deliverables instead of asking for a summary of
// nonexistent work.
const emptyCodingContinueNudge = "Your last reply was empty and you have not written any files yet. Continue executing your assigned task and write the required files inside your write lease, or report the blocker starting with OUTCOME: failed: <reason>."

// emptyParentContinueNudge nudges a solo parent runner whose last reply
// produced only internal reasoning or empty output before completing its task.
const emptyParentContinueNudge = "Your last turn produced no visible text or tool calls (only internal reasoning or an empty response). Continue executing the requested task — call tools if work remains — or provide your final text response."

// emptyReasoningReplyMsg ends a turn when a model repeatedly produces only
// internal reasoning without any visible response or tool calls.
const emptyReasoningReplyMsg = "The model produced internal reasoning but returned no visible response or tool calls after retrying."

// emptySummaryNotice ends a turn whose model stayed silent even after the
// nudge. The work is done, so this is information, not an error.
const emptySummaryNotice = "The model finished without a summary. The tool results above show what it did."

// truncatedToolCallErrorMsg is returned to the model in place of executing tool
// calls emitted alongside an output-token-limit finish reason (length / MAX_TOKENS).
const truncatedToolCallErrorMsg = "Tool call was not executed because the model response hit the output token limit (truncated arguments). Retry with a shorter call or split the change into smaller steps."

// TurnActive reports whether a turn (or session switch holding the turn guard)
// is currently executing on r. Slash handlers such as /proceed consult this
// before mutating session mode so an active plan turn cannot be escalated to
// agent mode mid-flight.
func (r *Runner) TurnActive() bool {
	return r.turnActive.Load()
}

// RunTurn handles one user message and streams assistant output events.
func (r *Runner) RunTurn(ctx context.Context, userInput string) (<-chan ui.StreamEvent, error) {
	return r.RunTurnParts(ctx, ui.Prompt{Text: userInput})
}

// RunTurnParts handles one structured user turn (text plus optional inline
// images) and streams assistant output events.
func (r *Runner) RunTurnParts(ctx context.Context, promptIn ui.Prompt) (<-chan ui.StreamEvent, error) {
	userInput := strings.TrimSpace(promptIn.Text)
	if userInput == "" && len(promptIn.Images) == 0 {
		ch := make(chan ui.StreamEvent, 1)
		close(ch)
		return ch, nil
	}
	if userInput == "" {
		userInput = "(image)"
	}

	if _, err := r.generator(); err != nil {
		ch := make(chan ui.StreamEvent, 2)
		ch <- ui.StreamEvent{Type: ui.StreamError, Err: err}
		ch <- ui.StreamEvent{Type: ui.StreamDone}
		close(ch)
		return ch, nil
	}

	if !r.turnActive.CompareAndSwap(false, true) {
		ch := make(chan ui.StreamEvent, 2)
		ch <- ui.StreamEvent{Type: ui.StreamError, Err: errors.New("a turn is already in progress")}
		ch <- ui.StreamEvent{Type: ui.StreamDone}
		close(ch)
		return ch, nil
	}
	r.ClearPauseRequest()

	var parts []provider.Part
	images := append([]ui.Image(nil), promptIn.Images...)
	if r.isSubagent() {
		parts = []provider.Part{{Text: userInput}}
	} else {
		var extraImgs []ui.Image
		userInput, extraImgs = pullImageMentions(r.workspace, userInput)
		images = append(images, extraImgs...)

		var err error
		parts, err = atmention.Expand(r.workspace, userInput, r.skillResolver())
		if err != nil {
			r.turnActive.Store(false)
			ch := make(chan ui.StreamEvent, 2)
			ch <- ui.StreamEvent{Type: ui.StreamError, Err: err}
			ch <- ui.StreamEvent{Type: ui.StreamDone}
			close(ch)
			return ch, nil
		}
	}

	for _, img := range images {
		normMIME := promptimg.NormalizeMIME(img.MIMEType)
		if err := promptimg.ValidateInline(normMIME, len(img.Data)); err != nil {
			r.turnActive.Store(false)
			ch := make(chan ui.StreamEvent, 2)
			ch <- ui.StreamEvent{Type: ui.StreamError, Err: err}
			ch <- ui.StreamEvent{Type: ui.StreamDone}
			close(ch)
			return ch, nil
		}
		parts = append(parts, provider.Part{InlineData: &provider.InlineData{
			MIMEType: normMIME,
			Data:     img.Data,
			Width:    img.Width,
			Height:   img.Height,
		}})
	}

	r.verboseLog.LogTurnStart(userInput)

	// Fire BeforeAgent hook before adding user prompt to history.
	hookResults, _ := r.FireHookEvent(ctx, hooks.EventBeforeAgent, "", func(inp *hooks.HookInput) {
		inp.Prompt = userInput
	}, nil)
	if err := ctx.Err(); err != nil {
		r.turnActive.Store(false)
		return nil, err
	}

	for _, res := range hookResults {
		if res.Output != nil {
			if res.Output.IsBlocking() || res.Output.ShouldStop() {
				r.turnActive.Store(false)
				reason := res.Output.EffectiveReason("Request denied by hook")
				ch := make(chan ui.StreamEvent, 2)
				ch <- ui.StreamEvent{Type: ui.StreamError, Err: errors.New(reason)}
				ch <- ui.StreamEvent{Type: ui.StreamDone}
				close(ch)
				return ch, nil
			}
			if addCtx := res.Output.AdditionalContext(); addCtx != "" {
				parts = append(parts, provider.Part{Text: "\n\n" + addCtx})
			}
		}
	}

	r.setState(StateIdle)
	r.metrics.recordTurn()
	r.resetEditLoopStats()
	r.clearThinkingCut()
	r.recordBranch()
	if notice, ok := r.takeScratchpadClearedNotice(); ok {
		if len(parts) > 0 && parts[len(parts)-1].Text != "" {
			parts[len(parts)-1].Text += "\n\n" + notice
		} else {
			parts = append(parts, provider.Part{Text: notice})
		}
	}
	isGenuineTurn := promptIn.Origin != session.OriginHarness && !isSlashOrQuestionText(userInput)
	r.historyMu.Lock()
	r.turnStartHistoryIdx = len(r.history)
	r.history = append(r.history, provider.Message{
		Role:   provider.RoleUser,
		Origin: promptIn.Origin,
		Parts:  parts,
	})
	turnNum := 0
	if isGenuineTurn {
		r.userTurnCount++
		turnNum = r.userTurnCount
	}
	r.hookTurnIndex++
	r.historyMu.Unlock()
	if isGenuineTurn && !r.isSubagent() && r.snap != nil {
		r.snap.BeginTurn(turnNum, userInput)
	}
	if r.sessionRecorder != nil {
		if len(images) == 0 {
			r.sessionRecorder.RecordUserMessageWithOrigin(userInput, promptIn.Origin)
		} else if r.sessionRecorder.Kind() == sessionKindEvaluator {
			r.sessionRecorder.RecordUserMessageWithOrigin(fmt.Sprintf("%s\n\n[Attached %d in-memory worker image(s) omitted from evaluator JSONL]", userInput, len(images)), promptIn.Origin)
		} else {
			recordParts := make([]provider.Part, 0, len(images)+1)
			recordParts = append(recordParts, provider.Part{Text: userInput})
			for _, img := range images {
				recordParts = append(recordParts, provider.Part{InlineData: &provider.InlineData{
					MIMEType: promptimg.NormalizeMIME(img.MIMEType),
					Data:     img.Data,
					Width:    img.Width,
					Height:   img.Height,
				}})
			}
			r.sessionRecorder.RecordUserPartsWithOrigin(recordParts, promptIn.Origin)
		}
	}

	out := make(chan ui.StreamEvent, 8)
	go r.runAgentLoop(ctx, userInput, out)
	return out, nil
}

// RunHeadless executes a single non-interactive turn, writing text deltas to out.
// Destructive tools are auto-denied in default/auto_edit modes unless ApprovalYolo is set.
func (r *Runner) RunHeadless(ctx context.Context, prompt string, out io.Writer) error {
	if out == nil {
		out = io.Discard
	}

	events, err := r.RunTurn(ctx, prompt)
	if err != nil {
		return err
	}

	var runErr error
	for ev := range events {
		if ctx.Err() != nil {
			if runErr == nil {
				runErr = ctx.Err()
			}
			// Keep draining until runAgentLoop exits and closes events so
			// SetOutcome and interrupted tool-response writes finish before
			// callers export ATIF or close the session.
			continue
		}

		switch ev.Type {
		case ui.StreamTextDelta:
			if _, err := io.WriteString(out, ev.Text); err != nil && runErr == nil {
				runErr = fmt.Errorf("write headless output: %w", err)
			}
		case ui.StreamError:
			if runErr == nil {
				switch {
				case ev.Err != nil:
					runErr = ev.Err
				case ev.Text != "":
					runErr = fmt.Errorf("%s", ev.Text)
				default:
					runErr = fmt.Errorf("stream error")
				}
			}
		case ui.StreamDone:
			// Continue draining until runAgentLoop's defer clears turnActive,
			// flushes session outcome metadata, and closes events.
		}
	}
	if runErr == nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return runErr
}

// runAgentLoop drives one turn to completion. userInput is this turn's prompt,
// carried through so the AfterAgent/FirstTurn hook payloads describe the exchange
// that just finished rather than the first one in the session.
func (r *Runner) runAgentLoop(ctx context.Context, userInput string, out chan<- ui.StreamEvent) {
	// turnOutcome is written once, from this defer, when the turn ends in
	// StateDone. The max-rounds exit replaces the default before returning.
	// Writing it here, and only here, keeps that replacement from being
	// overwritten: a second SetOutcome("done") used to land after
	// SetOutcome("max_rounds") and the $set merge kept the later value.
	r.clearLastPauseOutcome()
	turnOutcome := session.OutcomeDone
	defer func() {
		r.cancelSidebar(sidebarCancelWait)
		r.flushPendingSidebar()
		normalDone := r.State() == StateDone && turnOutcome == session.OutcomeDone
		r.suspendGoalIfInterrupted(ctx.Err(), normalDone, turnOutcome, out)
		r.ClearPauseRequest()
		r.turnActive.Store(false)
		if r.sessionRecorder != nil && r.State() == StateDone {
			_ = r.sessionRecorder.SetOutcome(turnOutcome)
		}
		close(out)
	}()

	var gen provider.ContentGenerator
	if _, err := r.generator(); err != nil {
		out <- ui.StreamEvent{Type: ui.StreamError, Err: err}
		return
	}

	r.setState(StateStreaming)
	r.turnRequest = userInput

	if r.goplsHintPending {
		r.goplsHintPending = false
		out <- ui.StreamEvent{Type: ui.StreamInfo, Text: goplsHint}
	}
	if notice := r.takeCustomPromptNotice(); notice != "" {
		out <- ui.StreamEvent{Type: ui.StreamInfo, Text: notice}
	}

	verifyHinted := false
	// AD-153 turn guard: a code_task batch whose review still fails after the
	// automatic fix round is handed back as needs_changes. If the model then
	// ends its turn without touching a file or delegating again, inject one
	// reminder so the findings are fixed, not silently dropped. At most one
	// reminder per batch; a later write/edit/code_task clears the obligation.
	pendingBatchID := ""
	pendingBatchFindings := ""
	batchReminded := false
	maxRounds := r.maxToolRounds()
	// 0 (settings) or a Session grant on the Continue prompt: no further cap
	// this turn. An uncapped inner loop only exits via return (model stopped).
	uncapped := maxRounds == 0
	// Accumulates the assistant's text across this turn's rounds so the fire-once
	// auto-title sees the whole reply, not just the final round.
	var turnReply strings.Builder
	overflowRetried := false
	// toolsRan marks that this turn already did tool work, so an empty reply
	// afterwards is a model with nothing left to say, not an overflowed
	// request. wroteInTurn tracks per-turn workspace mutations for solo parents
	// (seeded from pre-pause state when resuming a mid-turn Pause).
	// emptyNudged limits the follow-up empty-reply nudge to one.
	toolsRan, wroteInTurn := false, r.takeSeededWroteInTurn()
	presentedPlanInTurn := false
	emptyNudged, emptyNudgedFromReasoning := false, false
	// True while the next round is the suppressed retry after a budget cut. It
	// disables the budget for exactly that round, so a cut can never be
	// followed immediately by another; a normal round clears it again.
	thinkingCutPending := false
	transientFinishRetries := 0
	var repeatTracker repeatToolTracker

	emit := func(ev ui.StreamEvent) {
		select {
		case <-ctx.Done():
		case out <- ev:
		}
	}

outerLoop:
	for {
		var genErr error
		gen, genErr = r.generator()
		if genErr != nil {
			out <- ui.StreamEvent{Type: ui.StreamError, Err: genErr}
			return
		}
		for round := 0; uncapped || round < maxRounds; round++ {
			if err := ctx.Err(); err != nil {
				r.verboseLog.LogError(err)
				out <- ui.StreamEvent{Type: ui.StreamError, Err: err}
				return
			}
			r.dropUnreplayedReasoning()
			r.prepareContext(ctx, out)
			if err := ctx.Err(); err != nil {
				r.verboseLog.LogError(err)
				out <- ui.StreamEvent{Type: ui.StreamError, Err: err}
				return
			}
			if parked, drainErr := r.maybeDrainAndPark(ctx, emit, userInput, wroteInTurn, round > 0 || toolsRan); drainErr != nil {
				r.verboseLog.LogError(drainErr)
				out <- ui.StreamEvent{Type: ui.StreamError, Err: drainErr}
				return
			} else if parked {
				turnOutcome = session.OutcomePaused
				r.setState(StateDone)
				emit(ui.StreamEvent{Type: ui.StreamInfo, Text: "Paused safely after completing current step."})
				out <- ui.StreamEvent{Type: ui.StreamDone}
				return
			}
			if !r.pinned() {
				r.syncModeModel()
			}
			req := r.enforceRequestBudget(r.buildGenerateRequest(), out)
			rawEstimatedInput := estimateMessageTokens(req.Messages) +
				contextmgmt.EstimateRequestOverhead(req.SystemInstruction, req.Tools)
			r.storeLastRequest(req)
			prefixObs, err := r.observeRoundPrefix(req)
			if err != nil {
				r.verboseLog.LogError(err)
				out <- ui.StreamEvent{Type: ui.StreamError, Err: err}
				return
			}
			currentModel := r.Model()
			currentProvider := r.activeProviderID()
			currentMode := r.InteractionMode().String()
			hardBudget := 0
			if !thinkingCutPending {
				if tokens, hard := config.ResolveThinkingBudget(
					r.settingsSnapshot(), currentProvider, currentModel,
				); hard {
					hardBudget = tokens
				}
			}

			if r.verboseLog != nil {
				body, dbgErr := r.debugRequestBody(req)
				r.verboseLog.LogRequest(round, body, dbgErr)
			}

			// Each round streams under its own child context so a thinking-budget
			// cut can stop the producer without ending the turn. It is cancelled
			// explicitly on every exit path rather than deferred, because a defer
			// inside this loop would hold every round's context until the turn ends.
			streamCtx, cancelStream := context.WithCancel(ctx)

			roundStart := time.Now()
			llmCalls := 1
			respCh, err := gen.GenerateContentStream(streamCtx, req)
			if err != nil {
				if provider.IsContextOverflow(err) && !overflowRetried {
					overflowRetried = true
					llmCalls++
					r.truncateHistoryForOverflow(req, rawEstimatedInput, err, round, out)
					req = r.enforceRequestBudget(r.buildGenerateRequest(), out)
					rawEstimatedInput = estimateMessageTokens(req.Messages) +
						contextmgmt.EstimateRequestOverhead(req.SystemInstruction, req.Tools)
					r.storeLastRequest(req)
					prefixObs, err = r.observeRoundPrefix(req)
					if err != nil {
						cancelStream()
						r.verboseLog.LogError(err)
						out <- ui.StreamEvent{Type: ui.StreamError, Err: err}
						return
					}
					respCh, err = gen.GenerateContentStream(streamCtx, req)
				}
				if err != nil {
					cancelStream()
					r.verboseLog.LogError(err)
					out <- ui.StreamEvent{Type: ui.StreamError, Err: err}
					return
				}
			}

			res, streamErr := r.consumeStream(streamCtx, respCh, out, hardBudget)
			cancelStream()
			if errors.Is(streamErr, errThinkingBudgetExceeded) {
				thinkingCutPending = true
				if r.sessionRecorder != nil {
					r.sessionRecorder.RecordEvent("thinking_budget_cut", map[string]any{
						"round":         round,
						"budget_tokens": hardBudget,
					})
				}
				r.armThinkingCut(hardBudget, res.Reasoning)
				r.recordAbortedRoundUsage(req, currentProvider, currentModel, currentMode, res.Reasoning)
				out <- ui.StreamEvent{
					Type: ui.StreamThinkingBudget,
					Text: thinkingBudgetNoticeFor(r.settingsSnapshot(), currentProvider, currentModel, hardBudget),
				}
				// A cut produced neither an answer nor a tool call, so it is
				// not a completed tool round. The for-loop increment would
				// otherwise burn a maxToolRounds slot and, at a cap of 1,
				// skip the suppressed retry entirely.
				round--
				continue
			}
			if errors.Is(streamErr, errRunawayRepetition) {
				if r.sessionRecorder != nil {
					r.sessionRecorder.RecordEvent("runaway_repetition_cut", map[string]any{
						"round": round,
					})
				}
				partialOut := res.Reasoning + res.Text
				r.recordAbortedRoundUsage(req, currentProvider, currentModel, currentMode, partialOut)
				estInTok := estimateMessageTokens(req.Messages)
				estOutTok := contextmgmt.EstimateTokens([]provider.Part{{Text: partialOut}})
				usageEstimated := true
				var cachedTok, reasoningTok int
				var costUSD float64
				var costKnown bool
				if res.Usage != nil {
					estInTok = res.Usage.InputTokens
					estOutTok = res.Usage.OutputTokens
					cachedTok = res.Usage.CachedTokens
					reasoningTok = res.Usage.ReasoningTokens
					costUSD = res.Usage.CostUSD
					costKnown = res.Usage.CostKnown
					usageEstimated = false
				}
				abortTelem := &session.RoundTelemetry{
					Provider:         currentProvider,
					Model:            currentModel,
					Mode:             currentMode,
					AgentKind:        r.agentKind(),
					InputTokens:      estInTok,
					OutputTokens:     estOutTok,
					CachedTokens:     cachedTok,
					ReasoningTokens:  reasoningTok,
					CostUSD:          costUSD,
					CostKnown:        costKnown,
					UsageEstimated:   usageEstimated,
					LatencyMs:        time.Since(roundStart).Milliseconds(),
					LLMCalls:         llmCalls,
					HadReasoning:     res.HadReasoning,
					FinishReason:     "repetition_loop",
					SystemPromptHash: prefixObs.SystemHash,
					ToolsHash:        prefixObs.ToolsHash,
				}
				currentWire := config.ResolveModelWireFormat(r.settingsSnapshot(), currentProvider, currentModel)
				r.appendModelMessageWithReasoning(runawayRepetitionPlaceholder, "", nil, currentProvider, currentModel, currentWire, abortTelem)
				emit(ui.StreamEvent{Type: ui.StreamInfo, Text: runawayRepetitionPlaceholder})
				if !toolsRan {
					turnOutcome = session.OutcomeError
					emit(ui.StreamEvent{Type: ui.StreamError, Err: streamErr})
					r.setState(StateDone)
					out <- ui.StreamEvent{Type: ui.StreamDone}
					return
				}
				if parked, drainErr := r.maybeDrainAndPark(ctx, emit, userInput, wroteInTurn, false); drainErr != nil {
					r.verboseLog.LogError(drainErr)
					out <- ui.StreamEvent{Type: ui.StreamError, Err: drainErr}
					return
				} else if parked {
					turnOutcome = session.OutcomePaused
					r.setState(StateDone)
					emit(ui.StreamEvent{Type: ui.StreamInfo, Text: "Paused safely."})
					out <- ui.StreamEvent{Type: ui.StreamDone}
					return
				}
				if r.evaluateGoalTurn(ctx, out, runawayRepetitionPlaceholder, wroteInTurn) {
					toolsRan, wroteInTurn = false, false
					emptyNudged, emptyNudgedFromReasoning = false, false
					overflowRetried = false
					verifyHinted = false
					transientFinishRetries = 0
					repeatTracker = repeatToolTracker{}
					continue outerLoop
				}
				r.maybeAutoTitle(ctx, r.firstUserText(), turnReply.String())
				r.fireAfterAgentHooks(ctx, userInput, turnReply.String(), out)
				r.setState(StateDone)
				out <- ui.StreamEvent{Type: ui.StreamDone}
				return
			}
			if streamErr != nil {
				if provider.IsContextOverflow(streamErr) && strings.TrimSpace(res.Text) == "" && len(res.ToolCalls) == 0 {
					if !overflowRetried && ctx.Err() == nil {
						overflowRetried = true
						r.truncateHistoryForOverflow(req, rawEstimatedInput, streamErr, round, out)
						round--
						continue
					}
					out <- ui.StreamEvent{Type: ui.StreamError, Err: streamErr}
				}
				r.verboseLog.LogError(streamErr)
				return
			}
			retry, stopped := r.retryTransientFinish(ctx, out, req, res, currentProvider, currentModel, currentMode, round, &transientFinishRetries)
			if stopped {
				return
			}
			if retry {
				// Same as a thinking-budget cut: this round produced no answer,
				// so it must not consume a maxToolRounds slot.
				round--
				continue
			}
			// A round that completed normally re-arms the budget: the cut is
			// latched only against an immediate second cut, which is what could
			// otherwise loop, not against protecting later rounds in the turn.
			if thinkingCutPending {
				r.prefixDet.noteExpectedBreak("thinking-cut")
			}
			thinkingCutPending = false
			r.clearThinkingCut()
			toolCalls, modelText, modelParts := res.ToolCalls, res.Text, res.ModelParts
			streamUsage, hadReasoning := res.Usage, res.HadReasoning
			r.verboseLog.LogResponse(round, modelText, toolCalls, streamUsage)
			if notice := provider.FinishNotice(res.FinishReason); notice != "" {
				slog.Warn("provider ended reply abnormally", "provider", currentProvider, "model", currentModel, "reason", res.FinishReason)
				out <- ui.StreamEvent{Type: ui.StreamInfo, Text: notice}
			}
			if modelText != "" {
				turnReply.WriteString(modelText)
			}
			// Record token usage: prefer provider-reported counts; fall back to heuristics.
			uKey := usageKey{provider: currentProvider, model: currentModel, mode: currentMode, agentType: r.agentKind()}
			if streamUsage != nil {
				r.metrics.recordTurnUsage(uKey, *streamUsage)
				if streamUsage.InputTokens > 0 {
					r.contextManager().ObserveUsage(rawEstimatedInput, streamUsage.InputTokens)
				}
			} else {
				inTok := estimateMessageTokens(req.Messages)
				outTok := 0
				if modelText != "" {
					outTok = contextmgmt.EstimateTokens([]provider.Part{{Text: modelText}})
				} else if res.Reasoning != "" {
					outTok = contextmgmt.EstimateTokens([]provider.Part{{Text: res.Reasoning}})
				}
				r.metrics.recordTurnUsage(uKey, provider.Usage{InputTokens: inTok, OutputTokens: outTok})
			}
			if !res.FirstChunkAt.IsZero() && !res.LastChunkAt.IsZero() {
				genTok := generatedTokensForDecode(streamUsage, modelText, res.Reasoning, toolCalls, modelParts)
				r.metrics.recordDecode(genTok, res.LastChunkAt.Sub(res.FirstChunkAt))
			}

			// Build RoundTelemetry
			var roundTelem *session.RoundTelemetry
			latencyMs := time.Since(roundStart).Milliseconds()
			inTok := 0
			outTok := 0
			cachedTok := 0
			reasoningTok := 0
			costUSD := 0.0
			costKnown := false
			usageEstimated := false
			if streamUsage != nil {
				inTok = streamUsage.InputTokens
				outTok = streamUsage.OutputTokens
				cachedTok = streamUsage.CachedTokens
				reasoningTok = streamUsage.ReasoningTokens
				costUSD = streamUsage.CostUSD
				costKnown = streamUsage.CostKnown
			} else {
				usageEstimated = true
				inTok = estimateMessageTokens(req.Messages)
				if modelText != "" {
					outTok = contextmgmt.EstimateTokens([]provider.Part{{Text: modelText}})
				} else if res.Reasoning != "" {
					outTok = contextmgmt.EstimateTokens([]provider.Part{{Text: res.Reasoning}})
				}
			}
			roundTelemReasoning := ""
			if config.SessionsRecordReasoning(r.settingsSnapshot(), nil) {
				roundTelemReasoning = res.Reasoning
			}
			roundTelem = &session.RoundTelemetry{
				Provider:         currentProvider,
				Model:            currentModel,
				Mode:             currentMode,
				AgentKind:        r.agentKind(),
				InputTokens:      inTok,
				OutputTokens:     outTok,
				CachedTokens:     cachedTok,
				ReasoningTokens:  reasoningTok,
				CostUSD:          costUSD,
				CostKnown:        costKnown,
				UsageEstimated:   usageEstimated,
				LatencyMs:        latencyMs,
				LLMCalls:         llmCalls,
				HadReasoning:     hadReasoning,
				Reasoning:        roundTelemReasoning,
				FinishReason:     res.FinishReason,
				SystemPromptHash: prefixObs.SystemHash,
				ToolsHash:        prefixObs.ToolsHash,
			}
			if mgr := r.contextManager(); mgr != nil && mgr.Enabled() {
				roundTelem.EstimateScale = mgr.EstimateScale()
			}
			if prefixObs.Broken {
				roundTelem.PrefixBreak = prefixObs.BreakIndex
				roundTelem.PrefixBreakReason = prefixObs.Reason
			}

			// Prefer the provider's verbatim model parts (carries Gemini/Anthropic
			// signatures) when supplied; otherwise reconstruct from text +
			// reasoning + tool calls (OpenAI-family path).
			currentWire := config.ResolveModelWireFormat(r.settingsSnapshot(), currentProvider, currentModel)
			if len(modelParts) > 0 {
				r.appendModelParts(modelParts, modelText, toolCalls, currentProvider, currentModel, currentWire, roundTelem)
			} else {
				replayReasoning := ""
				if req.KeepReasoningHistory {
					replayReasoning = res.Reasoning
				}
				r.appendModelMessageWithReasoning(modelText, replayReasoning, toolCalls, currentProvider, currentModel, currentWire, roundTelem)
			}

			if len(toolCalls) == 0 {
				if parked, drainErr := r.maybeDrainAndPark(ctx, emit, userInput, wroteInTurn, false); drainErr != nil {
					r.verboseLog.LogError(drainErr)
					out <- ui.StreamEvent{Type: ui.StreamError, Err: drainErr}
					return
				} else if parked {
					turnOutcome = session.OutcomePaused
					r.setState(StateDone)
					emit(ui.StreamEvent{Type: ui.StreamInfo, Text: "Paused safely."})
					out <- ui.StreamEvent{Type: ui.StreamDone}
					return
				}
				if strings.TrimSpace(modelText) == "" {
					if r.writeLease != nil && len(r.writtenPaths()) == 0 && (toolsRan || hadReasoning) && res.FinishReason == "" && !emptyNudged && ctx.Err() == nil {
						emptyNudged = true
						r.historyMu.Lock()
						r.history = append(r.history, provider.Message{
							Role:  provider.RoleUser,
							Parts: []provider.Part{{Text: emptyCodingContinueNudge}},
						})
						r.historyMu.Unlock()
						if r.sessionRecorder != nil {
							r.sessionRecorder.RecordHarnessMessage(emptyCodingContinueNudge)
						}
						continue
					}
					if r.isSubagent() && (toolsRan || hadReasoning) && res.FinishReason == "" && !emptyNudged && ctx.Err() == nil {
						emptyNudged = true
						r.historyMu.Lock()
						r.history = append(r.history, provider.Message{
							Role:  provider.RoleUser,
							Parts: []provider.Part{{Text: emptySummaryNudge}},
						})
						r.historyMu.Unlock()
						if r.sessionRecorder != nil {
							r.sessionRecorder.RecordHarnessMessage(emptySummaryNudge)
						}
						continue
					}
					if r.isSubagent() {
						if !hadReasoning {
							switch {
							case !toolsRan && res.FinishReason != "":
								// FinishNotice already named the stop.
							case !toolsRan && !emptyNudged:
								turnOutcome = session.OutcomeError
								out <- ui.StreamEvent{Type: ui.StreamError, Text: emptyModelReplyMsg}
								r.setState(StateDone)
								out <- ui.StreamEvent{Type: ui.StreamDone}
								return
							case !emptyNudged && ctx.Err() == nil:
								emptyNudged = true
								r.historyMu.Lock()
								r.history = append(r.history, provider.Message{
									Role:  provider.RoleUser,
									Parts: []provider.Part{{Text: emptySummaryNudge}},
								})
								r.historyMu.Unlock()
								if r.sessionRecorder != nil {
									r.sessionRecorder.RecordHarnessMessage(emptySummaryNudge)
								}
								continue
							default:
								out <- ui.StreamEvent{Type: ui.StreamInfo, Text: emptySummaryNotice}
							}
						}
					} else {
						switch {
						case res.FinishReason != "":
							if toolsRan && !hadReasoning {
								if !emptyNudged && ctx.Err() == nil {
									emptyNudged = true
									r.historyMu.Lock()
									r.history = append(r.history, provider.Message{
										Role:  provider.RoleUser,
										Parts: []provider.Part{{Text: emptySummaryNudge}},
									})
									r.historyMu.Unlock()
									if r.sessionRecorder != nil {
										r.sessionRecorder.RecordHarnessMessage(emptySummaryNudge)
									}
									continue
								}
								out <- ui.StreamEvent{Type: ui.StreamInfo, Text: emptySummaryNotice}
							}
						case !toolsRan && !hadReasoning && !emptyNudged:
							turnOutcome = session.OutcomeError
							out <- ui.StreamEvent{Type: ui.StreamError, Text: emptyModelReplyMsg}
							r.setState(StateDone)
							out <- ui.StreamEvent{Type: ui.StreamDone}
							return
						case !emptyNudged && ctx.Err() == nil:
							emptyNudged = true
							nudge := emptySummaryNudge
							if hadReasoning {
								emptyNudgedFromReasoning = true
								mode := r.InteractionMode()
								writesAllowed := (mode == modes.ModeAgent || mode == modes.ModeDebug) && r.readOnlyPolicy() == tools.PolicyNone
								if !toolsRan || (writesAllowed && !wroteInTurn) {
									nudge = emptyParentContinueNudge
								}
							}
							r.historyMu.Lock()
							r.history = append(r.history, provider.Message{
								Role:  provider.RoleUser,
								Parts: []provider.Part{{Text: nudge}},
							})
							r.historyMu.Unlock()
							if r.sessionRecorder != nil {
								r.sessionRecorder.RecordHarnessMessage(nudge)
							}
							continue
						default:
							if ctx.Err() != nil {
								turnOutcome = session.OutcomeCanceled
								emit(ui.StreamEvent{Type: ui.StreamError, Err: ctx.Err()})
								r.setState(StateDone)
								return
							} else if !toolsRan || ((emptyNudgedFromReasoning || hadReasoning) && !wroteInTurn) {
								turnOutcome = session.OutcomeError
								out <- ui.StreamEvent{Type: ui.StreamError, Text: emptyReasoningReplyMsg}
								r.setState(StateDone)
								out <- ui.StreamEvent{Type: ui.StreamDone}
								return
							} else {
								out <- ui.StreamEvent{Type: ui.StreamInfo, Text: emptySummaryNotice}
							}
						}
					}
				}
				if pendingBatchID != "" && !batchReminded && ctx.Err() == nil {
					batchReminded = true
					reminder := batchReviewReminder(pendingBatchFindings)
					r.historyMu.Lock()
					r.history = append(r.history, provider.Message{
						Role:  provider.RoleUser,
						Parts: []provider.Part{{Text: reminder}},
					})
					r.historyMu.Unlock()
					if r.sessionRecorder != nil {
						r.sessionRecorder.RecordHarnessMessage(reminder)
					}
					out <- ui.StreamEvent{Type: ui.StreamInfo, Text: "Batch review findings are still open; the model must fix them itself."}
					continue
				}
				if parked, drainErr := r.maybeDrainAndPark(ctx, emit, userInput, wroteInTurn, false); drainErr != nil {
					r.verboseLog.LogError(drainErr)
					out <- ui.StreamEvent{Type: ui.StreamError, Err: drainErr}
					return
				} else if parked {
					turnOutcome = session.OutcomePaused
					r.setState(StateDone)
					emit(ui.StreamEvent{Type: ui.StreamInfo, Text: "Paused safely."})
					out <- ui.StreamEvent{Type: ui.StreamDone}
					return
				}
				if presentedPlanInTurn && r.parkGoalForPlanReview(ctx, out) {
					r.maybeAutoTitle(ctx, r.firstUserText(), turnReply.String())
					r.fireAfterAgentHooks(ctx, userInput, turnReply.String(), out)
					r.setState(StateDone)
					out <- ui.StreamEvent{Type: ui.StreamDone}
					return
				}
				if r.evaluateGoalTurn(ctx, out, modelText, wroteInTurn) {
					toolsRan, wroteInTurn = false, false
					presentedPlanInTurn = false
					emptyNudged, emptyNudgedFromReasoning = false, false
					overflowRetried = false
					verifyHinted = false
					transientFinishRetries = 0
					repeatTracker = repeatToolTracker{}
					continue outerLoop
				}
				r.maybeAutoTitle(ctx, r.firstUserText(), turnReply.String())
				r.fireAfterAgentHooks(ctx, userInput, turnReply.String(), out)
				r.setState(StateDone)
				out <- ui.StreamEvent{Type: ui.StreamDone}
				return
			}

			if len(toolCalls) > 0 && provider.IsOutputLimitFinish(res.FinishReason) {
				r.setState(StateAwaitingTools)
				responses := make([]provider.FunctionResponse, len(toolCalls))
				for i, tc := range toolCalls {
					responses[i] = provider.FunctionResponse{
						CallID:   tc.ID,
						Name:     tc.Name,
						Response: map[string]any{"error": truncatedToolCallErrorMsg},
					}
					r.verboseLog.LogToolResult(responses[i])
				}
				r.metrics.recordTools(len(toolCalls), len(toolCalls))
				r.appendFunctionResponses(responses)
				toolsRan = true
				emit(ui.StreamEvent{
					Type: ui.StreamInfo,
					Text: "Skipped truncated tool call(s) after output token limit; asking the model to retry.",
				})
				if reminder := repeatTracker.Observe(toolCalls, responses); reminder != "" {
					r.historyMu.Lock()
					r.history = append(r.history, provider.Message{
						Role:  provider.RoleUser,
						Parts: []provider.Part{{Text: reminder}},
					})
					r.historyMu.Unlock()
					if r.sessionRecorder != nil {
						r.sessionRecorder.RecordHarnessMessage(reminder)
					}
					emit(ui.StreamEvent{
						Type: ui.StreamInfo,
						Text: "Repeated identical tool call detected; nudging model to change approach.",
					})
				}
				r.setState(StateStreaming)
				continue
			}

			r.setState(StateAwaitingTools)

			responses, err := r.toolScheduler().Execute(ctx, toolCalls, emit)
			if err != nil {
				r.appendFunctionResponses(completeInterruptedToolResponses(toolCalls, responses, err))
				r.verboseLog.LogError(err)
				out <- ui.StreamEvent{Type: ui.StreamError, Err: err}
				return
			}
			for _, resp := range responses {
				r.verboseLog.LogToolResult(resp)
			}
			r.metrics.recordTools(len(toolCalls), countToolFailures(responses))
			r.appendFunctionResponses(responses)
			toolsRan = true
			if reminder := repeatTracker.Observe(toolCalls, responses); reminder != "" {
				r.historyMu.Lock()
				r.history = append(r.history, provider.Message{
					Role:  provider.RoleUser,
					Parts: []provider.Part{{Text: reminder}},
				})
				r.historyMu.Unlock()
				if r.sessionRecorder != nil {
					r.sessionRecorder.RecordHarnessMessage(reminder)
				}
				emit(ui.StreamEvent{
					Type: ui.StreamInfo,
					Text: "Repeated identical tool call detected; nudging model to change approach.",
				})
			}
			if containsSuccessfulWrite(responses) || containsSuccessfulCodeTaskWrite(responses) || containsVerifiedTeamMemberWrite(responses) {
				wroteInTurn = true
			}
			if containsSuccessfulPresentPlan(responses) {
				presentedPlanInTurn = true
			}
			if parked, drainErr := r.maybeDrainAndPark(ctx, emit, userInput, wroteInTurn, true); drainErr != nil {
				r.verboseLog.LogError(drainErr)
				out <- ui.StreamEvent{Type: ui.StreamError, Err: drainErr}
				return
			} else if parked {
				turnOutcome = session.OutcomePaused
				r.setState(StateDone)
				emit(ui.StreamEvent{Type: ui.StreamInfo, Text: "Paused safely after completing current step."})
				out <- ui.StreamEvent{Type: ui.StreamDone}
				return
			}
			if id, findings := needsChangesBatch(responses); id != "" {
				pendingBatchID, pendingBatchFindings = id, findings
				batchReminded = false
			} else if pendingBatchID != "" && containsSuccessfulAction(responses) {
				pendingBatchID, pendingBatchFindings = "", ""
			}
			r.flushPendingSidebarMidTurn()
			if config.VerifySuggestAfterWrite(r.settingsSnapshot(), nil) && !verifyHinted && containsSuccessfulWrite(responses) {
				verifyHinted = true
				out <- ui.StreamEvent{Type: ui.StreamInfo, Text: verifyReminder}
			}

			// AD-080 auto-check pipeline. Only continue the loop (an extra
			// model round-trip) when runPostWriteChecks actually injected
			// feedback for the model to react to; a clean check result never
			// costs a round.
			if config.VerifyAutoCheckAfterWrite(r.settingsSnapshot(), nil) {
				if writtenPaths := extractWrittenPathsFromHistory(r); len(writtenPaths) > 0 {
					if r.runPostWriteChecks(ctx, emit, writtenPaths) {
						r.setState(StateStreaming)
						continue
					}
				}
			}

			r.setState(StateStreaming)
		}

		if parked, drainErr := r.maybeDrainAndPark(ctx, emit, userInput, wroteInTurn, true); drainErr != nil {
			r.verboseLog.LogError(drainErr)
			out <- ui.StreamEvent{Type: ui.StreamError, Err: drainErr}
			return
		} else if parked {
			turnOutcome = session.OutcomePaused
			r.setState(StateDone)
			emit(ui.StreamEvent{Type: ui.StreamInfo, Text: "Paused safely after completing current step."})
			out <- ui.StreamEvent{Type: ui.StreamDone}
			return
		}

		// Rounds exhausted. Interactive sessions ask whether to continue;
		// headless always stops. An already-uncapped turn never reaches here
		// (the inner loop only ends via return).
		if !r.interactive {
			break
		}
		decision := r.askContinueRounds(ctx, emit, maxRounds)
		if parked, drainErr := r.maybeDrainAndPark(ctx, emit, userInput, wroteInTurn, true); drainErr != nil {
			r.verboseLog.LogError(drainErr)
			out <- ui.StreamEvent{Type: ui.StreamError, Err: drainErr}
			return
		} else if parked {
			turnOutcome = session.OutcomePaused
			r.setState(StateDone)
			emit(ui.StreamEvent{Type: ui.StreamInfo, Text: "Paused safely."})
			out <- ui.StreamEvent{Type: ui.StreamDone}
			return
		}
		switch decision {
		case continueRoundsSession:
			uncapped = true
		case continueRoundsOnce:
			// another batch at the same cap
		default:
			break outerLoop
		}
	}

	if r.roundCapWrapUpPrompt != "" && ctx.Err() == nil && toolsRan {
		r.runRoundCapWrapUp(ctx, gen, out, maxRounds, &turnReply)
	}
	r.fireAfterAgentHooks(ctx, userInput, turnReply.String(), out)
	turnOutcome = session.OutcomeMaxRounds
	r.setState(StateDone)
	r.verboseLog.LogInfo("max tool rounds exceeded")
	out <- ui.StreamEvent{Type: ui.StreamError, Text: "max tool rounds exceeded"}
	out <- ui.StreamEvent{Type: ui.StreamDone}
}

// runRoundCapWrapUp executes one final synthesis stream after a subagent
// exhausts maxRounds. It keeps req.Tools intact (avoiding Anthropic 400s on
// tool_use history and preserving the prompt KV cache), resets OpenAI
// Responses chaining so preceding function_call_output items are not dropped by
// TrimInputForChaining, attaches the wrap-up prompt onto a cloned trailing
// RoleUser message (keeping persisted FunctionResponse messages pure for ATIF),
// and ignores any returned tool calls in Go so no orphan FunctionCall enters
// history.
func (r *Runner) runRoundCapWrapUp(
	ctx context.Context,
	gen provider.ContentGenerator,
	out chan<- ui.StreamEvent,
	maxRounds int,
	turnReply *strings.Builder,
) {
	r.resetResponseChain()
	r.prepareContext(ctx, out)

	req := r.enforceRequestBudget(r.buildGenerateRequest(), out)
	msgs := make([]provider.Message, len(req.Messages))
	copy(msgs, req.Messages)
	if n := len(msgs); n > 0 && msgs[n-1].Role == provider.RoleUser && len(msgs[n-1].Parts) > 0 {
		lastParts := append([]provider.Part(nil), msgs[n-1].Parts...)
		if lastParts[len(lastParts)-1].Text != "" {
			lastParts[len(lastParts)-1].Text += "\n\n" + r.roundCapWrapUpPrompt
		} else {
			lastParts = append(lastParts, provider.Part{Text: r.roundCapWrapUpPrompt})
		}
		msgs[n-1].Parts = lastParts
	} else {
		msgs = append(msgs, provider.Message{
			Role:  provider.RoleUser,
			Parts: []provider.Part{{Text: r.roundCapWrapUpPrompt}},
		})
	}
	req.Messages = msgs

	if r.sessionRecorder != nil {
		r.sessionRecorder.RecordHarnessMessage(r.roundCapWrapUpPrompt)
	}

	rawEstimatedInput := estimateMessageTokens(req.Messages) +
		contextmgmt.EstimateRequestOverhead(req.SystemInstruction, req.Tools)
	r.storeLastRequest(req)
	prefixObs, obsErr := r.observeRoundPrefix(req)
	if obsErr != nil {
		r.verboseLog.LogError(obsErr)
		return
	}

	currentModel := r.Model()
	currentProvider := r.activeProviderID()
	currentMode := r.InteractionMode().String()
	hardBudget := 0
	if tokens, hard := config.ResolveThinkingBudget(r.settingsSnapshot(), currentProvider, currentModel); hard {
		hardBudget = tokens
	}

	streamCtx, cancelStream := context.WithCancel(ctx)
	roundStart := time.Now()
	respCh, err := gen.GenerateContentStream(streamCtx, req)
	if err != nil {
		cancelStream()
		r.verboseLog.LogError(err)
		if r.sessionRecorder != nil {
			r.sessionRecorder.RecordEvent("subagent_round_cap", map[string]any{
				"max_rounds":        maxRounds,
				"wrap_up_succeeded": false,
			})
		}
		return
	}

	res, streamErr := r.consumeStreamWithOptions(streamCtx, respCh, out, hardBudget, true)
	cancelStream()
	if streamErr != nil {
		if errors.Is(streamErr, errThinkingBudgetExceeded) {
			r.recordAbortedRoundUsage(req, currentProvider, currentModel, currentMode, res.Reasoning)
		}
		r.verboseLog.LogError(streamErr)
		if r.sessionRecorder != nil {
			r.sessionRecorder.RecordEvent("subagent_round_cap", map[string]any{
				"max_rounds":        maxRounds,
				"wrap_up_succeeded": false,
			})
		}
		return
	}

	modelText := res.Text
	streamUsage := res.Usage
	uKey := usageKey{provider: currentProvider, model: currentModel, mode: currentMode, agentType: r.agentKind()}
	inTok := 0
	outTok := 0
	cachedTok := 0
	reasoningTok := 0
	costUSD := 0.0
	costKnown := false
	usageEstimated := false
	if streamUsage != nil {
		r.metrics.recordTurnUsage(uKey, *streamUsage)
		if streamUsage.InputTokens > 0 {
			r.contextManager().ObserveUsage(rawEstimatedInput, streamUsage.InputTokens)
		}
		inTok = streamUsage.InputTokens
		outTok = streamUsage.OutputTokens
		cachedTok = streamUsage.CachedTokens
		reasoningTok = streamUsage.ReasoningTokens
		costUSD = streamUsage.CostUSD
		costKnown = streamUsage.CostKnown
	} else {
		usageEstimated = true
		inTok = estimateMessageTokens(req.Messages)
		if modelText != "" {
			outTok = contextmgmt.EstimateTokens([]provider.Part{{Text: modelText}})
		}
		r.metrics.recordTurnUsage(uKey, provider.Usage{InputTokens: inTok, OutputTokens: outTok})
	}
	if !res.FirstChunkAt.IsZero() && !res.LastChunkAt.IsZero() {
		genTok := generatedTokensForDecode(streamUsage, modelText, res.Reasoning, nil, nil)
		r.metrics.recordDecode(genTok, res.LastChunkAt.Sub(res.FirstChunkAt))
	}

	roundTelemReasoning := ""
	if config.SessionsRecordReasoning(r.settingsSnapshot(), nil) {
		roundTelemReasoning = res.Reasoning
	}
	roundTelem := &session.RoundTelemetry{
		Provider:         currentProvider,
		Model:            currentModel,
		Mode:             currentMode,
		AgentKind:        r.agentKind(),
		InputTokens:      inTok,
		OutputTokens:     outTok,
		CachedTokens:     cachedTok,
		ReasoningTokens:  reasoningTok,
		CostUSD:          costUSD,
		CostKnown:        costKnown,
		UsageEstimated:   usageEstimated,
		LatencyMs:        time.Since(roundStart).Milliseconds(),
		LLMCalls:         1,
		HadReasoning:     res.HadReasoning,
		Reasoning:        roundTelemReasoning,
		FinishReason:     res.FinishReason,
		SystemPromptHash: prefixObs.SystemHash,
		ToolsHash:        prefixObs.ToolsHash,
	}
	if mgr := r.contextManager(); mgr != nil && mgr.Enabled() {
		roundTelem.EstimateScale = mgr.EstimateScale()
	}
	if prefixObs.Broken {
		roundTelem.PrefixBreak = prefixObs.BreakIndex
		roundTelem.PrefixBreakReason = prefixObs.Reason
	}

	wrapUpSucceeded := strings.TrimSpace(modelText) != ""
	if wrapUpSucceeded {
		turnReply.WriteString(modelText)
		replayReasoning := ""
		if req.KeepReasoningHistory {
			replayReasoning = res.Reasoning
		}
		currentWire := config.ResolveModelWireFormat(r.settingsSnapshot(), currentProvider, currentModel)
		r.appendModelMessageWithReasoning(modelText, replayReasoning, nil, currentProvider, currentModel, currentWire, roundTelem)
	} else if r.sessionRecorder != nil {
		r.sessionRecorder.RecordModelMessage("", nil, roundTelem)
	}

	if r.sessionRecorder != nil {
		r.sessionRecorder.RecordEvent("subagent_round_cap", map[string]any{
			"max_rounds":         maxRounds,
			"wrap_up_succeeded":  wrapUpSucceeded,
			"ignored_tool_calls": len(res.ToolCalls),
		})
	}
}

func (r *Runner) maxToolRounds() int {
	if r.maxToolRoundsOverride != nil {
		return *r.maxToolRoundsOverride
	}
	return config.ResolveMaxToolRounds(r.sagittariusSettings(), tools.MaxToolRounds)
}

// continueAgentToolName is the synthetic confirm used when MaxToolRounds is
// exhausted. It is not a registered tool; the TUI maps it to a Continue card.
const continueAgentToolName = "continue_agent"

// continueRoundsDecision is the user's answer to the Continue prompt.
type continueRoundsDecision int

const (
	continueRoundsStop continueRoundsDecision = iota
	continueRoundsOnce
	continueRoundsSession
)

// askContinueRounds emits a StreamToolConfirm asking the user whether to
// continue the agentic loop for another maxRounds cycles. Once grants one
// more batch; Session lifts the cap for the rest of this turn.
func (r *Runner) askContinueRounds(ctx context.Context, emit func(ui.StreamEvent), maxRounds int) continueRoundsDecision {
	replyCh := make(chan ui.ConfirmDecision, 1)
	emit(ui.StreamEvent{
		Type:         ui.StreamToolConfirm,
		ToolName:     continueAgentToolName,
		Text:         fmt.Sprintf("Max tool rounds reached (%d). Continue for another %d rounds?", maxRounds, maxRounds),
		ConfirmReply: replyCh,
	})
	select {
	case <-ctx.Done():
		return continueRoundsStop
	case decision := <-replyCh:
		switch decision {
		case ui.ConfirmSession:
			return continueRoundsSession
		case ui.ConfirmOnce:
			return continueRoundsOnce
		default:
			return continueRoundsStop
		}
	}
}

// countToolFailures counts function responses that carry an "error" key, the
// convention used by the tool scheduler for failed or denied executions.
func countToolFailures(responses []provider.FunctionResponse) int {
	n := 0
	for i := range responses {
		if _, ok := responses[i].Response["error"]; ok {
			n++
		}
	}
	return n
}

// verifyReminder is the one-line nudge emitted after a write when
// sagittarius.verify.suggestAfterWrite is enabled.
const verifyReminder = "Files were written. Verify the changes (lint, format check, type check, build, tests) " +
	"with run_project_checks or the project's own scripts before declaring the task done."

// containsSuccessfulWrite reports whether any response is a write_file call that
// completed without an error, used to gate the post-write verify reminder.
func containsSuccessfulWrite(responses []provider.FunctionResponse) bool {
	for i := range responses {
		if !tools.IsFileMutatingTool(responses[i].Name) {
			continue
		}
		if _, failed := responses[i].Response["error"]; !failed {
			return true
		}
	}
	return false
}

// containsSuccessfulPresentPlan reports whether any response is a present_plan
// call that succeeded, used to park an active /goal until the user reviews it.
func containsSuccessfulPresentPlan(responses []provider.FunctionResponse) bool {
	for i := range responses {
		if responses[i].Name != tools.PresentPlanToolName {
			continue
		}
		if _, failed := responses[i].Response["error"]; !failed {
			return true
		}
	}
	return false
}

// containsSuccessfulCodeTaskWrite reports whether any code_task response
// recorded modified files in the workspace.
func containsSuccessfulCodeTaskWrite(responses []provider.FunctionResponse) bool {
	for i := range responses {
		if responses[i].Name != tools.CodeTaskToolName {
			continue
		}
		if _, failed := responses[i].Response["error"]; failed {
			continue
		}
		if len(stringList(responses[i].Response["files_changed"])) > 0 {
			return true
		}
	}
	return false
}

// containsSuccessfulAction reports whether the batch acted on the code: a
// successful write/edit, or a successful code_task delegation. The AD-153 turn
// guard treats any of these as the model addressing a needs_changes batch.
func containsSuccessfulAction(responses []provider.FunctionResponse) bool {
	for i := range responses {
		name := responses[i].Name
		if !tools.IsFileMutatingTool(name) && name != tools.CodeTaskToolName {
			continue
		}
		if _, failed := responses[i].Response["error"]; !failed {
			return true
		}
	}
	return false
}

// needsChangesBatch finds a code_task response whose batch review still fails
// after the automatic fix rounds, returning the call id and the findings.
func needsChangesBatch(responses []provider.FunctionResponse) (id, findings string) {
	for i := range responses {
		if responses[i].Name != tools.CodeTaskToolName {
			continue
		}
		review, ok := responses[i].Response["batch_review"].(map[string]any)
		if !ok {
			continue
		}
		if status, _ := review["status"].(string); status != "needs_changes" {
			continue
		}
		findings, _ := review["findings"].(string)
		return responses[i].CallID, findings
	}
	return "", ""
}

// batchReviewReminder is the one-shot user-role message the turn guard injects
// when a needs_changes batch would otherwise be dropped by a text-only reply.
func batchReviewReminder(findings string) string {
	return "[Sagittarius] The batch review still has unresolved findings after the automatic fix round:\n" +
		findings +
		"\nFix these yourself now with your own edits — do not delegate the same task again. " +
		"When they are resolved, finish the task."
}

// extractWrittenPathsFromHistory looks at the last round of history and
// extracts the canonical file paths of any mutating tool calls (write_file, edit)
// that succeeded. Paths within the workspace are normalized to workspace-relative;
// out-of-root writes are kept absolute. Duplicate paths in the same turn are deduped.
func extractWrittenPathsFromHistory(r *Runner) []string {
	r.historyMu.RLock()
	defer r.historyMu.RUnlock()

	var paths []string
	if len(r.history) < 2 {
		return paths
	}

	// Find the most recent assistant turn
	var lastAsst *provider.Message
	for i := len(r.history) - 1; i >= 0; i-- {
		if r.history[i].Role == provider.RoleModel {
			lastAsst = &r.history[i]
			break
		}
	}
	if lastAsst == nil {
		return paths
	}

	// We only care about writes that just succeeded (no error in response).
	// We check the most recent user turn for the responses.
	var lastUser *provider.Message
	for i := len(r.history) - 1; i >= 0; i-- {
		if r.history[i].Role == provider.RoleUser {
			lastUser = &r.history[i]
			break
		}
	}

	if lastUser == nil {
		return paths
	}

	// Build a map of successful mutating call IDs
	successfulWrites := make(map[string]bool)
	for _, p := range lastUser.Parts {
		if p.FunctionResponse != nil && tools.IsFileMutatingTool(p.FunctionResponse.Name) {
			if _, failed := p.FunctionResponse.Response["error"]; !failed {
				successfulWrites[p.FunctionResponse.CallID] = true
			}
		}
	}

	// Now extract the paths from the assistant's calls that matched
	seen := make(map[string]bool)
	for _, p := range lastAsst.Parts {
		if p.FunctionCall != nil && tools.IsFileMutatingTool(p.FunctionCall.Name) {
			if successfulWrites[p.FunctionCall.ID] {
				if path, ok := p.FunctionCall.Args["file_path"].(string); ok && path != "" {
					normalized := normalizeWrittenPath(r, path)
					if normalized != "" && !seen[normalized] {
						seen[normalized] = true
						paths = append(paths, normalized)
					}
				}
			}
		}
	}

	return paths
}

func normalizeWrittenPath(r *Runner, pathStr string) string {
	pathStr = strings.TrimSpace(pathStr)
	if pathStr == "" {
		return ""
	}
	ws := r.Workspace()
	if ws != nil {
		if abs, err := ws.ResolvePath(pathStr); err == nil {
			if rel, err := filepath.Rel(ws.Root(), abs); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return rel
			}
			return abs
		}
	}
	// Fallback when workspace is nil or path is outside root: clean the path.
	if filepath.IsAbs(pathStr) {
		return filepath.Clean(pathStr)
	}
	if ws != nil {
		return filepath.Clean(filepath.Join(ws.Root(), pathStr))
	}
	if r.workDir != "" {
		return filepath.Clean(filepath.Join(r.workDir, pathStr))
	}
	return filepath.Clean(pathStr)
}

// goplsHint is the one-time startup nudge shown for Go projects without a gopls
// MCP server configured.
const goplsHint = "This is a Go project. For richer diagnostics and navigation, configure the " +
	"gopls MCP server (gopls v0.20+): add a \"gopls\" entry to mcpServers with command \"gopls\", " +
	"args [\"mcp\"]. See docs/code-quality.md."

// needsGoplsHint reports whether the workspace is a Go module (go.mod at root)
// with no gopls MCP server configured, in which case the startup hint applies.
func needsGoplsHint(settings *config.Settings, root string) bool {
	return needsGoplsHintWithHost(settings, root, nil)
}

func needsGoplsHintWithHost(settings *config.Settings, root string, host tools.Host) bool {
	if root == "" {
		return false
	}
	if host == nil {
		host = tools.LocalHost{}
	}
	if _, err := host.Stat(filepath.Join(root, "go.mod")); err != nil {
		return false
	}
	servers, err := settings.MCPServers()
	if err != nil {
		return false
	}
	for name, cfg := range servers {
		if strings.EqualFold(name, "gopls") || strings.EqualFold(cfg.Command, "gopls") {
			return false
		}
	}
	return true
}
