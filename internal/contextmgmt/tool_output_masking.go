package contextmgmt

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"strings"
)

// Masking constants ported from toolOutputMaskingService.ts.
const (
	// MaskingIndicatorTag wraps masked tool output so it is recognized and not
	// re-masked.
	MaskingIndicatorTag = "tool_output_masked"
	// ToolOutputsDir is the subdirectory under the output base for offloaded files.
	ToolOutputsDir = "tool-outputs"

	// genericPreviewThreshold is the content length above which a head/tail
	// preview is shown for non-shell tools.
	genericPreviewThreshold = 500
	// genericPreviewSlice is the head/tail character count for the preview.
	genericPreviewSlice = 250
	// simplePreviewMaxLines keeps a preview verbatim at or below this line count.
	simplePreviewMaxLines = 20
	// simplePreviewEdgeLines is the head/tail line count when eliding.
	simplePreviewEdgeLines = 10
)

// Exempt tool names whose outputs are always high-signal and never masked.
// These mirror the fork's EXEMPT_TOOLS; the corresponding tools are not yet
// ported, but the names are kept stable for parity.
const (
	activateSkillToolName    = "activate_skill"
	askUserToolName          = "ask_user"
	enterPlanModeToolName    = "enter_plan_mode"
	exitPlanModeToolName     = "exit_plan_mode"
	updateScratchpadToolName = "update_scratchpad"
)

// DefaultExemptTools returns the set of tools never subject to masking/ejection.
func DefaultExemptTools() map[string]bool {
	return map[string]bool{
		activateSkillToolName:    true,
		askUserToolName:          true,
		enterPlanModeToolName:    true,
		exitPlanModeToolName:     true,
		updateScratchpadToolName: true,
	}
}

var shellSectionRegex = regexp.MustCompile(`(?m)^(Output|Error|Exit Code|Signal|Background PIDs|Process Group PGID): `)

// MaskingResult reports the outcome of a masking pass.
type MaskingResult struct {
	// NewHistory has bulky tool outputs replaced by markers.
	NewHistory []Message
	// MaskedCount is the number of tool outputs masked.
	MaskedCount int
	// TokensSaved is the estimated tokens reclaimed.
	TokensSaved int
}

// Masker offloads bulky tool outputs to disk and replaces them with a compact
// marker. It implements the fork's "Hybrid Backward Scanned FIFO" algorithm.
type Masker struct {
	// Estimate overrides the default token estimator (test seam).
	Estimate EstimateFn
	// OutputDir is the base directory for offloaded tool-output files.
	OutputDir string
	// SessionID, when set, nests offloaded files under session-<id>.
	SessionID string
	// ExemptTools are never masked.
	ExemptTools map[string]bool
	// ShellToolName enables shell-aware previews for that tool.
	ShellToolName string
}

type prunablePart struct {
	contentIndex int
	partIndex    int
	tokens       int
}

// Mask scans history backward, identifies prunable tool outputs beyond the
// protection window, and — once the prunable buffer exceeds the trigger —
// replaces each with a compact preview marker. The input history is not
// mutated. Full tool outputs remain persisted in the session JSONL rather than
// duplicated into host temp files that workspace-confined read_file cannot
// open.
func (m *Masker) Mask(history []Message, cfg ToolOutputMaskingConfig) (MaskingResult, error) {
	if len(history) == 0 {
		return MaskingResult{NewHistory: history}, nil
	}
	estimate := m.Estimate
	if estimate == nil {
		estimate = EstimateTokens
	}

	keepImageTurns := cfg.MaxUnmaskedImageTurns
	if keepImageTurns <= 0 {
		keepImageTurns = DefaultMaxUnmaskedImageTurns
	}
	imgHistory, imgMasked, imgSaved := m.evictAgedToolImages(history, keepImageTurns, estimate)

	prunable, totalPrunable := m.scanPrunable(imgHistory, cfg, estimate)
	if totalPrunable < cfg.MinPrunableThresholdTokens {
		return MaskingResult{
			NewHistory:  imgHistory,
			MaskedCount: imgMasked,
			TokensSaved: imgSaved,
		}, nil
	}

	newHistory := imgHistory
	if imgMasked == 0 {
		newHistory = cloneHistory(imgHistory)
	}
	result := MaskingResult{
		NewHistory:  newHistory,
		MaskedCount: imgMasked,
		TokensSaved: imgSaved,
	}
	for _, item := range prunable {
		saved := m.maskPart(newHistory, item, estimate)
		if saved > 0 {
			result.MaskedCount++
			result.TokensSaved += saved
		}
	}
	return result, nil
}

// evictAgedToolImages strips FunctionResponse.Images from tool-result turns
// older than the newest keepTurns image-bearing turns, replacing each evicted
// image with a compact text note inside a cloned Response map. This runs
// independently of MinPrunableThresholdTokens so long visual loops (e.g.
// Blender/Studio/browser screenshots) never accumulate dozens of megabytes of
// vision payloads across turns.
func (m *Masker) evictAgedToolImages(
	history []Message,
	keepTurns int,
	estimate EstimateFn,
) ([]Message, int, int) {
	if len(history) == 0 || keepTurns < 0 {
		return history, 0, 0
	}

	var out []Message
	seenImageTurns := 0
	maskedCount := 0
	tokensSaved := 0

	for i := len(history) - 1; i >= 0; i-- {
		msg := history[i]
		msgHasToolImages := false
		for _, p := range msg.Parts {
			if p.FunctionResponse != nil && len(p.FunctionResponse.Images) > 0 {
				msgHasToolImages = true
				break
			}
		}
		if !msgHasToolImages {
			continue
		}
		seenImageTurns++
		if seenImageTurns <= keepTurns {
			continue
		}
		age := seenImageTurns - keepTurns

		if out == nil {
			out = cloneHistory(history)
		}
		newParts := make([]Part, len(msg.Parts))
		copy(newParts, msg.Parts)
		changed := false
		for j, p := range newParts {
			fr := p.FunctionResponse
			if fr == nil || len(fr.Images) == 0 {
				continue
			}
			if m.ExemptTools[fr.Name] {
				continue
			}
			beforeTokens := estimate([]Part{p})
			var stubs []string
			for _, img := range fr.Images {
				mime := img.MIMEType
				if mime == "" {
					mime = "image"
				}
				if img.Width > 0 && img.Height > 0 {
					stubs = append(stubs, fmt.Sprintf("[image masked after %d turns: %s %dx%d]", age, mime, img.Width, img.Height))
				} else {
					stubs = append(stubs, fmt.Sprintf("[image masked after %d turns: %s]", age, mime))
				}
			}
			clonedResp := make(map[string]any, len(fr.Response)+1)
			maps.Copy(clonedResp, fr.Response)
			clonedResp["images_masked"] = strings.Join(stubs, "; ")
			maskedFR := &FunctionResponse{
				Name:     fr.Name,
				CallID:   fr.CallID,
				Response: clonedResp,
				Duration: fr.Duration,
			}
			newParts[j] = Part{FunctionResponse: maskedFR}
			afterTokens := estimate([]Part{newParts[j]})
			if diff := beforeTokens - afterTokens; diff > 0 {
				tokensSaved += diff
			}
			maskedCount++
			changed = true
		}
		if changed {
			out[i] = Message{
				Role:     msg.Role,
				Parts:    newParts,
				Provider: msg.Provider,
				Model:    msg.Model,
				Wire:     msg.Wire,
			}
		}
	}
	if out == nil {
		return history, 0, 0
	}
	return out, maskedCount, tokensSaved
}

func (m *Masker) scanPrunable(history []Message, cfg ToolOutputMaskingConfig, estimate EstimateFn) ([]prunablePart, int) {
	scanStart := len(history) - 1
	if cfg.ProtectLatestTurn {
		scanStart = len(history) - 2
	}

	var prunable []prunablePart
	cumulative := 0
	boundaryReached := false
	total := 0

	for i := scanStart; i >= 0; i-- {
		parts := history[i].Parts
		for j := len(parts) - 1; j >= 0; j-- {
			fr := parts[j].FunctionResponse
			if fr == nil || fr.Response == nil {
				continue
			}
			if m.ExemptTools[fr.Name] {
				continue
			}
			if isResponseAlreadyMasked(fr) {
				continue
			}
			tokens := estimate([]Part{parts[j]})
			if !boundaryReached {
				cumulative += tokens
				if cumulative > cfg.ProtectionThresholdTokens {
					boundaryReached = true
					total += tokens
					prunable = append(prunable, prunablePart{contentIndex: i, partIndex: j, tokens: tokens})
				}
				continue
			}
			total += tokens
			prunable = append(prunable, prunablePart{contentIndex: i, partIndex: j, tokens: tokens})
		}
	}
	return prunable, total
}

func (m *Masker) maskPart(history []Message, item prunablePart, estimate EstimateFn) int {
	content := history[item.contentIndex]
	part := content.Parts[item.partIndex]
	fr := part.FunctionResponse
	if fr == nil || isResponseAlreadyMasked(fr) {
		return 0
	}
	rawContent := toolOutputContent(fr)
	if rawContent == "" {
		return 0
	}

	toolName := fr.Name
	if toolName == "" {
		toolName = "unknown_tool"
	}

	preview := m.buildPreview(toolName, fr.Response, rawContent)
	snippet := formatMaskedSnippet(preview)
	maskedPart := Part{FunctionResponse: &FunctionResponse{
		Name:     fr.Name,
		CallID:   fr.CallID,
		Response: map[string]any{"output": snippet},
	}}

	saved := item.tokens - estimate([]Part{maskedPart})
	if saved <= 0 {
		return 0
	}

	newParts := make([]Part, len(content.Parts))
	copy(newParts, content.Parts)
	newParts[item.partIndex] = maskedPart
	history[item.contentIndex] = Message{Role: content.Role, Parts: newParts, Provider: content.Provider, Model: content.Model, Wire: content.Wire}
	return saved
}

func (m *Masker) buildPreview(toolName string, response map[string]any, content string) string {
	if m.ShellToolName != "" && toolName == m.ShellToolName {
		return formatShellPreview(response)
	}
	if len(content) > genericPreviewThreshold {
		return content[:genericPreviewSlice] + "\n... [TRUNCATED] ...\n" + content[len(content)-genericPreviewSlice:]
	}
	return content
}

func toolOutputContent(fr *FunctionResponse) string {
	if fr.Response == nil {
		return ""
	}
	b, err := json.MarshalIndent(fr.Response, "", "  ")
	if err != nil {
		return ""
	}
	return string(b)
}

func isResponseAlreadyMasked(fr *FunctionResponse) bool {
	if fr == nil || fr.Response == nil {
		return false
	}
	out, ok := fr.Response["output"].(string)
	return ok && isAlreadyMasked(out)
}

func isAlreadyMasked(content string) bool {
	return strings.Contains(content, "<"+MaskingIndicatorTag)
}

func formatMaskedSnippet(preview string) string {
	return fmt.Sprintf("<%s>\n%s\n\n[Earlier tool output compacted to save context. Do not inspect internal temp or .sagittarius directories; if you need exact lines from a workspace file, call read_file with start_line/end_line.]\n</%s>",
		MaskingIndicatorTag, preview, MaskingIndicatorTag)
}

func formatShellPreview(response map[string]any) string {
	content := stringField(response, "output")
	if content == "" {
		content = stringField(response, "stdout")
	}

	headers := shellSectionRegex.FindAllStringSubmatchIndex(content, -1)
	if len(headers) == 0 {
		return formatSimplePreview(content)
	}

	var previewParts []string
	if pre := strings.TrimSpace(content[:headers[0][0]]); pre != "" {
		previewParts = append(previewParts, formatSimplePreview(pre))
	}
	for idx, h := range headers {
		name := content[h[2]:h[3]]
		sectionStart := h[1]
		sectionEnd := len(content)
		if idx+1 < len(headers) {
			sectionEnd = headers[idx+1][0]
		}
		section := strings.TrimSpace(content[sectionStart:sectionEnd])
		if name == "Output" {
			previewParts = append(previewParts, "Output: "+formatSimplePreview(section))
		} else {
			previewParts = append(previewParts, name+": "+section)
		}
	}
	preview := strings.Join(previewParts, "\n")

	preview = appendRootShellFields(preview, response, content)
	return preview
}

func appendRootShellFields(preview string, response map[string]any, content string) string {
	exitCode, hasExit := response["exitCode"]
	if !hasExit {
		exitCode, hasExit = response["exit_code"]
	}
	if hasExit && !isZeroOrNil(exitCode) {
		marker := fmt.Sprintf("Exit Code: %v", exitCode)
		if !strings.Contains(content, marker) {
			preview += fmt.Sprintf("\n[Exit Code: %v]", exitCode)
		}
	}
	if errVal, ok := response["error"]; ok && errVal != nil {
		marker := fmt.Sprintf("Error: %v", errVal)
		if !strings.Contains(content, marker) {
			preview += fmt.Sprintf("\n[Error: %v]", errVal)
		}
	}
	return preview
}

func formatSimplePreview(content string) string {
	lines := strings.Split(content, "\n")
	if len(lines) <= simplePreviewMaxLines {
		return content
	}
	head := lines[:simplePreviewEdgeLines]
	tail := lines[len(lines)-simplePreviewEdgeLines:]
	omitted := len(lines) - len(head) - len(tail)
	return fmt.Sprintf("%s\n\n... [%d lines omitted] ...\n\n%s",
		strings.Join(head, "\n"), omitted, strings.Join(tail, "\n"))
}

func stringField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func isZeroOrNil(v any) bool {
	switch n := v.(type) {
	case nil:
		return true
	case int:
		return n == 0
	case int64:
		return n == 0
	case float64:
		return n == 0
	default:
		return false
	}
}

func sanitizeFilenamePart(part string) string {
	var b strings.Builder
	for _, r := range part {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	return b.String()
}
