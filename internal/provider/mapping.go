package provider

import (
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"

	"google.golang.org/genai"

	"github.com/undeadindustries/sagittarius/internal/config"
)

func dataURL(mime string, data []byte) string {
	if mime == "" {
		mime = "application/octet-stream"
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
}

// MessagesToGenaiContents converts provider messages to Gemini Content values.
func MessagesToGenaiContents(messages []Message) []*genai.Content {
	out := make([]*genai.Content, 0, len(messages))
	for _, msg := range messages {
		if content := messageToGenaiContent(msg); content != nil {
			out = append(out, content)
		}
	}
	return out
}

func messageToGenaiContent(msg Message) *genai.Content {
	parts := partsToGenai(msg.Parts)
	if len(parts) == 0 {
		return nil
	}
	return &genai.Content{
		Role:  string(msg.Role),
		Parts: parts,
	}
}

func partsToGenai(parts []Part) []*genai.Part {
	out := make([]*genai.Part, 0, len(parts))
	for _, part := range parts {
		var gp *genai.Part
		switch {
		case part.InlineData != nil && len(part.InlineData.Data) > 0:
			gp = genai.NewPartFromBytes(part.InlineData.Data, part.InlineData.MIMEType)
		case part.Text != "":
			gp = genai.NewPartFromText(part.Text)
		case part.FunctionCall != nil:
			gp = genai.NewPartFromFunctionCall(
				part.FunctionCall.Name,
				part.FunctionCall.Args,
			)
			if part.FunctionCall.ID != "" && gp.FunctionCall != nil {
				gp.FunctionCall.ID = part.FunctionCall.ID
			}
		case part.FunctionResponse != nil:
			gp = genai.NewPartFromFunctionResponse(
				part.FunctionResponse.Name,
				part.FunctionResponse.Response,
			)
			if part.FunctionResponse.CallID != "" && gp.FunctionResponse != nil {
				gp.FunctionResponse.ID = part.FunctionResponse.CallID
			}
		default:
			continue
		}
		// Replay the Gemini thought signature verbatim. Required on model
		// functionCall parts within the active tool-calling turn (see AD on
		// thought signatures); harmless on text parts.
		if len(part.ThoughtSignature) > 0 {
			gp.ThoughtSignature = part.ThoughtSignature
		}
		out = append(out, gp)
	}
	return out
}

// ToolDeclarationsToGenai converts provider tool declarations to Gemini tools.
func ToolDeclarationsToGenai(tools []ToolDeclaration) []*genai.Tool {
	if len(tools) == 0 {
		return nil
	}
	decls := make([]*genai.FunctionDeclaration, 0, len(tools))
	for _, tool := range tools {
		decls = append(decls, toolDeclarationToGenai(tool))
	}
	return []*genai.Tool{{FunctionDeclarations: decls}}
}

func toolDeclarationToGenai(tool ToolDeclaration) *genai.FunctionDeclaration {
	decl := &genai.FunctionDeclaration{
		Name:        tool.Name,
		Description: tool.Description,
	}
	if len(tool.Parameters) > 0 {
		decl.ParametersJsonSchema = tool.Parameters
	}
	return decl
}

// GenaiPartsToParts converts Gemini parts back to provider parts.
func GenaiPartsToParts(parts []*genai.Part) []Part {
	out := make([]Part, 0, len(parts))
	for _, part := range parts {
		if part == nil {
			continue
		}
		var p Part
		switch {
		case part.Text != "":
			p = Part{Text: part.Text}
		case part.FunctionCall != nil:
			p = Part{FunctionCall: functionCallFromGenai(part.FunctionCall)}
		case part.FunctionResponse != nil:
			p = Part{
				FunctionResponse: &FunctionResponse{
					Name:     part.FunctionResponse.Name,
					Response: part.FunctionResponse.Response,
				},
			}
		default:
			continue
		}
		if len(part.ThoughtSignature) > 0 {
			p.ThoughtSignature = part.ThoughtSignature
		}
		out = append(out, p)
	}
	return out
}

// ToolCallsFromGenaiResponse extracts tool calls from a stream chunk.
func ToolCallsFromGenaiResponse(resp *genai.GenerateContentResponse) []ToolCall {
	if resp == nil {
		return nil
	}
	calls := resp.FunctionCalls()
	if len(calls) == 0 {
		return nil
	}
	out := make([]ToolCall, 0, len(calls))
	for _, call := range calls {
		if tc := functionCallFromGenai(call); tc != nil {
			out = append(out, *tc)
		}
	}
	return out
}

func functionCallFromGenai(call *genai.FunctionCall) *ToolCall {
	if call == nil {
		return nil
	}
	args := call.Args
	if args == nil {
		args = map[string]any{}
	}
	return &ToolCall{
		ID:   call.ID,
		Name: call.Name,
		Args: args,
	}
}

// BuildGenerateContentConfig assembles a Gemini GenerateContentConfig from a request.
func BuildGenerateContentConfig(req *GenerateRequest) *genai.GenerateContentConfig {
	if req == nil {
		return &genai.GenerateContentConfig{}
	}

	cfg := &genai.GenerateContentConfig{}
	if req.SystemInstruction != "" {
		cfg.SystemInstruction = genai.NewContentFromText(req.SystemInstruction, genai.RoleUser)
	}
	if req.Temperature != nil {
		temp := float32(*req.Temperature)
		cfg.Temperature = &temp
	}
	if req.MaxOutputTokens != nil {
		cfg.MaxOutputTokens = *req.MaxOutputTokens
	}
	if len(req.StopSequences) > 0 {
		cfg.StopSequences = append([]string(nil), req.StopSequences...)
	}
	if tools := ToolDeclarationsToGenai(req.Tools); len(tools) > 0 {
		cfg.Tools = tools
	}
	if req.IncludeThoughts || (req.Reasoning != nil && req.Reasoning.Enabled) || req.SuppressThinking {
		tc := &genai.ThinkingConfig{}
		if req.IncludeThoughts && !req.SuppressThinking {
			tc.IncludeThoughts = true
		}
		applyReasoningToThinkingConfig(tc, req.Reasoning, req.Model)
		applyThinkingBudgetToThinkingConfig(tc, req)
		cfg.ThinkingConfig = tc
	}
	return cfg
}

// applyThinkingBudgetToThinkingConfig overlays an explicit token budget onto
// Gemini's ThinkingConfig, after applyReasoningToThinkingConfig has set the
// effort-derived default.
//
// Gemini 2.5 takes a raw token count, so a configured budget maps straight
// onto it — the native enforcement AD-077 deliberately declined to guess from
// an effort string, but which a user-supplied number states outright. Gemini 3
// has no numeric budget (it exposes ThinkingLevel instead), so a budget is
// left to the level path there rather than sent as a value the API rejects.
func applyThinkingBudgetToThinkingConfig(tc *genai.ThinkingConfig, req *GenerateRequest) {
	if req.SuppressThinking {
		off := int32(0)
		tc.ThinkingBudget = &off
		tc.ThinkingLevel = ""
		return
	}
	if req.ThinkingBudgetTokens > 0 && !isGemini3Model(req.Model) {
		budget := int32(min(req.ThinkingBudgetTokens, maxThinkingBudgetTokens))
		tc.ThinkingBudget = &budget
	}
}

// applyReasoningToThinkingConfig translates a resolved ReasoningRequest into
// Gemini's ThinkingConfig fields. Empty effort means adaptive/dynamic
// (ThinkingBudget=-1, per config.ResolveReasoningRequest's Gemini-family
// default); "none"/"off" disables thinking outright (ThinkingBudget=0, works
// on both Gemini 3 and 2.5); any other level maps to ThinkingLevel, but only
// for Gemini 3 models — 2.5's ThinkingBudget is a raw, model-specific token
// count that cannot be safely derived from a generic effort string, so a
// pinned level falls back to dynamic on 2.5 rather than guessing (AD-077;
// see the plan's "out of scope" note on Gemini 2.5 fixed-level pinning).
func applyReasoningToThinkingConfig(tc *genai.ThinkingConfig, reasoning *ReasoningRequest, model string) {
	if reasoning == nil || !reasoning.Enabled {
		return
	}
	switch strings.ToLower(strings.TrimSpace(reasoning.Effort)) {
	case "":
		budget := int32(-1)
		tc.ThinkingBudget = &budget
	case "none", "off":
		budget := int32(0)
		tc.ThinkingBudget = &budget
	case "minimal", "low", "medium", "high":
		if level, ok := geminiThinkingLevel(reasoning.Effort); ok && isGemini3Model(model) {
			tc.ThinkingLevel = level
			return
		}
		budget := int32(-1)
		tc.ThinkingBudget = &budget
	}
}

// isGemini3Model reports whether model belongs to the Gemini 3 family, the
// only one whose SDK/API supports ThinkingConfig.ThinkingLevel.
func isGemini3Model(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndex(m, "/"); i >= 0 {
		m = m[i+1:]
	}
	return strings.Contains(m, "gemini-3")
}

// geminiThinkingLevel maps a Sagittarius effort string to the genai
// ThinkingLevel enum.
func geminiThinkingLevel(effort string) (genai.ThinkingLevel, bool) {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "minimal":
		return genai.ThinkingLevelMinimal, true
	case "low":
		return genai.ThinkingLevelLow, true
	case "medium":
		return genai.ThinkingLevelMedium, true
	case "high":
		return genai.ThinkingLevelHigh, true
	default:
		return "", false
	}
}

var emptyObjectSchema = map[string]any{
	"type":       "object",
	"properties": map[string]any{},
}

// ToolDeclarationsToOpenAI converts provider tool declarations to OpenAI tools.
func ToolDeclarationsToOpenAI(tools []ToolDeclaration) []openAITool {
	if len(tools) == 0 {
		return nil
	}
	out := make([]openAITool, 0, len(tools))
	for _, tool := range tools {
		params := tool.Parameters
		if params == nil {
			params = emptyObjectSchema
		}
		out = append(out, openAITool{
			Type: "function",
			Function: openAIToolSchema{
				Name:        tool.Name,
				Description: tool.Description,
				Parameters:  params,
			},
		})
	}
	return out
}

// MessagesToOpenAIMessages converts provider messages to OpenAI chat messages.
func MessagesToOpenAIMessages(messages []Message, modelID string) []OpenAIMessage {
	out := make([]OpenAIMessage, 0, len(messages))
	isMistral := IsMistralFamilyModel(modelID)

	legacyCounter := 0
	legacyIDs := make(map[string][]string)

	for _, msg := range messages {
		mapped := messageToOpenAIMessages(msg, &legacyCounter, legacyIDs)
		for _, m := range mapped {
			if isMistral &&
				m.Role == OpenAIRoleUser &&
				len(out) > 0 &&
				out[len(out)-1].Role == OpenAIRoleTool {
				bridge := mistralToolUserBridgeContent
				out = append(out, OpenAIMessage{Role: OpenAIRoleAssistant, Content: &bridge})
			}
			out = append(out, m)
		}
	}

	// Enforce tool-call/result integrity for every provider before applying the
	// Mistral-specific role-bridging patches.
	repaired := repairToolCallIntegrity(out)
	return patchToolUserTransitionForMistral(repaired, modelID)
}

func messageToOpenAIMessages(msg Message, legacyCounter *int, legacyIDs map[string][]string) []OpenAIMessage {
	if len(msg.Parts) == 0 {
		return nil
	}

	var textParts []string
	var imageParts []openAIContentPart
	var toolCalls []openAIToolCall
	var out []OpenAIMessage

	for _, part := range msg.Parts {
		switch {
		case part.InlineData != nil && len(part.InlineData.Data) > 0:
			imageParts = append(imageParts, openAIContentPart{
				Type:     "image_url",
				ImageURL: &openAIImageURL{URL: dataURL(part.InlineData.MIMEType, part.InlineData.Data)},
			})
		case part.FunctionResponse != nil:
			rawID := part.FunctionResponse.CallID
			if rawID == "" {
				if q := legacyIDs[part.FunctionResponse.Name]; len(q) > 0 {
					rawID = q[0]
					legacyIDs[part.FunctionResponse.Name] = q[1:]
				} else {
					rawID = "call_" + part.FunctionResponse.Name
				}
			}
			content, _ := json.Marshal(part.FunctionResponse.Response)
			s := string(content)
			out = append(out, OpenAIMessage{
				Role:       OpenAIRoleTool,
				ToolCallID: rawID,
				Content:    &s,
			})
		case part.FunctionCall != nil:
			rawID := part.FunctionCall.ID
			if rawID == "" {
				rawID = "call_" + part.FunctionCall.Name + "_" + strconv.Itoa(*legacyCounter)
				*legacyCounter++
			}
			// Always register the id so that responses loaded without a CallID
			// (e.g. old session JSONL saved before the CallID fix) can fall back
			// to the correct id rather than producing a bogus "call_<name>" string.
			legacyIDs[part.FunctionCall.Name] = append(legacyIDs[part.FunctionCall.Name], rawID)
			toolCalls = append(toolCalls, openAIToolCall{
				ID:   rawID,
				Type: "function",
				Function: openAIFunctionCall{
					Name:      part.FunctionCall.Name,
					Arguments: marshalToolCallArgs(part.FunctionCall.Args),
				},
			})
		case part.Text != "":
			textParts = append(textParts, part.Text)
		}
	}

	if len(toolCalls) > 0 {
		var content *string
		if joined := strings.Join(textParts, ""); joined != "" {
			content = &joined
		}
		out = append(out, OpenAIMessage{
			Role:      OpenAIRoleAssistant,
			Content:   content,
			ToolCalls: toolCalls,
		})
		return out
	}

	if len(textParts) > 0 || len(imageParts) > 0 {
		joined := strings.Join(textParts, "")
		role := OpenAIRoleUser
		if msg.Role == RoleModel {
			role = OpenAIRoleAssistant
		}
		if len(imageParts) == 0 {
			out = append(out, OpenAIMessage{Role: role, Content: &joined})
			return out
		}
		parts := make([]openAIContentPart, 0, len(imageParts)+1)
		if joined != "" {
			parts = append(parts, openAIContentPart{Type: "text", Text: joined})
		}
		parts = append(parts, imageParts...)
		out = append(out, OpenAIMessage{Role: role, Parts: parts})
	}
	return out
}

// BuildOpenAIChatRequest assembles an OpenAI chat completions request body.
// defaultTemperature supplies the generator's effective temperature when the
// request does not carry its own; either may be nil to send none.
func BuildOpenAIChatRequest(req *GenerateRequest, model string, parseMode config.ToolCallParsingMode, defaultTemperature *float64) openAIChatRequest {
	_ = parseMode
	body := openAIChatRequest{
		Model:         model,
		Messages:      MessagesToOpenAIMessages(req.Messages, model),
		Stream:        true,
		StreamOptions: &streamOptions{IncludeUsage: true},
	}
	if req.SystemInstruction != "" {
		sys := req.SystemInstruction
		body.Messages = append([]OpenAIMessage{{Role: OpenAIRoleSystem, Content: &sys}}, body.Messages...)
	}
	if tools := ToolDeclarationsToOpenAI(req.Tools); len(tools) > 0 {
		body.Tools = tools
	}
	if req.Temperature != nil {
		body.Temperature = req.Temperature
	} else if defaultTemperature != nil {
		body.Temperature = defaultTemperature
	}
	if req.MaxOutputTokens != nil {
		body.MaxTokens = req.MaxOutputTokens
	}
	if len(req.StopSequences) > 0 {
		body.Stop = append([]string(nil), req.StopSequences...)
	}
	if req.Reasoning != nil && req.Reasoning.Enabled {
		body.Reasoning = &openAIReasoning{Effort: req.Reasoning.Effort, Enabled: true}
	}
	applyThinkingBudgetToChatRequest(&body, req)
	return body
}

// applyThinkingBudgetToChatRequest sets the thinking-budget and
// thinking-suppression fields on an openai-chat body.
//
// Suppression wins over a budget: it is only set on a retry after the
// client-side budget already cut a round short, and asking that retry to think
// "a bit less" instead of "not at all" would just spend the budget again. No
// single key suppresses thinking across backends, so all three are sent —
// llama.cpp honors a zero budget, OpenRouter honors reasoning.enabled, and
// Qwen-family templates on vLLM/SGLang honor enable_thinking. Backends ignore
// the keys they do not know.
func applyThinkingBudgetToChatRequest(body *openAIChatRequest, req *GenerateRequest) {
	if req.SuppressThinking {
		zero := 0
		off := false
		body.ReasoningBudgetTokens = &zero
		body.Reasoning = &openAIReasoning{Enabled: false}
		body.ChatTemplateKwargs = &chatTemplateKwargs{EnableThinking: &off}
		return
	}
	if req.ThinkingBudgetTokens > 0 {
		budget := req.ThinkingBudgetTokens
		body.ReasoningBudgetTokens = &budget
		body.ReasoningBudgetMessage = ThinkingBudgetMessage
	}
}
