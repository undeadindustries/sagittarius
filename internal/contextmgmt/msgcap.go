package contextmgmt

import (
	"fmt"
	"math"
	"strings"
	"unicode/utf8"
)

const (
	// SummarizerMessageMaxChars is the default maximum character count for any
	// single message body sent to the compression summarizer.
	SummarizerMessageMaxChars = 6000
	// SummarizerMessageHeadChars is the head portion kept when capping.
	SummarizerMessageHeadChars = 4000
	// SummarizerMessageTailChars is the tail portion kept when capping.
	SummarizerMessageTailChars = 1500

	// SummarizerToolArgsMaxChars is the maximum character count for tool call arguments.
	SummarizerToolArgsMaxChars = 1500
	// SummarizerToolArgsHeadChars is the head portion for tool call args.
	SummarizerToolArgsHeadChars = 1200
	// SummarizerToolArgsTailChars is the tail portion for tool call args.
	SummarizerToolArgsTailChars = 200
)

// CapMessagesForSummarizer returns a copy of history where oversized message parts
// (text, tool arguments, tool responses) are capped to head/tail previews with an
// inline omission marker.
//
// Godoc note on AD-068 safety:
// Mutating historical tool calls or message contents IN LIVE CHAT HISTORY is
// prohibited by AD-068 because models mimic prior tool call shapes in the next turn.
// CapMessagesForSummarizer is used EXCLUSIVELY to format the transient, one-off
// prompt sent to the summarizer LLM to produce a <state_snapshot>. The capped
// message slice is never stored in session history, never recorded in JSONL, and
// never returned to the main chat model. Capping here bounds summarizer input size
// without any risk of model mimicry.
func CapMessagesForSummarizer(history []Message, maxChars int) []Message {
	if len(history) == 0 {
		return nil
	}
	if maxChars <= 0 {
		maxChars = SummarizerMessageMaxChars
	}
	headChars := SummarizerMessageHeadChars
	tailChars := SummarizerMessageTailChars
	if maxChars != SummarizerMessageMaxChars {
		headChars = int(math.Floor(float64(maxChars) * (4.0 / 6.0)))
		tailChars = int(math.Floor(float64(maxChars) * (1.5 / 6.0)))
		if headChars+tailChars >= maxChars {
			headChars = maxChars / 2
			tailChars = maxChars / 4
		}
	}

	out := make([]Message, len(history))
	for i, msg := range history {
		newParts := make([]Part, len(msg.Parts))
		for j, p := range msg.Parts {
			newParts[j] = capPartForSummarizer(p, maxChars, headChars, tailChars)
		}
		out[i] = Message{Role: msg.Role, Parts: newParts, Provider: msg.Provider, Model: msg.Model, Wire: msg.Wire}
	}
	return out
}

func capPartForSummarizer(p Part, maxChars, headChars, tailChars int) Part {
	res := p
	if p.Text != "" {
		if head, tail, omitted, capped := runeHeadTail(p.Text, maxChars, headChars, tailChars); capped {
			res.Text = fmt.Sprintf("%s\n\n... [%s characters omitted] ...\n\n%s", head, withThousands(omitted), tail)
		}
	}
	if p.FunctionCall != nil && len(p.FunctionCall.Args) > 0 {
		res.FunctionCall = capToolCallArgs(p.FunctionCall)
	}
	if p.FunctionResponse != nil && (len(p.FunctionResponse.Response) > 0 || len(p.FunctionResponse.Images) > 0) {
		res.FunctionResponse = capFunctionResponse(p.FunctionResponse, maxChars, headChars, tailChars)
	}
	return res
}

func capToolCallArgs(tc *ToolCall) *ToolCall {
	if tc == nil || len(tc.Args) == 0 {
		return tc
	}
	newArgs := make(map[string]any, len(tc.Args))
	changed := false
	for k, v := range tc.Args {
		if s, ok := v.(string); ok {
			if head, tail, omitted, capped := runeHeadTail(s, SummarizerToolArgsMaxChars, SummarizerToolArgsHeadChars, SummarizerToolArgsTailChars); capped {
				newArgs[k] = fmt.Sprintf("%s... [%s characters omitted] ...%s", head, withThousands(omitted), tail)
				changed = true
				continue
			}
		}
		newArgs[k] = v
	}
	if !changed {
		return tc
	}
	return &ToolCall{
		ID:   tc.ID,
		Name: tc.Name,
		Args: newArgs,
	}
}

func capFunctionResponse(fr *FunctionResponse, maxChars, headChars, tailChars int) *FunctionResponse {
	if fr == nil || (len(fr.Response) == 0 && len(fr.Images) == 0) {
		return fr
	}
	newResp := make(map[string]any, len(fr.Response)+1)
	changed := false
	for k, v := range fr.Response {
		if s, ok := v.(string); ok {
			if head, tail, omitted, capped := runeHeadTail(s, maxChars, headChars, tailChars); capped {
				newResp[k] = fmt.Sprintf("%s\n\n... [%s characters omitted] ...\n\n%s", head, withThousands(omitted), tail)
				changed = true
				continue
			}
		}
		newResp[k] = v
	}
	if len(fr.Images) > 0 {
		newResp["images_omitted"] = fmt.Sprintf("[%d tool image(s) omitted for summarizer]", len(fr.Images))
		changed = true
	}
	if !changed {
		return fr
	}
	return &FunctionResponse{
		Name:     fr.Name,
		CallID:   fr.CallID,
		Response: newResp,
	}
}

// runeHeadTail extracts a rune-safe head and tail slice when s exceeds maxChars
// runes, walking only headChars from the front and tailChars from the back
// instead of allocating a full []rune copy of s.
func runeHeadTail(s string, maxChars, headChars, tailChars int) (head string, tail string, omitted int, capped bool) {
	if len(s) <= maxChars {
		return s, "", 0, false
	}
	totalRunes := utf8.RuneCountInString(s)
	if totalRunes <= maxChars || headChars+tailChars >= totalRunes {
		return s, "", 0, false
	}

	headEnd := 0
	for range headChars {
		_, w := utf8.DecodeRuneInString(s[headEnd:])
		headEnd += w
	}

	tailStart := len(s)
	for range tailChars {
		_, w := utf8.DecodeLastRuneInString(s[:tailStart])
		tailStart -= w
	}

	return s[:headEnd], s[tailStart:], totalRunes - headChars - tailChars, true
}

const notRetainedMarkerNote = "full content not retained; re-run the tool with narrower arguments"

// PendingOffload pairs a caller-minted spill path with the full text to persist
// after in-memory history capping releases its locks.
type PendingOffload struct {
	Path    string
	Content string
}

// CapResult reports the result of CapOversizedMessages.
type CapResult struct {
	NewHistory    []Message
	CappedCount   int
	NewTokenCount int
	Offloads      []PendingOffload
}

// CapOversizedMessages reduces the size of oversized messages in history as a
// pure, I/O-free transform. When mintPath is non-nil and returns a non-empty
// path, the excerpt references that path and appends a PendingOffload to
// CapResult.Offloads for the caller to persist outside locks. When mintPath is
// nil or returns "", the message is still capped inline without a path so
// capping never depends on filesystem availability.
func CapOversizedMessages(history []Message, targetTokens int, estimate EstimateFn, mintPath func() string) CapResult {
	if estimate == nil {
		estimate = EstimateTokens
	}
	currentTokens := estimateHistoryTokens(history, estimate)
	if currentTokens <= targetTokens || len(history) == 0 {
		return CapResult{
			NewHistory:    cloneHistory(history),
			CappedCount:   0,
			NewTokenCount: currentTokens,
		}
	}

	out := cloneHistory(history)
	cappedCount := 0
	var offloads []PendingOffload

	nextPath := func() string {
		if mintPath == nil {
			return ""
		}
		return strings.TrimSpace(mintPath())
	}

	// Walk from oldest to newest, capping messages that exceed 4000 characters.
	const capThresholdChars = 4000
	const keepHeadChars = 800
	const keepTailChars = 400

	for i := range out {
		if currentTokens <= targetTokens {
			break
		}
		msg := out[i]
		newParts := make([]Part, len(msg.Parts))
		msgCapped := false
		for j, p := range msg.Parts {
			if p.Text != "" {
				if head, tail, omitted, capped := runeHeadTail(p.Text, capThresholdChars, keepHeadChars, keepTailChars); capped {
					file := nextPath()
					var cappedText string
					if file != "" {
						offloads = append(offloads, PendingOffload{Path: file, Content: p.Text})
						cappedText = fmt.Sprintf("Content too large. Showing first %s and last %s characters. For full content see: %s\n%s\n\n... [%s characters omitted] ...\n\n%s",
							withThousands(keepHeadChars), withThousands(keepTailChars), file, head, withThousands(omitted), tail)
					} else {
						cappedText = fmt.Sprintf("Content too large. Showing first %s and last %s characters (%s).\n%s\n\n... [%s characters omitted] ...\n\n%s",
							withThousands(keepHeadChars), withThousands(keepTailChars), notRetainedMarkerNote, head, withThousands(omitted), tail)
					}
					newParts[j] = Part{
						Text:             cappedText,
						ThoughtSignature: p.ThoughtSignature,
					}
					msgCapped = true
					continue
				}
			}
			if p.FunctionResponse != nil {
				contentStr := functionResponseString(p.FunctionResponse)
				if head, tail, omitted, capped := runeHeadTail(contentStr, capThresholdChars, keepHeadChars, keepTailChars); capped {
					file := nextPath()
					var truncatedMsg string
					if file != "" {
						offloads = append(offloads, PendingOffload{Path: file, Content: contentStr})
						truncatedMsg = fmt.Sprintf("Output too large. Showing first %s and last %s characters. For full output see: %s\n%s\n\n... [%s characters omitted] ...\n\n%s",
							withThousands(keepHeadChars), withThousands(keepTailChars), file, head, withThousands(omitted), tail)
					} else {
						truncatedMsg = fmt.Sprintf("Output too large. Showing first %s and last %s characters (%s).\n%s\n\n... [%s characters omitted] ...\n\n%s",
							withThousands(keepHeadChars), withThousands(keepTailChars), notRetainedMarkerNote, head, withThousands(omitted), tail)
					}
					newParts[j] = Part{
						FunctionResponse: &FunctionResponse{
							Name:     p.FunctionResponse.Name,
							CallID:   p.FunctionResponse.CallID,
							Response: map[string]any{"output": truncatedMsg},
						},
						ThoughtSignature: p.ThoughtSignature,
					}
					msgCapped = true
					continue
				} else if len(p.FunctionResponse.Images) > 0 {
					newResp := make(map[string]any, len(p.FunctionResponse.Response)+1)
					for k, v := range p.FunctionResponse.Response {
						newResp[k] = v
					}
					newResp["images_masked"] = fmt.Sprintf("[%d image(s) evicted to fit context budget]", len(p.FunctionResponse.Images))
					newParts[j] = Part{
						FunctionResponse: &FunctionResponse{
							Name:     p.FunctionResponse.Name,
							CallID:   p.FunctionResponse.CallID,
							Response: newResp,
						},
						ThoughtSignature: p.ThoughtSignature,
					}
					msgCapped = true
					continue
				}
			}
			newParts[j] = p
		}
		if msgCapped {
			oldMsgTokens := estimate(msg.Parts)
			newMsgTokens := estimate(newParts)
			out[i] = Message{Role: msg.Role, Parts: newParts, Provider: msg.Provider, Model: msg.Model, Wire: msg.Wire}
			cappedCount++
			currentTokens += newMsgTokens - oldMsgTokens
		}
	}
	if cappedCount > 0 {
		currentTokens = estimateHistoryTokens(out, estimate)
	}

	return CapResult{
		NewHistory:    out,
		CappedCount:   cappedCount,
		NewTokenCount: currentTokens,
		Offloads:      offloads,
	}
}
