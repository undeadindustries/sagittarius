package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/tools"
)

const (
	repeatToolGentleThreshold   = 3
	repeatToolDetailedThreshold = 5
	repeatToolStrongThreshold   = 8
	repeatToolPreviewRunes      = 300

	runawayMinBytes        = 16 * 1024
	runawayTailBytes       = 64 * 1024
	runawayFirstCheckBytes = 4 * 1024
	runawayWindowLen       = 60
	runawayMinRepeats      = 5
	runawayMinLines        = 8
	runawayWindowSamples   = 12
)

var (
	// errRunawayRepetition aborts a stream when the model falls into a severe
	// verbatim repetition loop so it stops burning tokens and latency.
	errRunawayRepetition = errors.New("runaway repetition loop detected in model stream")

	// runawayRepetitionPlaceholder replaces looped partial output in model
	// history so subsequent turns do not re-seed the repetition loop.
	runawayRepetitionPlaceholder = "[Output interrupted: runaway repetition loop detected.]"
)

// repeatToolTracker tracks consecutive rounds executing the exact same tool
// call signature (name + canonical JSON args). Denied and failed calls count
// deliberately because hammering a blocked call is a common doom-loop pattern;
// successful wait_until polling calls are exempt.
type repeatToolTracker struct {
	roundStreaks map[string]int
}

func (t *repeatToolTracker) Reset() {
	t.roundStreaks = nil
}

// Observe updates per-signature consecutive round streaks for the completed
// tool batch and returns an advisory reminder when a signature crosses a
// configured threshold (3, 5, or 8).
func (t *repeatToolTracker) Observe(calls []provider.ToolCall, responses []provider.FunctionResponse) string {
	if len(calls) == 0 {
		t.roundStreaks = nil
		return ""
	}
	respByID := make(map[string]map[string]any, len(responses))
	for _, resp := range responses {
		if resp.CallID != "" {
			respByID[resp.CallID] = resp.Response
		}
	}

	seen := make(map[string]provider.ToolCall, len(calls))
	for i, tc := range calls {
		resp := respByID[tc.ID]
		if resp == nil && i < len(responses) && responses[i].Name == tc.Name {
			resp = responses[i].Response
		}
		if tc.Name == tools.WaitUntilToolName && !toolResponseHasError(resp) {
			continue
		}
		key := canonicalToolCallKey(tc)
		if _, exists := seen[key]; !exists {
			seen[key] = tc
		}
	}
	if len(seen) == 0 {
		t.roundStreaks = nil
		return ""
	}

	next := make(map[string]int, len(seen))
	bestCount := 0
	var bestCall provider.ToolCall
	bestKey := ""
	for key, tc := range seen {
		streak := 1
		if t.roundStreaks != nil {
			streak = t.roundStreaks[key] + 1
		}
		next[key] = streak
		if streak > bestCount || (streak == bestCount && key < bestKey) {
			bestCount = streak
			bestCall = tc
			bestKey = key
		}
	}
	t.roundStreaks = next

	return formatRepeatToolReminder(bestCall, bestCount)
}

func toolResponseHasError(resp map[string]any) bool {
	if len(resp) == 0 {
		return false
	}
	v, ok := resp["error"]
	return ok && v != nil && fmt.Sprint(v) != ""
}

func canonicalToolCallKey(tc provider.ToolCall) string {
	return tc.Name + "\x00" + canonicalArgsJSON(tc.Args)
}

func canonicalArgsJSON(args map[string]any) string {
	if len(args) == 0 {
		return "{}"
	}
	// Go's encoding/json sorts map keys deterministically at every nesting level.
	b, err := json.Marshal(args)
	if err != nil {
		return fmt.Sprint(args)
	}
	return string(b)
}

func formatRepeatToolReminder(tc provider.ToolCall, count int) string {
	switch count {
	case repeatToolGentleThreshold:
		return fmt.Sprintf(
			"[SYSTEM NOTE] You have called %s with the same arguments %d rounds in a row. Stop and reconsider whether repeating it can make progress; if it will not, try a different approach or explain the blocker.",
			tc.Name, count,
		)
	case repeatToolDetailedThreshold, repeatToolStrongThreshold:
		preview := truncateRunes(canonicalArgsJSON(tc.Args), repeatToolPreviewRunes)
		return fmt.Sprintf(
			"[SYSTEM NOTE] Repeated identical tool call detected: %s (%d consecutive rounds) with arguments %s. Do not repeat this exact call again — change strategy, inspect a different source, or report the blocker clearly to the user.",
			tc.Name, count, preview,
		)
	default:
		return ""
	}
}

// runawayStreamWatch detects severe verbatim repetition loops inside a live
// model text stream while bounding retained memory to runawayTailBytes.
type runawayStreamWatch struct {
	tail           []byte
	totalBytes     int
	bytesSinceScan int
	nextScanBytes  int
}

// Add appends delta to the bounded tail window and returns true once the
// recent text is dominated by runaway repetition.
func (w *runawayStreamWatch) Add(delta string) bool {
	if delta == "" {
		return false
	}
	w.totalBytes += len(delta)
	w.bytesSinceScan += len(delta)
	w.tail = append(w.tail, delta...)
	// Compact only when the buffer exceeds 2x runawayTailBytes to avoid O(N^2)
	// reallocations on small streaming token deltas.
	if len(w.tail) > 2*runawayTailBytes {
		cut := len(w.tail) - runawayTailBytes
		for cut < len(w.tail) && !utf8.RuneStart(w.tail[cut]) {
			cut++
		}
		n := copy(w.tail, w.tail[cut:])
		w.tail = w.tail[:n]
	}
	if w.nextScanBytes == 0 {
		w.nextScanBytes = runawayFirstCheckBytes
	}
	if w.totalBytes < runawayMinBytes || w.bytesSinceScan < w.nextScanBytes {
		return false
	}
	w.bytesSinceScan = 0
	w.nextScanBytes = min(w.nextScanBytes*2, runawayTailBytes)
	window := w.tail
	if len(window) > runawayTailBytes {
		cut := len(window) - runawayTailBytes
		for cut < len(window) && !utf8.RuneStart(window[cut]) {
			cut++
		}
		window = window[cut:]
	}
	return isRunawayRepetition(string(window))
}

func isRunawayRepetition(tail string) bool {
	if len(tail) < runawayMinBytes {
		return false
	}
	lines := normalizedNonEmptyLines(tail)
	if len(lines) >= runawayMinLines {
		unique := make(map[string]struct{}, len(lines))
		counts := make(map[string]int, len(lines))
		maxLineCount := 0
		for _, line := range lines {
			unique[line] = struct{}{}
			c := counts[line] + 1
			counts[line] = c
			if c > maxLineCount {
				maxLineCount = c
			}
		}
		// Distinct batch rows (e.g. SQL INSERT statements or JSON lines) can
		// share long boilerplate prefixes without being a stuck loop.
		if len(unique)*2 > len(lines) {
			return false
		}
		if maxLineCount >= runawayMinRepeats && maxLineCount*2 >= len(lines) {
			return true
		}
	}
	return isWindowRepetitionDominated(tail)
}

func normalizedNonEmptyLines(s string) []string {
	var out []string
	for line := range strings.SplitSeq(s, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func isWindowRepetitionDominated(tail string) bool {
	n := len(tail)
	if n < runawayWindowLen*runawayMinRepeats {
		return false
	}
	maxStart := n - runawayWindowLen
	step := max(maxStart/runawayWindowSamples, 1)
	seen := make(map[string]struct{}, runawayWindowSamples+1)
	for pos := maxStart; pos >= 0; pos -= step {
		win := tail[pos : pos+runawayWindowLen]
		if _, dup := seen[win]; dup {
			continue
		}
		seen[win] = struct{}{}
		count := strings.Count(tail, win)
		if count >= runawayMinRepeats && count*runawayWindowLen*2 >= n {
			return true
		}
		if len(seen) >= runawayWindowSamples {
			break
		}
	}
	return false
}
