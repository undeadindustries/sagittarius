package contextmgmt

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Compression constants ported from chatCompressionService.ts.
const (
	// DefaultCompressionTokenThreshold is the fallback fraction of the context
	// window above which history is compressed.
	DefaultCompressionTokenThreshold = 0.5
	// DefaultLocalCompressionThreshold is the local-mode default (compress earlier).
	DefaultLocalCompressionThreshold = 0.4
	// DefaultLocalPreserveFraction is the fraction of recent history kept raw.
	DefaultLocalPreserveFraction = 0.2
	// DefaultMaxKeptBudgetFraction caps the raw tail kept after compression at
	// 30% of EffectiveLimit so resuming a multi-million-token session cannot
	// retain a 20% slice that exceeds the context window on its own.
	DefaultMaxKeptBudgetFraction = 0.30
	// defaultPostCompressTargetFraction is the post-compression fit ceiling as a
	// fraction of EffectiveLimit when TargetTokens is unset.
	defaultPostCompressTargetFraction = 0.70
	// compressionFunctionResponseTokenBudget caps preserved tool-response tokens.
	compressionFunctionResponseTokenBudget = 50_000
	// DefaultTruncateToolOutputThreshold is the char budget for budget truncation.
	DefaultTruncateToolOutputThreshold = 40_000
	// truncateHeadFraction is the head share of the truncate threshold.
	truncateHeadFraction = 0.2
)

// CompressionStatus mirrors the fork CompressionStatus enum.
type CompressionStatus int

const (
	// CompressionNoOp means nothing was compressed.
	CompressionNoOp CompressionStatus = iota
	// Compressed means history was summarized successfully.
	Compressed
	// ContentTruncated means only budget truncation was applied.
	ContentTruncated
	// CompressionFailedEmptySummary means the summarizer returned nothing usable.
	CompressionFailedEmptySummary
	// CompressionFailedInflatedTokenCount means the result grew, so it was rejected.
	CompressionFailedInflatedTokenCount
)

// CompressionInfo summarizes a compression pass for telemetry/UI.
type CompressionInfo struct {
	// OriginalTokenCount is the pre-compression token estimate.
	OriginalTokenCount int
	// NewTokenCount is the post-compression token estimate.
	NewTokenCount int
	// Status is the outcome.
	Status CompressionStatus
	// ChunksDropped is how many oldest summarizer chunks were skipped when
	// the history needed more than maxSummarizerPasses.
	ChunksDropped int
	// Summary is the raw <state_snapshot> text produced by the summarizer
	// (unframed) when Status == Compressed, for durable session compaction.
	Summary string
	// KeptCount is the number of raw trailing messages retained after the
	// summary/ack pair when Status == Compressed.
	KeptCount int
}

// CompressionResult carries the (possibly nil) new history and its info.
type CompressionResult struct {
	// NewHistory is the compressed history, or nil when unchanged.
	NewHistory []Message
	// Info describes the outcome.
	Info CompressionInfo
}

// Summarizer produces a summary string from the supplied contents using the
// active provider model. systemInstruction is the compression system prompt.
type Summarizer func(ctx context.Context, contents []Message, systemInstruction string) (string, error)

// Compressor summarizes older chat history to fit a context window, using the
// active provider model only (no secondary/per-utility model routing — AD-015).
type Compressor struct {
	// Summarize performs the LLM summarization turns. Required for real compression.
	Summarize Summarizer
	// Estimate overrides the default token estimator.
	Estimate EstimateFn
	// CountRequestTokens overrides the post-compression token counter.
	CountRequestTokens func([]Part) int
	// SaveTruncated offloads a truncated tool output and returns its workspace-readable
	// spill path. When nil (or when it returns an empty path), truncation still
	// applies using an inline "not retained" note instead of a dangling file path.
	SaveTruncated func(content, toolName string) (string, error)
	// TruncateThreshold is the char budget for budget truncation (default 40000).
	TruncateThreshold int
	// CompressionPrompt is the summarizer system instruction.
	CompressionPrompt string
}

// CompressOptions configures a single Compress call.
type CompressOptions struct {
	// History is the curated chat history (oldest first).
	History []Message
	// Force compresses regardless of threshold or failure latch (manual /compress only).
	Force bool
	// BudgetTriggered indicates the pre-turn budget was exceeded; bypasses threshold check but respects prior failure latch.
	BudgetTriggered bool
	// OriginalTokenCount is the pre-turn token estimate of History.
	OriginalTokenCount int
	// Threshold is the compression trigger fraction.
	Threshold float64
	// EffectiveLimit is the context window in tokens.
	EffectiveLimit int
	// PreserveFraction is the fraction of recent history kept raw.
	PreserveFraction float64
	// MaxKeptTokens caps the token budget of the raw tail kept after
	// compression. Zero uses DefaultMaxKeptBudgetFraction * EffectiveLimit.
	MaxKeptTokens int
	// TargetTokens is the post-compression token ceiling; if the compressed
	// result exceeds it, TruncateHistoryToFit trims whole turns between the
	// summary/ack pair and the current turn. Zero uses
	// defaultPostCompressTargetFraction * EffectiveLimit.
	TargetTokens int
	// HasFailedAttempt skips re-summarization after a prior failure.
	HasFailedAttempt bool
}

// WillCompress returns true if history will actually be compressed given the options.
func WillCompress(opts CompressOptions) bool {
	if len(opts.History) == 0 {
		return false
	}
	if !opts.Force && !opts.BudgetTriggered && belowThreshold(opts.OriginalTokenCount, opts.Threshold, opts.EffectiveLimit) {
		return false
	}
	return true
}

// Compress compresses history per the fork algorithm. It returns a result whose
// NewHistory is nil unless history actually changed.
func (c *Compressor) Compress(ctx context.Context, opts CompressOptions) (CompressionResult, error) {
	estimate := c.estimator()
	original := opts.OriginalTokenCount

	if !WillCompress(opts) {
		return noopResult(original), nil
	}

	truncated, err := c.truncateHistoryToBudget(opts.History)
	if err != nil {
		return CompressionResult{}, err
	}

	if opts.HasFailedAttempt && !opts.Force {
		return c.truncationOnlyResult(truncated, original, estimate), nil
	}

	split, err := FindCompressSplitPoint(truncated, 1-opts.PreserveFraction)
	if err != nil {
		return CompressionResult{}, fmt.Errorf("compression split point: %w", err)
	}
	maxKept := opts.MaxKeptTokens
	if maxKept <= 0 && opts.EffectiveLimit > 0 {
		maxKept = int(float64(opts.EffectiveLimit) * DefaultMaxKeptBudgetFraction)
	}
	if maxKept > 0 {
		if budgetSplit := findBudgetSplitPoint(truncated, maxKept, estimate); budgetSplit > split {
			split = budgetSplit
		}
	}
	historyToCompress := truncated[:split]
	historyToKeep := truncated[split:]
	if len(historyToCompress) == 0 {
		return noopResult(original), nil
	}

	finalSummary, dropped, err := c.summarizeChunked(ctx, historyToCompress, opts.EffectiveLimit)
	if err != nil {
		return CompressionResult{}, err
	}
	if finalSummary == "" {
		return CompressionResult{Info: CompressionInfo{
			OriginalTokenCount: original,
			NewTokenCount:      original,
			Status:             CompressionFailedEmptySummary,
			ChunksDropped:      dropped,
		}}, nil
	}

	extraHistory := buildCompressedHistory(finalSummary, historyToKeep)
	counter := c.requestTokenCounter()
	newTokenCount := counter(flattenParts(extraHistory))

	fitTarget := opts.TargetTokens
	if fitTarget <= 0 && opts.EffectiveLimit > 0 {
		fitTarget = int(float64(opts.EffectiveLimit) * defaultPostCompressTargetFraction)
	}
	if fitTarget > 0 && newTokenCount > fitTarget {
		truncRes := TruncateHistoryToFit(extraHistory, fitTarget, counter)
		if truncRes.DroppedCount > 0 {
			extraHistory = truncRes.NewHistory
			newTokenCount = truncRes.NewTokenCount
		}
	}

	if newTokenCount > original {
		return CompressionResult{Info: CompressionInfo{
			OriginalTokenCount: original,
			NewTokenCount:      newTokenCount,
			Status:             CompressionFailedInflatedTokenCount,
			ChunksDropped:      dropped,
		}}, nil
	}
	keptCount := 0
	if len(extraHistory) > preserveLeadingEntries {
		keptCount = len(extraHistory) - preserveLeadingEntries
	}
	return CompressionResult{
		NewHistory: extraHistory,
		Info: CompressionInfo{
			OriginalTokenCount: original,
			NewTokenCount:      newTokenCount,
			Status:             Compressed,
			ChunksDropped:      dropped,
			Summary:            finalSummary,
			KeptCount:          keptCount,
		},
	}, nil
}

func (c *Compressor) summarize(ctx context.Context, summaryHistory []Message) (string, error) {
	hasSnapshot := historyHasSnapshot(summaryHistory)
	anchor := newSnapshotInstruction
	if hasSnapshot {
		anchor = anchoredSnapshotInstruction
	}

	firstContents := append(cloneHistory(summaryHistory), Message{
		Role:  RoleUser,
		Parts: []Part{{Text: anchor + summarizerScratchpadCue}},
	})
	raw, err := c.Summarize(ctx, firstContents, c.CompressionPrompt)
	if err != nil {
		return "", fmt.Errorf("summarize history: %w", err)
	}
	// Extract before the replay below, not just at the end: the verification
	// pass re-sends this text as a model turn, so leaving the scratchpad in
	// would pay for it a second time on the way in as well as on the way out.
	summary := extractSnapshot(raw)

	verifyContents := append(cloneHistory(summaryHistory),
		Message{Role: RoleModel, Parts: []Part{{Text: summary}}},
		Message{Role: RoleUser, Parts: []Part{{Text: verificationInstruction}}},
	)
	verification, err := c.Summarize(ctx, verifyContents, c.CompressionPrompt)
	if err != nil {
		return "", fmt.Errorf("verify summary: %w", err)
	}

	chosen := extractSnapshot(verification)
	if chosen == "" {
		chosen = summary
	}
	return chosen, nil
}

// summarizeChunked summarizes history in budget-sized chunks. A history that
// fits in one chunk keeps the existing two-pass verify. An over-budget history
// is refined rolling: each pass sends the prior snapshot plus the next chunk.
// Verification is skipped when chunking. Oldest chunks beyond maxSummarizerPasses
// are dropped so the algorithm always terminates.
func (c *Compressor) summarizeChunked(ctx context.Context, history []Message, limit int) (string, int, error) {
	capped := CapMessagesForSummarizer(history, SummarizerMessageMaxChars)
	budget := summarizerBudget(limit)
	chunks := splitIntoBudgetedChunks(capped, budget, c.estimator())
	dropped := 0
	if len(chunks) > maxSummarizerPasses {
		dropped = len(chunks) - maxSummarizerPasses
		chunks = chunks[dropped:]
	}
	if len(chunks) == 0 {
		return "", dropped, nil
	}
	if len(chunks) == 1 {
		summary, err := c.summarize(ctx, chunks[0])
		return summary, dropped, err
	}
	var prior string
	for _, chunk := range chunks {
		summary, err := c.summarizePass(ctx, chunk, prior)
		if err != nil {
			return "", dropped, err
		}
		if summary == "" {
			return "", dropped, nil
		}
		prior = summary
	}
	return prior, dropped, nil
}

func (c *Compressor) summarizePass(ctx context.Context, chunk []Message, priorSnapshot string) (string, error) {
	contents := cloneHistory(chunk)
	if priorSnapshot != "" {
		contents = append([]Message{{Role: RoleModel, Parts: []Part{{Text: priorSnapshot}}}}, contents...)
	}
	anchor := newSnapshotInstruction
	if priorSnapshot != "" || historyHasSnapshot(contents) {
		anchor = anchoredSnapshotInstruction
	}
	contents = append(contents, Message{
		Role:  RoleUser,
		Parts: []Part{{Text: anchor + summarizerScratchpadCue}},
	})
	raw, err := c.Summarize(ctx, contents, c.CompressionPrompt)
	if err != nil {
		return "", fmt.Errorf("summarize history: %w", err)
	}
	return extractSnapshot(raw), nil
}

func belowThreshold(original int, threshold float64, limit int) bool {
	if threshold <= 0 {
		threshold = DefaultCompressionTokenThreshold
	}
	return float64(original) < threshold*float64(limit)
}

func (c *Compressor) truncationOnlyResult(truncated []Message, original int, estimate EstimateFn) CompressionResult {
	truncatedTokens := estimate(flattenParts(truncated))
	if truncatedTokens < original {
		return CompressionResult{
			NewHistory: truncated,
			Info: CompressionInfo{
				OriginalTokenCount: original,
				NewTokenCount:      truncatedTokens,
				Status:             ContentTruncated,
			},
		}
	}
	return noopResult(original)
}

// truncateHistoryToBudget applies a reverse token budget to function responses:
// recent tool outputs are kept in full; once the budget is exceeded, older
// large responses are truncated to a file-backed marker.
func (c *Compressor) truncateHistoryToBudget(history []Message) ([]Message, error) {
	estimate := c.estimator()
	counter := 0
	out := make([]Message, len(history))

	for i := len(history) - 1; i >= 0; i-- {
		content := history[i]
		newParts := make([]Part, 0, len(content.Parts))
		for j := len(content.Parts) - 1; j >= 0; j-- {
			part := content.Parts[j]
			if part.FunctionResponse == nil {
				newParts = prepend(newParts, part)
				continue
			}
			contentStr := functionResponseString(part.FunctionResponse)
			tokens := estimate([]Part{part})
			if counter+tokens <= compressionFunctionResponseTokenBudget {
				counter += tokens
				newParts = prepend(newParts, part)
				continue
			}
			if len(part.FunctionResponse.Images) > 0 && len(contentStr) <= c.truncateThreshold() {
				newResp := make(map[string]any, len(part.FunctionResponse.Response)+1)
				for k, v := range part.FunctionResponse.Response {
					newResp[k] = v
				}
				newResp["images_masked"] = fmt.Sprintf("[%d image(s) evicted during budget truncation]", len(part.FunctionResponse.Images))
				stripped := Part{
					FunctionResponse: &FunctionResponse{
						Name:     part.FunctionResponse.Name,
						CallID:   part.FunctionResponse.CallID,
						Response: newResp,
					},
					ThoughtSignature: part.ThoughtSignature,
				}
				addTokens := estimate([]Part{stripped})
				newParts = prepend(newParts, stripped)
				counter += addTokens
				continue
			}
			truncatedPart, addTokens, err := c.truncatePart(part, contentStr, estimate)
			if err != nil {
				newParts = prepend(newParts, part)
				counter += tokens
				continue
			}
			newParts = prepend(newParts, truncatedPart)
			counter += addTokens
		}
		out[i] = Message{Role: content.Role, Parts: newParts, Provider: content.Provider, Model: content.Model, Wire: content.Wire}
	}
	return out, nil
}

func (c *Compressor) truncatePart(part Part, contentStr string, estimate EstimateFn) (Part, int, error) {
	var outputFile string
	if c.SaveTruncated != nil {
		var err error
		outputFile, err = c.SaveTruncated(contentStr, part.FunctionResponse.Name)
		if err != nil {
			return Part{}, 0, err
		}
	}
	truncatedMessage := formatTruncatedToolOutput(contentStr, strings.TrimSpace(outputFile), c.truncateThreshold())
	truncatedPart := Part{FunctionResponse: &FunctionResponse{
		Name:     part.FunctionResponse.Name,
		CallID:   part.FunctionResponse.CallID,
		Response: map[string]any{"output": truncatedMessage},
	}}
	return truncatedPart, estimate([]Part{{Text: truncatedMessage}}), nil
}

func (c *Compressor) estimator() EstimateFn {
	if c.Estimate != nil {
		return c.Estimate
	}
	return EstimateTokens
}

func (c *Compressor) requestTokenCounter() func([]Part) int {
	if c.CountRequestTokens != nil {
		return c.CountRequestTokens
	}
	return EstimateTokens
}

func (c *Compressor) truncateThreshold() int {
	if c.TruncateThreshold > 0 {
		return c.TruncateThreshold
	}
	return DefaultTruncateToolOutputThreshold
}

// FindCompressSplitPoint returns the index of the oldest item to keep when
// compressing. It may return len(contents), meaning compress everything.
// fraction must be strictly between 0 and 1.
func FindCompressSplitPoint(contents []Message, fraction float64) (int, error) {
	if fraction <= 0 || fraction >= 1 {
		return 0, fmt.Errorf("fraction must be between 0 and 1")
	}

	charCounts := make([]int, len(contents))
	total := 0
	for i := range contents {
		charCounts[i] = contentCharCount(contents[i])
		total += charCounts[i]
	}
	target := float64(total) * fraction

	lastSplitPoint := 0
	cumulative := 0.0
	for i := range contents {
		if contents[i].Role == RoleUser && !hasFunctionResponse(contents[i]) {
			if cumulative >= target {
				return i, nil
			}
			lastSplitPoint = i
		}
		cumulative += float64(charCounts[i])
	}

	if len(contents) > 0 {
		last := contents[len(contents)-1]
		if last.Role == RoleModel && !hasFunctionCall(last) {
			return len(contents), nil
		}
	}
	return lastSplitPoint, nil
}

// findBudgetSplitPoint returns the earliest turn-opening user message index i
// such that contents[i:] fits within maxTailTokens. It never splits a
// functionCall from its functionResponse, and it never advances past the last
// turn-opening user message (AD-143 protected current turn) — an oversized
// current turn stays intact for CapOversizedMessages.
func findBudgetSplitPoint(contents []Message, maxTailTokens int, estimate EstimateFn) int {
	if len(contents) == 0 || maxTailTokens <= 0 || estimate == nil {
		return 0
	}

	var splitPoints []int
	for i := range contents {
		if contents[i].Role == RoleUser && !hasFunctionResponse(contents[i]) {
			splitPoints = append(splitPoints, i)
		}
	}
	if len(splitPoints) == 0 {
		if last := contents[len(contents)-1]; last.Role == RoleModel && !hasFunctionCall(last) {
			return len(contents)
		}
		return 0
	}

	// Walk backward from the latest turn boundary to include as many recent
	// whole turns as fit within maxTailTokens, stopping if adding one more
	// turn exceeds the budget. Always keep at least the latest user turn
	// unless history already ends on a completed model reply.
	best := splitPoints[len(splitPoints)-1]
	tokens := 0
	for idx := len(contents) - 1; idx >= 0; idx-- {
		tokens += estimate(contents[idx].Parts)
		if contents[idx].Role == RoleUser && !hasFunctionResponse(contents[idx]) {
			if tokens <= maxTailTokens {
				best = idx
			} else {
				break
			}
		}
	}

	// Mirror FindCompressSplitPoint: when history ends on a plain model text
	// reply (for example manual /compress between turns) and even that final
	// turn exceeds maxTailTokens, allow compressing the entire history.
	if best == splitPoints[len(splitPoints)-1] && tokens > maxTailTokens {
		if last := contents[len(contents)-1]; last.Role == RoleModel && !hasFunctionCall(last) {
			return len(contents)
		}
	}
	return best
}

// formatTruncatedToolOutput shows the first 20% and last 80% of maxChars with a
// marker in between. Ported verbatim from fileUtils.formatTruncatedToolOutput,
// including the thousands-separated counts used by the fork's golden tests.
func formatTruncatedToolOutput(contentStr, outputFile string, maxChars int) string {
	if len(contentStr) <= maxChars {
		return contentStr
	}
	headChars := int(math.Floor(float64(maxChars) * truncateHeadFraction))
	tailChars := maxChars - headChars
	head := contentStr[:headChars]
	tail := contentStr[len(contentStr)-tailChars:]
	omitted := len(contentStr) - headChars - tailChars
	if outputFile != "" {
		return fmt.Sprintf(
			"Output too large. Showing first %s and last %s characters. For full output see: %s\n%s\n\n... [%s characters omitted] ...\n\n%s",
			withThousands(headChars), withThousands(tailChars), outputFile, head, withThousands(omitted), tail,
		)
	}
	return fmt.Sprintf(
		"Output too large. Showing first %s and last %s characters (%s).\n%s\n\n... [%s characters omitted] ...\n\n%s",
		withThousands(headChars), withThousands(tailChars), notRetainedMarkerNote, head, withThousands(omitted), tail,
	)
}

func functionResponseString(fr *FunctionResponse) string {
	if fr.Response == nil {
		return "null"
	}
	if v, ok := fr.Response["output"].(string); ok {
		return v
	}
	if v, ok := fr.Response["content"].(string); ok {
		return v
	}
	b, err := json.MarshalIndent(fr.Response, "", "  ")
	if err != nil {
		return ""
	}
	return string(b)
}

// BuildCompactedHistory constructs a compressed conversation history consisting
// of the reference-framed summary user message, the canned assistant ack, and
// keep (with reasoning stripped prior to the latest user turn). Session resume
// calls this so $compact checkpoints produce the exact structure Compressor.Compress emits.
func BuildCompactedHistory(summary string, keep []Message) []Message {
	return buildCompressedHistory(summary, keep)
}

// ExtractCompactedSummary returns the raw summary payload inside history[0]
// when history starts with a reference-framed compression summary and canned
// assistant ack, or ("", false) when history does not begin with a summary pair.
func ExtractCompactedSummary(history []Message) (string, bool) {
	if len(history) < 2 || history[0].Role != RoleUser || history[1].Role != RoleModel {
		return "", false
	}
	if len(history[1].Parts) != 1 || history[1].Parts[0].Text != compressedSummaryAck {
		return "", false
	}
	if len(history[0].Parts) == 0 {
		return "", false
	}
	text := history[0].Parts[0].Text
	const prefix = compressedSummaryPrefix + "\n\n"
	const suffix = "\n\n" + compressedSummaryEndMarker
	if !strings.HasPrefix(text, prefix) || !strings.HasSuffix(text, suffix) {
		return "", false
	}
	inner := text[len(prefix) : len(text)-len(suffix)]
	if inner == "" {
		return "", false
	}
	return inner, true
}

func buildCompressedHistory(summary string, keep []Message) []Message {
	cleanedKeep := stripReasoningBeforeLastUser(keep)
	out := make([]Message, 0, len(cleanedKeep)+2)
	out = append(out,
		Message{Role: RoleUser, Parts: []Part{{Text: frameCompressedSummary(summary)}}},
		Message{Role: RoleModel, Parts: []Part{{Text: compressedSummaryAck}}},
	)
	return append(out, cleanedKeep...)
}

// stripReasoningBeforeLastUser clears Part.Reasoning on every message in keep
// that precedes the latest user message, matching the Qwen3.8 / GLM-4.7
// template rule ("clear thinking prior to the last user message") while
// preserving reasoning inside an active tool loop after the latest user turn.
func stripReasoningBeforeLastUser(keep []Message) []Message {
	lastUserIdx := lastGenuineUserIndex(keep)
	if lastUserIdx <= 0 {
		return keep
	}
	out := make([]Message, len(keep))
	copy(out, keep)
	for i := 0; i < lastUserIdx; i++ {
		if messageReasoningTokens(out[i], EstimateTokens) > 0 {
			out[i] = stripMessageReasoning(out[i])
		}
	}
	return out
}

// frameCompressedSummary labels the summary as reference material and closes it
// with an unambiguous boundary. It occupies the user slot, so without this the
// model reads a <state_snapshot> as something the user sent and starts emitting
// snapshots of its own instead of doing the work.
func frameCompressedSummary(summary string) string {
	return compressedSummaryPrefix + "\n\n" + summary + "\n\n" + compressedSummaryEndMarker
}

func historyHasSnapshot(history []Message) bool {
	for i := range history {
		for j := range history[i].Parts {
			if strings.Contains(history[i].Parts[j].Text, "<state_snapshot>") {
				return true
			}
		}
	}
	return false
}

func hasFunctionResponse(content Message) bool {
	return containsFunctionResponse(content)
}

func hasFunctionCall(content Message) bool {
	return containsFunctionCall(content)
}

func flattenParts(history []Message) []Part {
	total := 0
	for i := range history {
		total += len(history[i].Parts)
	}
	if total == 0 {
		return nil
	}
	parts := make([]Part, 0, total)
	for i := range history {
		parts = append(parts, history[i].Parts...)
	}
	return parts
}

func prepend(parts []Part, p Part) []Part {
	return append([]Part{p}, parts...)
}

func noopResult(tokens int) CompressionResult {
	return CompressionResult{Info: CompressionInfo{
		OriginalTokenCount: tokens,
		NewTokenCount:      tokens,
		Status:             CompressionNoOp,
	}}
}

// withThousands formats n with comma separators (e.g. 32000 -> "32,000"),
// matching JS Number.toLocaleString for the en-US locale used by the fork.
func withThousands(n int) string {
	s := strconv.Itoa(n)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	var out bytes.Buffer
	for i, digit := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			out.WriteByte(',')
		}
		out.WriteRune(digit)
	}
	if neg {
		return "-" + out.String()
	}
	return out.String()
}
