package provider

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	// AnthropicAPIVersion is the Messages/Models anthropic-version header sent
	// on every native Anthropic request.
	AnthropicAPIVersion = "2026-10-21"
	// VertexAnthropicVersion is the anthropic_version JSON body field required
	// by Google Cloud Vertex AI publishers/anthropic/models/*:streamRawPredict.
	VertexAnthropicVersion = "vertex-2023-10-16"
	// AnthropicThinkingBindingBeta enables thinking.block_binding controls so
	// preserved thinking blocks survive legitimate system/mode prompt updates.
	AnthropicThinkingBindingBeta = "thinking-binding-controls-2026-08-01"

	// AnthropicDefaultMaxTokens is the fallback max_tokens budget sent to
	// Anthropic when neither the request nor model capabilities specify one.
	AnthropicDefaultMaxTokens = anthropicDefaultMaxTokens

	anthropicDefaultMaxTokens          = 32_000
	anthropicDefaultThinkingBudget     = 10_000
	anthropicMinThinkingBudget         = 1024
	anthropicThinkingAnswerHeadroom    = 4096
	anthropicCacheControlTypeEphemeral = "ephemeral"
)

type anthropicCacheControl struct {
	Type string `json:"type"`
}

type anthropicSystemBlock struct {
	Type         string                 `json:"type"`
	Text         string                 `json:"text"`
	CacheControl *anthropicCacheControl `json:"cache_control,omitempty"`
}

type anthropicTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"input_schema"`
}

type anthropicBlockBinding struct {
	PrefixMismatchBehavior string `json:"prefix_mismatch_behavior,omitempty"`
}

type anthropicThinkingConfig struct {
	Type         string                 `json:"type"`
	BudgetTokens int                    `json:"budget_tokens,omitempty"`
	Display      string                 `json:"display,omitempty"`
	BlockBinding *anthropicBlockBinding `json:"block_binding,omitempty"`
}

type anthropicOutputConfig struct {
	Effort string `json:"effort,omitempty"`
}

type anthropicImageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

type anthropicContentBlock struct {
	Type string `json:"type"`
	// Text is used by type="text".
	Text string `json:"text,omitempty"`
	// Source is used by type="image".
	Source *anthropicImageSource `json:"source,omitempty"`
	// Thinking and Signature are used by type="thinking". Pointer lets an
	// omitted-display thinking block serialize an explicit empty "thinking": "".
	Thinking  *string `json:"thinking,omitempty"`
	Signature string  `json:"signature,omitempty"`
	// Data is used by type="redacted_thinking".
	Data string `json:"data,omitempty"`
	// ID, Name, and Input are used by type="tool_use". Input is pre-encoded
	// because Anthropic requires "input" on every tool_use block, and
	// omitempty drops an empty map while keeping a non-empty RawMessage "{}".
	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name,omitempty"`
	Input json.RawMessage `json:"input,omitempty"`
	// ToolUseID, Content, ContentBlocks, and IsError are used by type="tool_result".
	// When ContentBlocks is non-empty (multimodal tool results with images),
	// MarshalJSON encodes "content" as an array of blocks instead of a string.
	ToolUseID     string                  `json:"tool_use_id,omitempty"`
	Content       string                  `json:"content,omitempty"`
	ContentBlocks []anthropicContentBlock `json:"-"`
	IsError       bool                    `json:"is_error,omitempty"`
}

type anthropicContentBlockWire struct {
	Type      string                `json:"type"`
	Text      string                `json:"text,omitempty"`
	Source    *anthropicImageSource `json:"source,omitempty"`
	Thinking  *string               `json:"thinking,omitempty"`
	Signature string                `json:"signature,omitempty"`
	Data      string                `json:"data,omitempty"`
	ID        string                `json:"id,omitempty"`
	Name      string                `json:"name,omitempty"`
	Input     json.RawMessage       `json:"input,omitempty"`
	ToolUseID string                `json:"tool_use_id,omitempty"`
	Content   json.RawMessage       `json:"content,omitempty"`
	IsError   bool                  `json:"is_error,omitempty"`
}

// MarshalJSON preserves the compact string "content" wire shape for text-only
// tool_result blocks while emitting a structured block array when images are attached.
func (b anthropicContentBlock) MarshalJSON() ([]byte, error) {
	var rawContent json.RawMessage
	switch {
	case len(b.ContentBlocks) > 0:
		encoded, err := json.Marshal(b.ContentBlocks)
		if err != nil {
			return nil, err
		}
		rawContent = encoded
	case b.Content != "":
		encoded, err := json.Marshal(b.Content)
		if err != nil {
			return nil, err
		}
		rawContent = encoded
	}
	return json.Marshal(anthropicContentBlockWire{
		Type:      b.Type,
		Text:      b.Text,
		Source:    b.Source,
		Thinking:  b.Thinking,
		Signature: b.Signature,
		Data:      b.Data,
		ID:        b.ID,
		Name:      b.Name,
		Input:     b.Input,
		ToolUseID: b.ToolUseID,
		Content:   rawContent,
		IsError:   b.IsError,
	})
}

type anthropicMessage struct {
	Role    string                  `json:"role"`
	Content []anthropicContentBlock `json:"content"`
}

type anthropicRequestBody struct {
	AnthropicVersion string                   `json:"anthropic_version,omitempty"`
	Model            string                   `json:"model,omitempty"`
	MaxTokens        int                      `json:"max_tokens"`
	System           []anthropicSystemBlock   `json:"system,omitempty"`
	Messages         []anthropicMessage       `json:"messages"`
	Tools            []anthropicTool          `json:"tools,omitempty"`
	Stream           bool                     `json:"stream"`
	CacheControl     *anthropicCacheControl   `json:"cache_control,omitempty"`
	Thinking         *anthropicThinkingConfig `json:"thinking,omitempty"`
	OutputConfig     *anthropicOutputConfig   `json:"output_config,omitempty"`
	StopSequences    []string                 `json:"stop_sequences,omitempty"`
}

// AnthropicPlanOptions configures how BuildAnthropicRequestPlan encodes a
// GenerateRequest for Anthropic Messages.
type AnthropicPlanOptions struct {
	ToolsEnabled         bool
	SystemPromptOverride string
	DefaultMaxTokens     int
	ThinkingTypes        []string
	SupportedEfforts     []string
	// VertexMode encodes payloads for Vertex AI :streamRawPredict: sets
	// anthropic_version="vertex-2023-10-16" in the JSON body, omits "model"
	// (which lives in the URL), and omits direct-API thinking.block_binding.
	VertexMode bool
}

// AnthropicRequestPlan is the wire-ready Anthropic Messages payload.
type AnthropicRequestPlan struct {
	Body               anthropicRequestBody
	IncludeBindingBeta bool
}

// BuildAnthropicRequestPlan translates a neutral GenerateRequest to an
// Anthropic Messages API payload. Sampling parameters (temperature, top_p,
// top_k) are intentionally omitted because API version 2026-10-21 rejects them.
func BuildAnthropicRequestPlan(req *GenerateRequest, opts AnthropicPlanOptions) AnthropicRequestPlan {
	if req == nil {
		return AnthropicRequestPlan{}
	}

	sysText := strings.TrimSpace(req.SystemInstruction)
	if override := strings.TrimSpace(opts.SystemPromptOverride); override != "" {
		sysText = override
	}

	var systemBlocks []anthropicSystemBlock
	if sysText != "" {
		systemBlocks = []anthropicSystemBlock{{
			Type:         "text",
			Text:         sysText,
			CacheControl: &anthropicCacheControl{Type: anthropicCacheControlTypeEphemeral},
		}}
	}

	var tools []anthropicTool
	if opts.ToolsEnabled && len(req.Tools) > 0 {
		tools = ToolDeclarationsToAnthropic(req.Tools)
	}

	wireMessages := messagesToAnthropicMessages(req.Messages, req.KeepReasoningHistory)
	thinking, outputCfg := resolveAnthropicThinking(req, opts)
	includeBindingBeta := false
	if anthropicMessagesHaveThinking(wireMessages) {
		if thinking != nil && thinking.Type == "disabled" {
			// Anthropic forbids block_binding when thinking is disabled; strip
			// thinking blocks on the outbound wire instead.
			wireMessages = stripThinkingFromAnthropicMessages(wireMessages, 0)
		} else {
			if thinking == nil {
				adaptive, enabled, _ := anthropicThinkingCapabilities(req.Model, opts.ThinkingTypes)
				if adaptive {
					thinking = &anthropicThinkingConfig{Type: "adaptive"}
				} else if enabled {
					thinking = &anthropicThinkingConfig{Type: "enabled", BudgetTokens: anthropicDefaultThinkingBudget}
				}
			}
			if thinking != nil && !opts.VertexMode {
				thinking.BlockBinding = &anthropicBlockBinding{PrefixMismatchBehavior: "drop_block"}
				includeBindingBeta = true
			}
		}
	}

	maxTokens := opts.DefaultMaxTokens
	if maxTokens <= 0 {
		maxTokens = anthropicDefaultMaxTokens
	}
	if req.MaxOutputTokens != nil && *req.MaxOutputTokens > 0 {
		maxTokens = int(*req.MaxOutputTokens)
	}
	if thinking != nil && thinking.BudgetTokens > 0 && maxTokens <= thinking.BudgetTokens {
		if req.MaxOutputTokens != nil && *req.MaxOutputTokens > 0 && maxTokens > anthropicMinThinkingBudget+MinAnswerOutputTokens {
			thinking.BudgetTokens = maxTokens - MinAnswerOutputTokens
		} else {
			maxTokens = thinking.BudgetTokens + anthropicThinkingAnswerHeadroom
		}
	}

	body := anthropicRequestBody{
		Model:         req.Model,
		MaxTokens:     maxTokens,
		System:        systemBlocks,
		Messages:      wireMessages,
		Tools:         tools,
		Stream:        true,
		CacheControl:  &anthropicCacheControl{Type: anthropicCacheControlTypeEphemeral},
		Thinking:      thinking,
		OutputConfig:  outputCfg,
		StopSequences: append([]string(nil), req.StopSequences...),
	}
	if opts.VertexMode {
		body.AnthropicVersion = VertexAnthropicVersion
		body.Model = ""
	}

	return AnthropicRequestPlan{
		IncludeBindingBeta: includeBindingBeta,
		Body:               body,
	}
}

// ToolDeclarationsToAnthropic converts provider tool declarations to Anthropic
// custom tool definitions. Nil or empty schemas fall back to an empty object.
func ToolDeclarationsToAnthropic(tools []ToolDeclaration) []anthropicTool {
	if len(tools) == 0 {
		return nil
	}
	out := make([]anthropicTool, 0, len(tools))
	for _, t := range tools {
		schema := t.Parameters
		if len(schema) == 0 {
			schema = emptyObjectSchema
		}
		out = append(out, anthropicTool{
			Name:        t.Name,
			Description: t.Description,
			InputSchema: schema,
		})
	}
	return out
}

func resolveAnthropicThinking(req *GenerateRequest, opts AnthropicPlanOptions) (*anthropicThinkingConfig, *anthropicOutputConfig) {
	adaptive, enabled, disabled := anthropicThinkingCapabilities(req.Model, opts.ThinkingTypes)

	if req.SuppressThinking {
		if disabled {
			return &anthropicThinkingConfig{Type: "disabled"}, nil
		}
		if adaptive {
			return &anthropicThinkingConfig{Type: "adaptive"}, &anthropicOutputConfig{Effort: "low"}
		}
		return nil, nil
	}

	if req.Reasoning == nil || !req.Reasoning.Enabled {
		return nil, nil
	}

	effort := strings.ToLower(strings.TrimSpace(req.Reasoning.Effort))
	if effortSuppressesReasoning(effort) {
		if disabled {
			return &anthropicThinkingConfig{Type: "disabled"}, nil
		}
		if adaptive {
			return &anthropicThinkingConfig{Type: "adaptive"}, &anthropicOutputConfig{Effort: "low"}
		}
		return nil, nil
	}

	if adaptive {
		tc := &anthropicThinkingConfig{Type: "adaptive"}
		if req.IncludeThoughts {
			tc.Display = "summarized"
		}
		var oc *anthropicOutputConfig
		if effort != "" {
			if mapped := clampAnthropicEffort(effort, opts.SupportedEfforts); mapped != "" {
				oc = &anthropicOutputConfig{Effort: mapped}
			}
		}
		return tc, oc
	}

	if enabled {
		budget := req.ThinkingBudgetTokens
		if budget <= 0 {
			budget = anthropicDefaultThinkingBudget
		}
		if budget < anthropicMinThinkingBudget {
			budget = anthropicMinThinkingBudget
		}
		tc := &anthropicThinkingConfig{
			Type:         "enabled",
			BudgetTokens: budget,
		}
		if req.IncludeThoughts {
			tc.Display = "summarized"
		}
		return tc, nil
	}

	return nil, nil
}

func anthropicThinkingCapabilities(model string, discovered []string) (adaptive, enabled, disabled bool) {
	if len(discovered) > 0 {
		for _, t := range discovered {
			switch strings.ToLower(strings.TrimSpace(t)) {
			case "adaptive":
				adaptive = true
			case "enabled":
				enabled = true
			case "disabled":
				disabled = true
			}
		}
		return adaptive, enabled, disabled
	}

	m := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndex(m, "/"); i >= 0 {
		m = m[i+1:]
	}
	switch {
	case strings.Contains(m, "4-5"), strings.Contains(m, "4.5"), strings.Contains(m, "claude-3"):
		return false, true, true
	case strings.Contains(m, "opus-5"), strings.Contains(m, "sonnet-5"),
		strings.Contains(m, "fable-5"), strings.Contains(m, "mythos"):
		return true, false, false
	default:
		return true, false, true
	}
}

func clampAnthropicEffort(effort string, supported []string) string {
	switch effort {
	case "minimal":
		effort = "low"
	case "low", "medium", "high", "xhigh", "max":
	default:
		return ""
	}
	if len(supported) == 0 || slices.Contains(supported, effort) {
		return effort
	}
	rank := func(e string) int {
		switch e {
		case "low":
			return 1
		case "medium":
			return 2
		case "high":
			return 3
		case "xhigh":
			return 4
		case "max":
			return 5
		default:
			return 0
		}
	}
	target := rank(effort)
	best := supported[0]
	bestDiff := 999
	for _, cand := range supported {
		cRank := rank(cand)
		diff := cRank - target
		if diff < 0 {
			diff = -diff
		}
		if diff < bestDiff || (diff == bestDiff && cRank < rank(best)) {
			best = cand
			bestDiff = diff
		}
	}
	return best
}

func messagesToAnthropicMessages(messages []Message, keepReasoningHistory bool) []anthropicMessage {
	// Normalize non-Anthropic tool-call IDs here as well as in FilterHistoryForTarget
	// so auxiliary paths (compression summarizer, memory_compact, goal evaluation)
	// that bypass runner.buildGenerateRequest never send invalid tool_use.id values.
	messages = normalizeToolCallIDsForAnthropic(messages)
	lastUserTextIdx := -1
	for i, msg := range messages {
		if msg.Role != RoleUser {
			continue
		}
		hasFR := false
		hasUserContent := false
		for _, p := range msg.Parts {
			if p.FunctionResponse != nil {
				hasFR = true
				break
			}
			if strings.TrimSpace(p.Text) != "" || (p.InlineData != nil && len(p.InlineData.Data) > 0) {
				hasUserContent = true
			}
		}
		if !hasFR && hasUserContent {
			lastUserTextIdx = i
		}
	}

	legacyCounter := 0
	pairer := newToolCallPairer()
	out := make([]anthropicMessage, 0, len(messages))

	appendMsg := func(role string, blocks []anthropicContentBlock) {
		if len(blocks) == 0 {
			return
		}
		if n := len(out); n > 0 && out[n-1].Role == role {
			out[n-1].Content = append(out[n-1].Content, blocks...)
			return
		}
		out = append(out, anthropicMessage{Role: role, Content: blocks})
	}

	for i, msg := range messages {
		if len(msg.Parts) == 0 {
			continue
		}
		switch msg.Role {
		case RoleUser:
			var results []anthropicContentBlock
			var texts []anthropicContentBlock
			for _, part := range msg.Parts {
				if part.FunctionResponse != nil {
					fr := part.FunctionResponse
					callID := pairer.resolve(fr.Name, fr.CallID, "toolu_legacy_"+fr.Name)
					resultText := marshalAnthropicToolResult(fr.Response)
					block := anthropicContentBlock{
						Type:      "tool_result",
						ToolUseID: callID,
						IsError:   anthropicToolResultIsError(fr.Response),
					}
					if len(fr.Images) > 0 {
						contentBlocks := make([]anthropicContentBlock, 0, len(fr.Images)+1)
						if resultText != "" {
							contentBlocks = append(contentBlocks, anthropicContentBlock{
								Type: "text",
								Text: resultText,
							})
						}
						for _, img := range fr.Images {
							if len(img.Data) == 0 {
								continue
							}
							mediaType := img.MIMEType
							if mediaType == "" {
								mediaType = "image/png"
							}
							contentBlocks = append(contentBlocks, anthropicContentBlock{
								Type: "image",
								Source: &anthropicImageSource{
									Type:      "base64",
									MediaType: mediaType,
									Data:      base64.StdEncoding.EncodeToString(img.Data),
								},
							})
						}
						block.ContentBlocks = contentBlocks
					} else {
						block.Content = resultText
					}
					results = append(results, block)
				}
				if part.Text != "" {
					texts = append(texts, anthropicContentBlock{
						Type: "text",
						Text: part.Text,
					})
				}
				if part.InlineData != nil && len(part.InlineData.Data) > 0 {
					mediaType := part.InlineData.MIMEType
					if mediaType == "" {
						mediaType = "image/png"
					}
					blockType := "image"
					if strings.EqualFold(mediaType, "application/pdf") {
						blockType = "document"
						mediaType = "application/pdf"
					}
					texts = append(texts, anthropicContentBlock{
						Type: blockType,
						Source: &anthropicImageSource{
							Type:      "base64",
							MediaType: mediaType,
							Data:      base64.StdEncoding.EncodeToString(part.InlineData.Data),
						},
					})
				}
			}
			// tool_result blocks must precede user text blocks so they immediately
			// follow the assistant's tool_use message.
			blocks := make([]anthropicContentBlock, 0, len(results)+len(texts))
			blocks = append(blocks, results...)
			blocks = append(blocks, texts...)
			appendMsg("user", blocks)

		case RoleModel:
			inActiveTurn := lastUserTextIdx >= 0 && i > lastUserTextIdx
			keepThinking := inActiveTurn || keepReasoningHistory
			blocks := make([]anthropicContentBlock, 0, len(msg.Parts))
			for _, part := range msg.Parts {
				if part.RedactedThinking != "" {
					if keepThinking {
						blocks = append(blocks, anthropicContentBlock{
							Type: "redacted_thinking",
							Data: part.RedactedThinking,
						})
					}
					continue
				}
				if len(part.ThoughtSignature) > 0 && part.Text == "" && part.FunctionCall == nil && part.FunctionResponse == nil {
					if keepThinking {
						txt := part.Reasoning
						blocks = append(blocks, anthropicContentBlock{
							Type:      "thinking",
							Thinking:  &txt,
							Signature: string(part.ThoughtSignature),
						})
					}
					continue
				}
				if part.Text != "" {
					blocks = append(blocks, anthropicContentBlock{
						Type: "text",
						Text: part.Text,
					})
				}
				if part.FunctionCall != nil {
					callID := part.FunctionCall.ID
					if callID == "" {
						callID = "toolu_legacy_" + part.FunctionCall.Name + "_" + strconv.Itoa(legacyCounter)
						legacyCounter++
					}
					pairer.addCall(part.FunctionCall.Name, callID)
					blocks = append(blocks, anthropicContentBlock{
						Type:  "tool_use",
						ID:    callID,
						Name:  part.FunctionCall.Name,
						Input: json.RawMessage(marshalToolCallArgs(part.FunctionCall.Args)),
					})
				}
			}
			appendMsg("assistant", blocks)
		}
	}

	return out
}

func marshalAnthropicToolResult(resp map[string]any) string {
	if resp == nil {
		return "{}"
	}
	b, err := json.Marshal(resp)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func anthropicToolResultIsError(resp map[string]any) bool {
	if len(resp) == 0 {
		return false
	}
	if _, hasErr := resp["error"]; hasErr {
		return true
	}
	if isErr, ok := resp["isError"].(bool); ok && isErr {
		return true
	}
	return false
}

type anthropicInputTransformation struct {
	Type   string `json:"type"`
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// AnthropicSseEvent models one JSON data payload from Anthropic /v1/messages SSE.
type AnthropicSseEvent struct {
	Type                 string                         `json:"type"`
	Index                *int                           `json:"index,omitempty"`
	Message              *anthropicSseMessage           `json:"message,omitempty"`
	ContentBlock         *anthropicSseBlock             `json:"content_block,omitempty"`
	Delta                *anthropicSseDelta             `json:"delta,omitempty"`
	Usage                *anthropicSseUsage             `json:"usage,omitempty"`
	InputTransformations []anthropicInputTransformation `json:"input_transformations,omitempty"`
	Error                *anthropicSseErrorObj          `json:"error,omitempty"`
}

type anthropicSseMessage struct {
	ID                   string                         `json:"id"`
	Model                string                         `json:"model"`
	StopReason           string                         `json:"stop_reason"`
	Usage                *anthropicSseUsage             `json:"usage,omitempty"`
	InputTransformations []anthropicInputTransformation `json:"input_transformations,omitempty"`
}

type anthropicSseBlock struct {
	Type      string         `json:"type"`
	Text      string         `json:"text,omitempty"`
	Thinking  string         `json:"thinking,omitempty"`
	Signature string         `json:"signature,omitempty"`
	Data      string         `json:"data,omitempty"`
	ID        string         `json:"id,omitempty"`
	Name      string         `json:"name,omitempty"`
	Input     map[string]any `json:"input,omitempty"`
}

type anthropicSseDelta struct {
	Type        string `json:"type"`
	Text        string `json:"text,omitempty"`
	Thinking    string `json:"thinking,omitempty"`
	Signature   string `json:"signature,omitempty"`
	PartialJSON string `json:"partial_json,omitempty"`
	StopReason  string `json:"stop_reason,omitempty"`
}

type anthropicSseUsage struct {
	InputTokens              *int `json:"input_tokens,omitempty"`
	CacheReadInputTokens     *int `json:"cache_read_input_tokens,omitempty"`
	CacheCreationInputTokens *int `json:"cache_creation_input_tokens,omitempty"`
	OutputTokens             *int `json:"output_tokens,omitempty"`
}

type anthropicSseErrorObj struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

type anthropicAccumBlock struct {
	blockType   string
	text        strings.Builder
	thinking    strings.Builder
	signature   strings.Builder
	data        string
	id          string
	name        string
	partialJSON strings.Builder
	seedInput   map[string]any
	parsedArgs  map[string]any
	stopped     bool
}

// AnthropicSseMapperState holds per-stream state while decoding Anthropic SSE events.
type AnthropicSseMapperState struct {
	blocks          map[int]*anthropicAccumBlock
	order           []int
	inputTokens     int
	cacheReadTokens int
	cacheCreateToks int
	outputTokens    int
	stopReason      string
}

// NewAnthropicSseMapperState constructs a fresh SSE mapper state.
func NewAnthropicSseMapperState() *AnthropicSseMapperState {
	return &AnthropicSseMapperState{
		blocks: make(map[int]*anthropicAccumBlock),
	}
}

func (s *AnthropicSseMapperState) applyUsage(u *anthropicSseUsage) {
	if u == nil {
		return
	}
	if u.InputTokens != nil {
		s.inputTokens = *u.InputTokens
	}
	if u.CacheReadInputTokens != nil {
		s.cacheReadTokens = *u.CacheReadInputTokens
	}
	if u.CacheCreationInputTokens != nil {
		s.cacheCreateToks = *u.CacheCreationInputTokens
	}
	if u.OutputTokens != nil {
		s.outputTokens = *u.OutputTokens
	}
}

// MapAnthropicSseEvent translates one Anthropic SSE event into StreamResponse chunks.
func MapAnthropicSseEvent(event AnthropicSseEvent, state *AnthropicSseMapperState) ([]StreamResponse, error) {
	if state == nil {
		state = NewAnthropicSseMapperState()
	}

	switch event.Type {
	case "", "ping":
		return nil, nil

	case "message_start":
		if event.Message != nil {
			state.applyUsage(event.Message.Usage)
			if event.Message.StopReason != "" {
				state.stopReason = event.Message.StopReason
			}
			logAnthropicInputTransformations(event.Message.InputTransformations)
		}
		return nil, nil

	case "content_block_start":
		if event.ContentBlock == nil {
			return nil, nil
		}
		idx := outputIndex(event.Index)
		blk := &anthropicAccumBlock{
			blockType: event.ContentBlock.Type,
			data:      event.ContentBlock.Data,
			id:        event.ContentBlock.ID,
			name:      event.ContentBlock.Name,
			seedInput: event.ContentBlock.Input,
		}
		if event.ContentBlock.Text != "" {
			blk.text.WriteString(event.ContentBlock.Text)
		}
		if event.ContentBlock.Thinking != "" {
			blk.thinking.WriteString(event.ContentBlock.Thinking)
		}
		if event.ContentBlock.Signature != "" {
			blk.signature.WriteString(event.ContentBlock.Signature)
		}
		if _, exists := state.blocks[idx]; !exists {
			state.order = append(state.order, idx)
		}
		state.blocks[idx] = blk
		if event.ContentBlock.Text != "" {
			return []StreamResponse{{TextDelta: event.ContentBlock.Text}}, nil
		}
		return nil, nil

	case "content_block_delta":
		if event.Delta == nil {
			return nil, nil
		}
		idx := outputIndex(event.Index)
		blk := state.blocks[idx]
		if blk == nil {
			blk = &anthropicAccumBlock{}
			state.blocks[idx] = blk
			state.order = append(state.order, idx)
		}
		switch event.Delta.Type {
		case "text_delta":
			if blk.blockType == "" {
				blk.blockType = "text"
			}
			if event.Delta.Text != "" {
				blk.text.WriteString(event.Delta.Text)
				return []StreamResponse{{TextDelta: event.Delta.Text}}, nil
			}
		case "thinking_delta":
			if blk.blockType == "" {
				blk.blockType = "thinking"
			}
			if event.Delta.Thinking != "" {
				blk.thinking.WriteString(event.Delta.Thinking)
				return []StreamResponse{{ReasoningDelta: event.Delta.Thinking}}, nil
			}
		case "signature_delta":
			if event.Delta.Signature != "" {
				blk.signature.WriteString(event.Delta.Signature)
			}
		case "input_json_delta":
			if event.Delta.PartialJSON != "" {
				blk.partialJSON.WriteString(event.Delta.PartialJSON)
			}
		}
		return nil, nil

	case "content_block_stop":
		idx := outputIndex(event.Index)
		blk := state.blocks[idx]
		if blk == nil || blk.stopped {
			return nil, nil
		}
		blk.stopped = true
		if blk.blockType == "tool_use" {
			blk.parsedArgs = parseAnthropicToolArgs(blk)
			return []StreamResponse{{
				ToolCalls: []ToolCall{{
					ID:   blk.id,
					Name: blk.name,
					Args: blk.parsedArgs,
				}},
			}}, nil
		}
		return nil, nil

	case "message_delta":
		if event.Delta != nil && event.Delta.StopReason != "" {
			state.stopReason = event.Delta.StopReason
		}
		state.applyUsage(event.Usage)
		logAnthropicInputTransformations(event.InputTransformations)
		return nil, nil

	case "message_stop":
		if strings.EqualFold(strings.TrimSpace(state.stopReason), "model_context_window_exceeded") {
			return nil, fmt.Errorf("%w: model context window exceeded", ErrContextOverflow)
		}

		// Flush any unstopped tool_use block defensively.
		var extraCalls []ToolCall
		slices.Sort(state.order)
		modelParts := make([]Part, 0, len(state.order))
		for _, idx := range state.order {
			blk := state.blocks[idx]
			if blk == nil {
				continue
			}
			switch blk.blockType {
			case "thinking":
				txt := blk.thinking.String()
				sig := blk.signature.String()
				if txt != "" || sig != "" {
					modelParts = append(modelParts, Part{
						Reasoning:        txt,
						ThoughtSignature: []byte(sig),
					})
				}
			case "redacted_thinking":
				if blk.data != "" {
					modelParts = append(modelParts, Part{RedactedThinking: blk.data})
				}
			case "text":
				if txt := blk.text.String(); txt != "" {
					modelParts = append(modelParts, Part{Text: txt})
				}
			case "tool_use":
				if !blk.stopped {
					blk.stopped = true
					blk.parsedArgs = parseAnthropicToolArgs(blk)
					extraCalls = append(extraCalls, ToolCall{
						ID:   blk.id,
						Name: blk.name,
						Args: blk.parsedArgs,
					})
				}
				modelParts = append(modelParts, Part{
					FunctionCall: &ToolCall{
						ID:   blk.id,
						Name: blk.name,
						Args: blk.parsedArgs,
					},
				})
			}
		}

		var out []StreamResponse
		if len(extraCalls) > 0 {
			out = append(out, StreamResponse{ToolCalls: extraCalls})
		}

		finishReason := ""
		if anthropicFinishIsAbnormal(state.stopReason) {
			finishReason = state.stopReason
		}
		totalInput := state.inputTokens + state.cacheReadTokens + state.cacheCreateToks
		usage := &Usage{
			InputTokens:    totalInput,
			OutputTokens:   state.outputTokens,
			CachedTokens:   state.cacheReadTokens,
			CachedReported: true,
		}
		final := StreamResponse{
			Usage:        usage,
			FinishReason: finishReason,
		}
		if len(modelParts) > 0 {
			final.ModelParts = modelParts
		}
		out = append(out, final, StreamResponse{Done: true})
		return out, nil

	case "error":
		errType := ""
		msg := "Anthropic stream error"
		if event.Error != nil {
			errType = strings.TrimSpace(event.Error.Type)
			if m := strings.TrimSpace(event.Error.Message); m != "" {
				msg = m
			}
		}
		if strings.EqualFold(errType, "overloaded_error") {
			return nil, fmt.Errorf("%w: %s (retry the request)", ErrProviderOverloaded, msg)
		}
		if isOverflowMessage(strings.ToLower(msg)) {
			return nil, fmt.Errorf("%w: %s", ErrContextOverflow, msg)
		}
		if errType != "" {
			return nil, fmt.Errorf("anthropic stream error (%s): %s", errType, msg)
		}
		return nil, fmt.Errorf("anthropic stream error: %s", msg)

	default:
		// Ignore unrecognized event types per Anthropic streaming versioning policy.
		return nil, nil
	}
}

func parseAnthropicToolArgs(blk *anthropicAccumBlock) map[string]any {
	raw := strings.TrimSpace(blk.partialJSON.String())
	if raw != "" {
		return UnmarshalToolArguments(raw)
	}
	if len(blk.seedInput) > 0 {
		return blk.seedInput
	}
	return map[string]any{}
}

func anthropicMessagesHaveThinking(msgs []anthropicMessage) bool {
	for _, m := range msgs {
		for _, blk := range m.Content {
			if blk.Type == "thinking" || blk.Type == "redacted_thinking" {
				return true
			}
		}
	}
	return false
}

func stripThinkingFromAnthropicMessages(msgs []anthropicMessage, fromIndex int) []anthropicMessage {
	if fromIndex < 0 {
		fromIndex = 0
	}
	out := make([]anthropicMessage, 0, len(msgs))
	for i, m := range msgs {
		if i < fromIndex {
			out = append(out, m)
			continue
		}
		filtered := make([]anthropicContentBlock, 0, len(m.Content))
		for _, blk := range m.Content {
			if blk.Type == "thinking" || blk.Type == "redacted_thinking" {
				continue
			}
			filtered = append(filtered, blk)
		}
		if len(filtered) > 0 {
			out = append(out, anthropicMessage{Role: m.Role, Content: filtered})
		}
	}
	return out
}

func logAnthropicInputTransformations(transforms []anthropicInputTransformation) {
	for _, t := range transforms {
		slog.Debug("anthropic input transformation", "type", t.Type, "path", t.Path, "reason", t.Reason)
	}
}

var anthropicMsgIndexRE = regexp.MustCompile(`messages\.(\d+)`)

func isAnthropicThinkingBindingError(status int, body string) bool {
	if status != 400 {
		return false
	}
	lower := strings.ToLower(body)
	return strings.Contains(lower, "thinking") &&
		(strings.Contains(lower, "signature") ||
			strings.Contains(lower, "bound to a different conversation") ||
			strings.Contains(lower, "block_binding") ||
			strings.Contains(lower, "thinking-binding-controls") ||
			strings.Contains(lower, "cannot be modified"))
}

func stripAnthropicThinkingForFallback(plan AnthropicRequestPlan, errBody string) (AnthropicRequestPlan, bool) {
	fromIdx := 0
	if m := anthropicMsgIndexRE.FindStringSubmatch(errBody); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n >= 0 {
			fromIdx = n
		}
	}
	stripped := stripThinkingFromAnthropicMessages(plan.Body.Messages, fromIdx)
	// Also drop BlockBinding + beta header in case a proxy rejected block_binding.
	hadBinding := plan.IncludeBindingBeta || (plan.Body.Thinking != nil && plan.Body.Thinking.BlockBinding != nil)
	hadThinking := anthropicMessagesHaveThinking(plan.Body.Messages)
	if !hadBinding && !hadThinking {
		return plan, false
	}
	plan.Body.Messages = stripped
	if plan.Body.Thinking != nil && plan.Body.Thinking.BlockBinding != nil {
		tc := *plan.Body.Thinking
		tc.BlockBinding = nil
		plan.Body.Thinking = &tc
	}
	plan.IncludeBindingBeta = false
	return plan, true
}
