package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/planflow"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

const (
	// maxHistoricalToolPreviewBytes bounds a reopened tool card's output.
	// Live cards stream full output; history only needs enough to recognise
	// the call, and the full result stays in the session file.
	maxHistoricalToolPreviewBytes = 16 * 1024
	// maxHistoricalReasoningBytes bounds one entry's reasoning block, which
	// is collapsed by default and rarely re-read in full.
	maxHistoricalReasoningBytes = 256 * 1024
	// maxToolSummaryBytes bounds the one-line argument summary on a card.
	maxToolSummaryBytes = 512
	// displayTruncatedSuffix marks text cut to fit one transcript page.
	displayTruncatedSuffix = "\n\n… [display truncated; full text preserved on disk]"
	// previewTruncatedSuffix marks a capped tool result preview.
	previewTruncatedSuffix = "\n… [output truncated]"
	// toolStatusRunning, toolStatusDone, and toolStatusError are
	// TranscriptTool.Status values.
	toolStatusRunning = "running"
	toolStatusDone    = "done"
	toolStatusError   = "error"
	// noToolResultText fills a card whose call never recorded a response
	// (the turn was cancelled or the process died mid-call).
	noToolResultText = "No result was recorded for this call."
)

// toolSummaryArgKeys lists argument keys, in priority order, whose value best
// identifies a tool call on a collapsed card.
var toolSummaryArgKeys = []string{
	"file_path", "absolute_path", "path", "dir_path", "command",
	"pattern", "query", "url", "prompt", "description",
}

// transcriptPage is a built transcript plus the encoded size of each entry,
// computed once so paging never re-marshals to enforce the byte cap.
type transcriptPage struct {
	entries []protocol.TranscriptEntry
	sizes   []int
}

// transcriptCacheEntry keys a built transcript to the file state it came
// from, so repeated snapshot/history calls on an idle chat skip re-parsing.
type transcriptCacheEntry struct {
	path        string
	modTimeNano int64
	size        int64
	page        transcriptPage
}

// transcriptCache holds one session's most recent build. Its mutex guards
// only the pointer swap; file I/O and parsing happen outside it.
type transcriptCache struct {
	mu    sync.Mutex
	entry *transcriptCacheEntry
}

func (c *transcriptCache) get(path string, fi fs.FileInfo) (transcriptPage, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entry
	if e == nil || e.path != path || e.modTimeNano != fi.ModTime().UnixNano() || e.size != fi.Size() {
		return transcriptPage{}, false
	}
	return e.page, true
}

func (c *transcriptCache) put(path string, fi fs.FileInfo, page transcriptPage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entry = &transcriptCacheEntry{
		path:        path,
		modTimeNano: fi.ModTime().UnixNano(),
		size:        fi.Size(),
		page:        page,
	}
}

func (c *transcriptCache) invalidate() {
	c.mu.Lock()
	c.entry = nil
	c.mu.Unlock()
}

// fullTranscript returns the complete UI transcript for the session. It
// prefers the JSONL file because the file keeps every turn, including ones
// context compression removed from Runner history; it falls back to Runner
// history when recording is off, the file does not exist yet, or it cannot
// be parsed.
func (ms *managedSession) fullTranscript() transcriptPage {
	path := ms.eng.SessionFilePath()
	if path != "" {
		page, err := ms.transcriptFromFile(path)
		if err == nil {
			if len(page.entries) > 0 || len(ms.eng.Runner.History()) == 0 {
				return page
			}
		} else if !errors.Is(err, fs.ErrNotExist) && ms.logger != nil {
			ms.logger.Warn("transcript: falling back to in-memory history", "file", path, "error", err)
		}
	}
	return newTranscriptPage(buildSnapshotTranscript(ms.eng.Runner.History()))
}

func (ms *managedSession) transcriptFromFile(path string) (transcriptPage, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return transcriptPage{}, fmt.Errorf("stat session file: %w", err)
	}
	if page, ok := ms.transcripts.get(path, fi); ok {
		return page, nil
	}
	rec, err := session.LoadSession(path)
	if err != nil {
		return transcriptPage{}, fmt.Errorf("load session file: %w", err)
	}
	page := newTranscriptPage(buildTranscriptFromRecord(rec))
	ms.transcripts.put(path, fi, page)
	return page, nil
}

// newTranscriptPage measures every entry's encoded size, shrinking any entry
// that alone would exceed one page so every page fits under MaxFrameBytes.
func newTranscriptPage(entries []protocol.TranscriptEntry) transcriptPage {
	sizes := make([]int, len(entries))
	for i := range entries {
		entries[i], sizes[i] = fitEntry(entries[i], protocol.MaxTranscriptPageBytes)
	}
	return transcriptPage{entries: entries, sizes: sizes}
}

// entryWireBytes is the entry's JSON-encoded size, which is what counts
// against the frame limit (HTML-escaped <, >, & expand to six bytes each).
func entryWireBytes(e protocol.TranscriptEntry) int {
	b, err := json.Marshal(e)
	if err != nil {
		// Unreachable for these plain types; overestimate so the slicer
		// still isolates the entry on its own page.
		return protocol.MaxTranscriptPageBytes
	}
	return len(b)
}

// fitEntry caps reasoning, then shrinks text until the encoded entry fits in
// maxBytes. The ratio step converges in a few passes even for escape-heavy text.
func fitEntry(e protocol.TranscriptEntry, maxBytes int) (protocol.TranscriptEntry, int) {
	if len(e.Reasoning) > maxHistoricalReasoningBytes {
		e.Reasoning = truncateUTF8(e.Reasoning, maxHistoricalReasoningBytes) + displayTruncatedSuffix
	}
	size := entryWireBytes(e)
	const maxShrinkPasses = 8
	for pass := 0; size > maxBytes && pass < maxShrinkPasses; pass++ {
		if e.Text == "" {
			e.Reasoning = truncateUTF8(e.Reasoning, len(e.Reasoning)/2)
		} else {
			target := int(float64(len(e.Text)) * float64(maxBytes) / float64(size) * 0.9)
			e.Text = truncateUTF8(strings.TrimSuffix(e.Text, displayTruncatedSuffix), target) + displayTruncatedSuffix
		}
		size = entryWireBytes(e)
	}
	return e, size
}

// truncateUTF8 cuts s to at most n bytes without splitting a rune.
func truncateUTF8(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// clampPageLimit applies the protocol default and ceiling to a requested size.
func clampPageLimit(limit int) int {
	if limit <= 0 {
		return protocol.DefaultTranscriptPageLimit
	}
	return min(limit, protocol.MaxTranscriptPageLimit)
}

// sliceBefore returns the newest entries strictly before index before,
// bounded by limit and maxBytes, plus the absolute start of the slice. It
// always returns at least one entry when any exist before the cursor, so a
// client paging backward can never stall on an oversized entry.
func (p transcriptPage) sliceBefore(before, limit, maxBytes int) ([]protocol.TranscriptEntry, int) {
	before = max(0, min(before, len(p.entries)))
	limit = clampPageLimit(limit)
	start, total := before, 0
	for start > 0 && before-start < limit {
		next := p.sizes[start-1]
		if before-start > 0 && total+next > maxBytes {
			break
		}
		total += next
		start--
	}
	out := make([]protocol.TranscriptEntry, before-start)
	copy(out, p.entries[start:before])
	return out, start
}

// historicalToolResult pairs a persisted function response with its telemetry.
type historicalToolResult struct {
	response  map[string]any
	telemetry *session.ToolResultTelemetry
}

// indexToolResults maps call IDs to their responses across the whole record,
// with an ordered queue for legacy responses that carry no ID.
func indexToolResults(msgs []session.MessageRecord) (map[string]historicalToolResult, []historicalToolResult) {
	byID := make(map[string]historicalToolResult)
	var byOrder []historicalToolResult
	for mi := range msgs {
		msg := &msgs[mi]
		telemetry := make(map[string]*session.ToolResultTelemetry, len(msg.ToolResults))
		for ti := range msg.ToolResults {
			telemetry[msg.ToolResults[ti].ID] = &msg.ToolResults[ti]
		}
		for _, part := range msg.Content {
			fr := part.FunctionResponse
			if fr == nil {
				continue
			}
			resp, _ := fr.Response.(map[string]any) // non-object responses render as "ok"
			r := historicalToolResult{response: resp, telemetry: telemetry[fr.ID]}
			if fr.ID != "" {
				byID[fr.ID] = r
			} else {
				byOrder = append(byOrder, r)
			}
		}
	}
	return byID, byOrder
}

// buildTranscriptFromRecord converts a persisted session (already trimmed by
// $rewindTo) into UI transcript entries: user prompts with image counts,
// assistant text with reasoning, one entry per tool call with a bounded
// result preview, plan cards and review chips, and info/warning/error notes.
// Harness nudges and slash inputs are skipped, matching what the user saw.
func buildTranscriptFromRecord(rec *session.ConversationRecord) []protocol.TranscriptEntry {
	if rec == nil {
		return nil
	}
	byID, byOrder := indexToolResults(rec.Messages)
	orderIdx := 0
	nextResult := func(callID string) (historicalToolResult, bool) {
		if callID != "" {
			r, ok := byID[callID]
			return r, ok
		}
		if orderIdx < len(byOrder) {
			r := byOrder[orderIdx]
			orderIdx++
			return r, true
		}
		return historicalToolResult{}, false
	}

	out := make([]protocol.TranscriptEntry, 0, len(rec.Messages))
	turnNum := 0
	for mi := range rec.Messages {
		msg := &rec.Messages[mi]
		switch msg.Type {
		case session.MessageTypeUser:
			if e, ok := userTranscriptEntry(msg); ok {
				turnNum++
				e.Turn = turnNum
				e.MessageID = msg.ID
				out = append(out, e)
			}
		case session.MessageTypeModel:
			before := len(out)
			out = appendModelEntries(out, msg, nextResult)
			for i := before; i < len(out); i++ {
				out[i].Turn = turnNum
			}
		case session.MessageTypeInfo, session.MessageTypeWarning, session.MessageTypeError:
			if text := strings.TrimSpace(partsText(msg.Content)); text != "" {
				out = append(out, protocol.TranscriptEntry{Role: "info", Text: text, Turn: turnNum})
			}
		}
	}
	return out
}

const (
	turnAnchorPreviewMaxRunes = 240
	turnAnchorPromptMaxRunes  = 4096
)

// buildTurnAnchors extracts a lightweight, full-conversation turn index from
// entries so clients can render the turn-navigation dot rail and sticky prompt
// bar even when earlier transcript pages have not been fetched yet.
func buildTurnAnchors(entries []protocol.TranscriptEntry, turnFileCounts map[int]int) []protocol.TurnAnchor {
	var anchors []protocol.TurnAnchor
	turnSeq := 0
	for idx, e := range entries {
		if e.Role != "user" && e.Role != "plan_proceed" && e.Role != "plan_feedback" {
			continue
		}
		turnSeq++
		tNum := e.Turn
		if tNum <= 0 {
			tNum = turnSeq
		}
		singleLine := strings.Join(strings.Fields(e.Text), " ")
		if singleLine == "" && e.ImageCount > 0 {
			singleLine = "(attachment)"
		}
		anchors = append(anchors, protocol.TurnAnchor{
			Turn:            tNum,
			MessageID:       e.MessageID,
			Preview:         truncateRunesTranscript(singleLine, turnAnchorPreviewMaxRunes),
			PromptText:      truncateRunesTranscript(e.Text, turnAnchorPromptMaxRunes),
			ImageCount:      e.ImageCount,
			TranscriptIndex: idx,
			TrackedFiles:    turnFileCounts[tNum],
		})
	}
	return anchors
}

func truncateRunesTranscript(s string, maxRunes int) string {
	if maxRunes <= 0 || len(s) <= maxRunes {
		return s
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i] + "…"
		}
		count++
	}
	return s
}

// partsText joins a message's text parts the way the live UI concatenated them.
func partsText(parts []session.Part) string {
	var sb strings.Builder
	for _, p := range parts {
		if p.Text == "" {
			continue
		}
		if sb.Len() > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString(p.Text)
	}
	return sb.String()
}

func userTranscriptEntry(msg *session.MessageRecord) (protocol.TranscriptEntry, bool) {
	if msg.Origin == "harness" {
		return protocol.TranscriptEntry{}, false
	}
	text := strings.TrimSpace(partsText(msg.Content))
	if strings.HasPrefix(text, "/") || strings.HasPrefix(text, "?") {
		return protocol.TranscriptEntry{}, false
	}
	cleanText, attachedBlocks := stripAttachedFileBlocks(text)
	images := attachedBlocks
	for _, p := range msg.Content {
		if p.InlineData != nil {
			images++
		}
	}
	if cleanText == "" && images == 0 {
		// Function-response carrier or empty record.
		return protocol.TranscriptEntry{}, false
	}
	if kind, card, count, ok := planflow.ParseResponse(cleanText); ok {
		return protocol.TranscriptEntry{
			Role: planScrollbackRole(kind),
			Text: cleanText,
			Plan: &protocol.PlanCard{Path: card.Path, Title: card.Title, Comments: count},
		}, true
	}
	displayText := cleanText
	if displayText == "" && images > 0 {
		displayText = "(attachment)"
	}
	origin := ""
	switch msg.Origin {
	case session.OriginTeamLead, session.OriginGoogleChat:
		origin = msg.Origin
	}
	return protocol.TranscriptEntry{Role: "user", Origin: origin, Text: displayText, ImageCount: images}, true
}

const (
	attachedFileOpenPrefix = "<attached_file "
	attachedFileCloseTag   = "</attached_file>"
)

// stripAttachedFileBlocks removes harness-injected <attached_file .../> and
// <attached_file ...>...</attached_file> payloads from user transcript display
// text while counting each removed attachment so ImageCount reflects it.
func stripAttachedFileBlocks(text string) (string, int) {
	if !strings.Contains(text, attachedFileOpenPrefix) {
		return text, 0
	}
	var out strings.Builder
	count := 0
	rem := text
	for {
		idx := strings.Index(rem, attachedFileOpenPrefix)
		if idx < 0 {
			out.WriteString(rem)
			break
		}
		out.WriteString(rem[:idx])
		afterOpen := rem[idx:]
		gt := strings.IndexByte(afterOpen, '>')
		if gt < 0 {
			out.WriteString(afterOpen)
			break
		}
		if gt > 0 && afterOpen[gt-1] == '/' {
			count++
			rem = afterOpen[gt+1:]
			continue
		}
		body := afterOpen[gt+1:]
		closeIdx := strings.Index(body, attachedFileCloseTag)
		if closeIdx < 0 {
			out.WriteString(afterOpen)
			break
		}
		count++
		rem = body[closeIdx+len(attachedFileCloseTag):]
	}
	return strings.TrimSpace(out.String()), count
}

func appendModelEntries(
	out []protocol.TranscriptEntry,
	msg *session.MessageRecord,
	nextResult func(string) (historicalToolResult, bool),
) []protocol.TranscriptEntry {
	text := strings.TrimSpace(partsText(msg.Content))
	reasoning := ""
	if msg.Round != nil {
		reasoning = strings.TrimSpace(msg.Round.Reasoning)
	}
	if text != "" || reasoning != "" {
		out = append(out, protocol.TranscriptEntry{Role: "assistant", Text: text, Reasoning: reasoning})
	}
	for _, p := range msg.Content {
		fc := p.FunctionCall
		if fc == nil {
			continue
		}
		res, found := nextResult(fc.ID)
		if fc.Name == tools.PresentPlanToolName {
			call := &provider.ToolCall{ID: fc.ID, Name: fc.Name, Args: fc.Args}
			if card, ok := agent.PlanCardFromCallAndResponse(call, res.response); ok {
				out = append(out, protocol.TranscriptEntry{
					Role: "plan",
					Text: card.Title,
					Plan: &protocol.PlanCard{Path: card.Path, Title: card.Title, Summary: card.Summary},
				})
				continue
			}
		}
		out = append(out, protocol.TranscriptEntry{
			Role: "tool",
			Text: fc.Name,
			Tool: historicalTool(fc, res, found),
		})
	}
	return out
}

// historicalTool builds a bounded tool card from a persisted call/response.
func historicalTool(fc *session.FunctionCallPart, res historicalToolResult, found bool) *protocol.TranscriptTool {
	summary := tools.FormatTeamToolSummary(fc.Name, fc.Args)
	if summary == "" {
		summary = toolArgSummary(fc.Args)
	}
	t := &protocol.TranscriptTool{
		ID:      fc.ID,
		Name:    fc.Name,
		Summary: summary,
		Status:  toolStatusDone,
	}
	if !found {
		t.Status = toolStatusError
		t.ResultPreview = noToolResultText
		return t
	}
	text, exitCode, isErr := tools.FormatPersistedResult(fc.Name, res.response)
	if res.telemetry != nil {
		if res.telemetry.ExitCode != nil {
			exitCode = res.telemetry.ExitCode
		}
		if res.telemetry.Status == "error" || res.telemetry.Status == "denied" {
			isErr = true
		}
	}
	if isErr {
		t.Status = toolStatusError
	}
	t.ExitCode = exitCode
	if len(text) > maxHistoricalToolPreviewBytes {
		text = truncateUTF8(text, maxHistoricalToolPreviewBytes) + previewTruncatedSuffix
		t.Truncated = true
	}
	t.ResultPreview = text
	return t
}

// activeToolSnapshot captures the live state of one tool call during the
// currently executing turn so session/snapshot can display in-flight tools as
// "running" and already-completed tools in an in-flight batch with their real
// outcome before RecordFunctionResponses flushes the batch to JSONL.
type activeToolSnapshot struct {
	status    string // toolStatusRunning | toolStatusDone | toolStatusError
	preview   string
	truncated bool
	exitCode  *int
}

// overlayActiveTurnTools patches a shallow copy of entries when a turn is
// actively running so tool calls whose FunctionResponse has not yet flushed to
// the session JSONL are never mislabeled as failed ("No result was recorded for
// this call."). Callers must pass a fresh entries slice (such as sliceBefore's
// return value); any modified *protocol.TranscriptTool is cloned so cached
// transcript pages remain immutable.
func overlayActiveTurnTools(
	entries []protocol.TranscriptEntry,
	activeTurn string,
	activeTools map[string]activeToolSnapshot,
) {
	if activeTurn == "" || len(entries) == 0 {
		return
	}

	// Locate the trailing contiguous run of tool cards at the end of the
	// transcript (the currently executing model tool batch). Tool calls in
	// earlier turns that genuinely lacked a response stay marked error.
	trailingBatchStart := len(entries)
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Role != "tool" {
			break
		}
		trailingBatchStart = i
	}

	for i := range entries {
		t := entries[i].Tool
		if entries[i].Role != "tool" || t == nil {
			continue
		}
		// Only overlay calls that lacked a persisted FunctionResponse in JSONL.
		if t.Status != toolStatusError || t.ResultPreview != noToolResultText {
			continue
		}
		if snap, ok := activeTools[t.ID]; ok {
			toolCopy := *t
			toolCopy.Status = snap.status
			toolCopy.ResultPreview = snap.preview
			toolCopy.Truncated = snap.truncated
			if snap.exitCode != nil {
				ec := *snap.exitCode
				toolCopy.ExitCode = &ec
			} else {
				toolCopy.ExitCode = nil
			}
			entries[i].Tool = &toolCopy
			continue
		}
		if i >= trailingBatchStart {
			toolCopy := *t
			toolCopy.Status = toolStatusRunning
			toolCopy.ResultPreview = ""
			toolCopy.Truncated = false
			toolCopy.ExitCode = nil
			entries[i].Tool = &toolCopy
		}
	}
}

// toolArgSummary picks the most identifying argument as a one-line label.
func toolArgSummary(args map[string]any) string {
	for _, key := range toolSummaryArgKeys {
		s, ok := args[key].(string)
		if !ok {
			continue
		}
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if i := strings.IndexByte(s, '\n'); i >= 0 {
			s = s[:i] + " …"
		}
		if len(s) > maxToolSummaryBytes {
			s = truncateUTF8(s, maxToolSummaryBytes) + "…"
		}
		return s
	}
	return ""
}
