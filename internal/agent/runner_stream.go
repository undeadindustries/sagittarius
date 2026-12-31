package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/contextmgmt"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

// maxTransientFinishRetries is how many times a turn resends a request that
// ended in a transient finish (MALFORMED_RESPONSE, MALFORMED_FUNCTION_CALL)
// with no text and no tool call. Two covers the usual one-shot glitch without
// burning a long agent history on a stuck model.
const maxTransientFinishRetries = 2

// transientFinishBackoffFirst and transientFinishBackoffSecond space those
// resends. The failure is random on Google's side, so a short pause is enough
// and a second, longer one covers a brief blip.
const transientFinishBackoffFirst = 500 * time.Millisecond

const transientFinishBackoffSecond = time.Second

// streamResult is one model round as assembled from the provider stream.
type streamResult struct {
	ToolCalls    []provider.ToolCall
	Text         string
	ModelParts   []provider.Part
	Usage        *provider.Usage
	HadReasoning bool
	// FinishReason is the provider's abnormal stop reason for this round, or
	// empty after a normal finish.
	FinishReason string
	// Reasoning holds the accumulated thinking text. It is populated only when
	// the client-side thinking budget cut this round short, so the retry can
	// hand the model back what it already worked out.
	Reasoning string
	// FirstChunkAt and LastChunkAt bound the decode window: the arrival of the
	// first and last chunks that carried text, reasoning, or a tool call. A
	// usage-only final chunk is excluded so a provider that reports usage after
	// the reply does not stretch the clock. Both stay zero when the stream had
	// no content, which hides tok/s for a single buffered reply.
	FirstChunkAt time.Time
	LastChunkAt  time.Time
}

// overflowRetryMargin leaves a 10% buffer below the recalibrated message budget
// when retrying after a provider context-overflow error so minor per-message
// framing variance cannot trigger a second 400 on the single retry.
const overflowRetryMargin = 0.90

// overflowReportedLimitSafety mirrors defaultEstimateSafetyFactor when clamping
// against a provider-reported window that is smaller than configured.
const overflowReportedLimitSafety = 0.85

// truncateHistoryForOverflow recalibrates the token estimator when the provider
// reported exact token counts and trims history to fit before a one-shot retry.
// When the error carries no counts, it falls back to halving the message budget.
//
// When the provider reports only its limit, the prompt is known to exceed that
// limit, so limit+1 is used as a lower bound for the actual count. That keeps
// an under-calibrated estimator from computing a target the history already
// "fits" and retrying an unchanged, still-overflowing request.
func (r *Runner) truncateHistoryForOverflow(req *provider.GenerateRequest, rawEstimatedInput int, overErr error, round int, out chan<- ui.StreamEvent) {
	actual, reportedLimit, hasCounts := provider.OverflowTokens(overErr)
	mgr := r.contextManager()
	if hasCounts && mgr != nil && mgr.Enabled() {
		if reportedLimit > 0 {
			mgr.ObserveReportedContextLimit(reportedLimit)
		}
		switch {
		case actual > 0:
			mgr.ObserveOverflow(rawEstimatedInput, actual)
		case reportedLimit > 0:
			mgr.ObserveOverflow(rawEstimatedInput, reportedLimit+1)
		}
	}

	r.historyMu.Lock()
	est := r.estimateFn()
	overhead := r.estimateRequestOverhead(req.SystemInstruction, req.Tools)
	target := 0
	if hasCounts && (actual > 0 || reportedLimit > 0) && mgr != nil && mgr.Enabled() {
		budget := mgr.MessageBudget(overhead)
		if reportedLimit > 0 && reportedLimit < mgr.ContextLimit() {
			effectiveBudget := int(float64(reportedLimit)*overflowReportedLimitSafety) - overhead - mgr.ReservedResponseTokens()
			if effectiveBudget < 1 {
				effectiveBudget = 1
			}
			if effectiveBudget < budget {
				budget = effectiveBudget
			}
		}
		target = int(float64(budget) * overflowRetryMargin)
		if target < 1 {
			target = 1
		}
	} else if mgr != nil && mgr.Enabled() {
		target = mgr.MessageBudget(overhead) / 2
	}
	// The provider rejected the current history, so the retry must send less
	// of it. If the estimator still believes everything fits under target,
	// halve the current estimate instead so truncation always makes progress.
	if curEst := r.estimateMessages(r.history); target <= 0 || target >= curEst {
		target = max(1, curEst/2)
	}
	res := contextmgmt.TruncateHistoryToFit(r.history, target, est)
	if res.DroppedCount > 0 {
		r.history = res.NewHistory
	}
	var offloads []contextmgmt.PendingOffload
	if res.NewTokenCount > target {
		_, offloads = r.capOversizedHistoryLocked(target)
	}
	compactedSnap := append([]provider.Message(nil), r.history...)
	r.historyMu.Unlock()

	r.flushPendingOffloads(offloads)

	if r.sessionRecorder != nil {
		evData := map[string]any{
			"round":         round,
			"target_tokens": target,
			"dropped_count": res.DroppedCount,
		}
		if actual > 0 {
			evData["actual_tokens"] = actual
		}
		if reportedLimit > 0 {
			evData["limit_tokens"] = reportedLimit
		}
		if mgr != nil && mgr.Enabled() {
			evData["estimate_scale"] = mgr.EstimateScale()
		}
		r.sessionRecorder.RecordEvent("context_overflow_retry", evData)
	}
	if res.DroppedCount > 0 {
		r.recordHistoryCompactionMarker(compactedSnap, "overflow")
	}

	r.refreshSystemAtRebuild("truncation")
	if out != nil {
		infoText := "Context length overflow reported by provider. Truncated history and retrying once."
		if actual > 0 && reportedLimit > 0 {
			infoText = fmt.Sprintf("Provider reported %d input tokens (limit %d). Trimmed older history and retrying once.", actual, reportedLimit)
		}
		out <- ui.StreamEvent{
			Type: ui.StreamInfo,
			Text: infoText,
		}
	}
	r.syncContextGauge()
}

// retryTransientFinish reports whether a round that produced no text and no
// tool call should be sent again. retry is true after the backoff, so the
// caller reruns the round. stopped is true when ctx ends during that wait;
// the turn must end without recording the empty reply.
func (r *Runner) retryTransientFinish(
	ctx context.Context,
	out chan<- ui.StreamEvent,
	req *provider.GenerateRequest,
	res streamResult,
	providerID, model, mode string,
	round int,
	retries *int,
) (retry, stopped bool) {
	if !provider.IsTransientFinish(res.FinishReason) ||
		strings.TrimSpace(res.Text) != "" ||
		len(res.ToolCalls) != 0 ||
		*retries >= maxTransientFinishRetries ||
		ctx.Err() != nil {
		return false, false
	}
	*retries++
	if r.sessionRecorder != nil {
		r.sessionRecorder.RecordEvent("transient_finish_retry", map[string]any{
			"round":   round,
			"reason":  res.FinishReason,
			"attempt": *retries,
		})
	}
	r.recordAbortedRoundUsage(req, providerID, model, mode, res.Reasoning)
	notice := ui.StreamEvent{
		Type: ui.StreamInfo,
		Text: fmt.Sprintf("Gemini sent back a malformed reply. Retrying (%d/%d).", *retries, maxTransientFinishRetries),
	}
	select {
	case <-ctx.Done():
		return false, true
	case out <- notice:
	}
	backoffFn := r.transientBackoffFn
	if backoffFn == nil {
		backoffFn = transientFinishBackoff
	}
	timer := time.NewTimer(backoffFn(*retries))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false, true
	case <-timer.C:
		return true, false
	}
}

// transientFinishBackoff returns the pause before retry attempt n (1-based).
func transientFinishBackoff(attempt int) time.Duration {
	if attempt <= 1 {
		return transientFinishBackoffFirst
	}
	return transientFinishBackoffSecond
}

// consumeStream drains one provider stream, forwarding UI events as it goes
// and assembling the round's text, tool calls, parts and usage.
//
// budget, when positive, cuts the round short once the model's reasoning
// passes that many estimated tokens, returning errThinkingBudgetExceeded with
// the reasoning so far. Cancelling ctx is the caller's job: this returns as
// soon as the budget is spent, and the caller must stop the producer.
func (r *Runner) consumeStream(
	ctx context.Context,
	respCh <-chan provider.StreamResponse,
	out chan<- ui.StreamEvent,
	budget int,
) (streamResult, error) {
	return r.consumeStreamWithOptions(ctx, respCh, out, budget, false)
}

func (r *Runner) consumeStreamWithOptions(
	ctx context.Context,
	respCh <-chan provider.StreamResponse,
	out chan<- ui.StreamEvent,
	budget int,
	suppressErrors bool,
) (streamResult, error) {
	var modelText strings.Builder
	var reasoningText strings.Builder
	var res streamResult
	toolsEnabled := r.toolsEnabled()
	watch := newThinkingBudgetWatch(budget)
	var repWatch runawayStreamWatch
	streamDone := false

	fail := func(err error) (streamResult, error) {
		if !suppressErrors {
			out <- ui.StreamEvent{Type: ui.StreamError, Err: err}
		}
		return streamResult{HadReasoning: res.HadReasoning, Reasoning: reasoningText.String()}, err
	}

	for !streamDone {
		select {
		case <-ctx.Done():
			return fail(ctx.Err())
		case resp, ok := <-respCh:
			if !ok {
				streamDone = true
				continue
			}
			if resp.Error != nil {
				if provider.IsContextOverflow(resp.Error) && modelText.Len() == 0 && len(res.ToolCalls) == 0 {
					return streamResult{HadReasoning: res.HadReasoning, Reasoning: reasoningText.String()}, resp.Error
				}
				return fail(resp.Error)
			}
			if resp.RetryNotice != "" {
				if r.sessionRecorder != nil {
					r.sessionRecorder.RecordEvent("provider_retry", map[string]any{
						"message": resp.RetryNotice,
					})
				}
				r.verboseLog.LogInfo(resp.RetryNotice)
			}
			if streamChunkHasContent(resp) {
				now := time.Now()
				if res.FirstChunkAt.IsZero() {
					res.FirstChunkAt = now
				}
				res.LastChunkAt = now
			}
			if resp.ReasoningDelta != "" {
				res.HadReasoning = true
				watch.add(resp.ReasoningDelta)
				reasoningText.WriteString(resp.ReasoningDelta)
			}
			if resp.TextDelta != "" {
				modelText.WriteString(resp.TextDelta)
				if repWatch.Add(resp.TextDelta) {
					return streamResult{
						Text:         modelText.String(),
						HadReasoning: res.HadReasoning,
						Reasoning:    reasoningText.String(),
						Usage:        res.Usage,
						FirstChunkAt: res.FirstChunkAt,
						LastChunkAt:  res.LastChunkAt,
						FinishReason: "repetition_loop",
					}, errRunawayRepetition
				}
			}
			if resp.Usage != nil {
				res.Usage = resp.Usage
			}
			if len(resp.ModelParts) > 0 {
				if toolsEnabled {
					res.ModelParts = resp.ModelParts
				} else {
					res.ModelParts = stripFunctionCallParts(resp.ModelParts)
				}
			}
			if resp.FinishReason != "" {
				res.FinishReason = resp.FinishReason
			}
			if toolsEnabled {
				res.ToolCalls = append(res.ToolCalls, resp.ToolCalls...)
			}

			for _, ev := range MapStreamResponse(resp) {
				if ev.Type == ui.StreamDone {
					streamDone = true
					continue
				}
				select {
				case <-ctx.Done():
					return fail(ctx.Err())
				case out <- ev:
				}
			}

			// Only cut while the model is still purely thinking. Once answer
			// text or a tool call has arrived the thinking phase is over, and
			// cutting would throw away work the budget was never about.
			if modelText.Len() == 0 && len(res.ToolCalls) == 0 && watch.exceeded() {
				return streamResult{
					HadReasoning: res.HadReasoning,
					Reasoning:    watch.text(),
				}, errThinkingBudgetExceeded
			}
		}
	}

	res.Text = modelText.String()
	res.Reasoning = reasoningText.String()
	return res, nil
}

func stripFunctionCallParts(parts []provider.Part) []provider.Part {
	out := make([]provider.Part, 0, len(parts))
	for _, p := range parts {
		if p.FunctionCall != nil {
			cp := p
			cp.FunctionCall = nil
			if cp.Text == "" && cp.Reasoning == "" && cp.InlineData == nil && len(cp.ThoughtSignature) == 0 && cp.RedactedThinking == "" {
				continue
			}
			out = append(out, cp)
			continue
		}
		out = append(out, p)
	}
	return out
}

// streamChunkHasContent reports whether a chunk carries generated content.
// Usage-only frames (the final usage object on OpenAI-style streams) are not
// content: counting them would start or extend the decode clock after the
// model has already finished.
func streamChunkHasContent(resp provider.StreamResponse) bool {
	return resp.TextDelta != "" || resp.ReasoningDelta != "" || len(resp.ToolCalls) > 0
}

// generatedTokensForDecode prefers the provider's generated-token count and
// falls back to a character estimate when usage is missing or reports zero.
// The estimate covers answer text, reasoning, and tool calls so a streaming
// endpoint that never sends usage can still show tok/s.
func generatedTokensForDecode(usage *provider.Usage, text, reasoning string, calls []provider.ToolCall, modelParts []provider.Part) int {
	if usage != nil {
		if n := usage.GeneratedTokens(); n > 0 {
			return n
		}
	}
	return contextmgmt.EstimateTokens(decodeEstimateParts(text, reasoning, calls, modelParts))
}

// decodeEstimateParts builds the parts a missing-usage round should count.
// Verbatim model parts win when the provider sent them; reasoning is prepended
// when those parts omit it (Gemini thoughts travel as a separate stream).
func decodeEstimateParts(text, reasoning string, calls []provider.ToolCall, modelParts []provider.Part) []provider.Part {
	if len(modelParts) > 0 {
		if reasoning == "" {
			return modelParts
		}
		parts := make([]provider.Part, 0, 1+len(modelParts))
		parts = append(parts, provider.Part{Reasoning: reasoning})
		return append(parts, modelParts...)
	}
	parts := make([]provider.Part, 0, 1+len(calls))
	if text != "" || reasoning != "" {
		parts = append(parts, provider.Part{Text: text, Reasoning: reasoning})
	}
	for i := range calls {
		parts = append(parts, provider.Part{FunctionCall: &calls[i]})
	}
	return parts
}
