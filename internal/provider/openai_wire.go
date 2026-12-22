package provider

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
)

// OpenAIRole is the role field on an OpenAI chat message.
type OpenAIRole string

const (
	OpenAIRoleSystem    OpenAIRole = "system"
	OpenAIRoleUser      OpenAIRole = "user"
	OpenAIRoleAssistant OpenAIRole = "assistant"
	OpenAIRoleTool      OpenAIRole = "tool"
)

// OpenAIMessage is one message in an OpenAI chat completions request.
// Content stays a string for text-only turns so existing session wire bodies
// do not change; Parts is emitted as a content array when images are present.
type OpenAIMessage struct {
	Role             OpenAIRole          `json:"role"`
	Content          *string             `json:"content,omitempty"`
	Parts            []openAIContentPart `json:"-"`
	ReasoningContent *string             `json:"reasoning_content,omitempty"`
	ToolCalls        []openAIToolCall    `json:"tool_calls,omitempty"`
	ToolCallID       string              `json:"tool_call_id,omitempty"`
}

type openAIContentPart struct {
	Type     string          `json:"type"`
	Text     string          `json:"text,omitempty"`
	ImageURL *openAIImageURL `json:"image_url,omitempty"`
	File     *openAIFilePart `json:"file,omitempty"`
}

type openAIFilePart struct {
	Filename string `json:"filename,omitempty"`
	FileData string `json:"file_data"`
}

type openAIImageURL struct {
	URL string `json:"url"`
}

type openAIMessageWire struct {
	Role             OpenAIRole       `json:"role"`
	Content          json.RawMessage  `json:"content,omitempty"`
	ReasoningContent *string          `json:"reasoning_content,omitempty"`
	ToolCalls        []openAIToolCall `json:"tool_calls,omitempty"`
	ToolCallID       string           `json:"tool_call_id,omitempty"`
}

// MarshalJSON emits content as a JSON string when Parts is empty and as an
// array of content parts when Parts is populated, preserving ReasoningContent.
func (m OpenAIMessage) MarshalJSON() ([]byte, error) {
	var content json.RawMessage
	switch {
	case len(m.Parts) > 0:
		b, err := json.Marshal(m.Parts)
		if err != nil {
			return nil, err
		}
		content = b
	case m.Content != nil:
		b, err := json.Marshal(*m.Content)
		if err != nil {
			return nil, err
		}
		content = b
	}
	return json.Marshal(openAIMessageWire{
		Role:             m.Role,
		Content:          content,
		ReasoningContent: m.ReasoningContent,
		ToolCalls:        m.ToolCalls,
		ToolCallID:       m.ToolCallID,
	})
}

// UnmarshalJSON decodes OpenAIMessage from either string or array content.
func (m *OpenAIMessage) UnmarshalJSON(data []byte) error {
	var w openAIMessageWire
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	m.Role = w.Role
	m.ReasoningContent = w.ReasoningContent
	m.ToolCalls = w.ToolCalls
	m.ToolCallID = w.ToolCallID
	m.Content = nil
	m.Parts = nil
	if len(w.Content) == 0 || string(w.Content) == "null" {
		return nil
	}
	if w.Content[0] == '"' {
		var s string
		if err := json.Unmarshal(w.Content, &s); err != nil {
			return err
		}
		m.Content = &s
		return nil
	}
	var parts []openAIContentPart
	if err := json.Unmarshal(w.Content, &parts); err != nil {
		return err
	}
	m.Parts = parts
	return nil
}

type openAIToolCall struct {
	ID       string             `json:"id"`
	Type     string             `json:"type"`
	Function openAIFunctionCall `json:"function"`
}

type openAIFunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type openAITool struct {
	Type     string           `json:"type"`
	Function openAIToolSchema `json:"function"`
}

type openAIToolSchema struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters"`
}

type openAIChatRequest struct {
	Model         string          `json:"model"`
	Messages      []OpenAIMessage `json:"messages"`
	Stream        bool            `json:"stream"`
	StreamOptions *streamOptions  `json:"stream_options,omitempty"`
	Tools         []openAITool    `json:"tools,omitempty"`
	Temperature   *float64        `json:"temperature,omitempty"`
	MaxTokens     *int32          `json:"max_tokens,omitempty"`
	Stop          []string        `json:"stop,omitempty"`
	// Reasoning is OpenRouter's unified reasoning request object. Servers that
	// don't recognize it (most openai-chat endpoints) simply ignore an unknown
	// field, so it is safe to send whenever GenerateRequest.Reasoning resolves
	// to non-nil regardless of which openai-chat backend is active.
	Reasoning *openAIReasoning `json:"reasoning,omitempty"`
	// ReasoningBudgetTokens and ReasoningBudgetMessage are llama.cpp's
	// per-request thinking budget. llama-server enforces the budget with a
	// logit sampler that forces the message followed by the thinking close tag
	// once the budget is spent, so generation continues into the answer rather
	// than being truncated. The message is not cosmetic: llama.cpp measured a
	// large quality drop for a bare cut versus one that says why it happened.
	// Other backends ignore both fields.
	ReasoningBudgetTokens  *int   `json:"reasoning_budget_tokens,omitempty"`
	ReasoningBudgetMessage string `json:"reasoning_budget_message,omitempty"`
	// ChatTemplateKwargs passes Jinja arguments to servers that render the
	// chat template per request (vLLM, SGLang, llama-server). Used to carry
	// template-level thinking flags (e.g. preserve_thinking, clear_thinking,
	// enable_thinking) and user overrides.
	ChatTemplateKwargs map[string]any `json:"chat_template_kwargs,omitempty"`
}

// openAIReasoning is OpenRouter's unified reasoning request object: Effort
// pins a level; Enabled alone (Effort == "") asks the provider to reason using
// its own default effort — the adaptive-by-default case.
//
// Enabled has no omitempty because "enabled": false is the payload that turns
// reasoning off; omitting it would silently mean "no opinion" instead.
type openAIReasoning struct {
	Effort    string `json:"effort,omitempty"`
	MaxTokens int    `json:"max_tokens,omitempty"`
	Enabled   bool   `json:"enabled"`
}

type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type openAIStreamChunk struct {
	ID      string               `json:"id"`
	Choices []openAIStreamChoice `json:"choices"`
	Usage   *openAIUsage         `json:"usage,omitempty"`
}

type openAIStreamChoice struct {
	Index        int               `json:"index"`
	Delta        openAIStreamDelta `json:"delta"`
	FinishReason *string           `json:"finish_reason"`
}

type openAIStreamDelta struct {
	Content          *string                 `json:"content"`
	ReasoningContent *string                 `json:"reasoning_content"`
	Reasoning        *string                 `json:"reasoning"`
	ToolCalls        []openAIStreamDeltaTool `json:"tool_calls"`
}

type openAIStreamDeltaTool struct {
	Index    int                    `json:"index"`
	ID       string                 `json:"id,omitempty"`
	Type     string                 `json:"type,omitempty"`
	Function *openAIStreamDeltaFunc `json:"function,omitempty"`
}

type openAIStreamDeltaFunc struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

type openAIPromptTokensDetails struct {
	CachedTokens int `json:"cached_tokens"`
}

type openAICompletionTokensDetails struct {
	ReasoningTokens int `json:"reasoning_tokens"`
}

type openAIUsage struct {
	PromptTokens            int                            `json:"prompt_tokens"`
	CompletionTokens        int                            `json:"completion_tokens"`
	TotalTokens             int                            `json:"total_tokens"`
	PromptTokensDetails     *openAIPromptTokensDetails     `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails *openAICompletionTokensDetails `json:"completion_tokens_details,omitempty"`
	Cost                    *float64                       `json:"cost,omitempty"` // OpenRouter: actual USD cost for this request
}

type openAINonStreamResponse struct {
	ID      string                  `json:"id"`
	Choices []openAINonStreamChoice `json:"choices"`
}

type openAINonStreamChoice struct {
	Message      openAINonStreamMessage `json:"message"`
	FinishReason string                 `json:"finish_reason"`
}

type openAINonStreamMessage struct {
	Role      string           `json:"role"`
	Content   *string          `json:"content"`
	ToolCalls []openAIToolCall `json:"tool_calls"`
}

type openAIModelsResponse struct {
	Data []openAIModelEntry `json:"data"`
}

type openAIModelEntry struct {
	ID string `json:"id"`
	// ContextLength is OpenRouter's per-model window; ContextWindow is Groq's;
	// MaxContextLength is Mistral's; MaxModelLen is vLLM/OpenAI-compat's.
	ContextLength    int                `json:"context_length"`
	ContextWindow    int                `json:"context_window"`
	MaxContextLength int                `json:"max_context_length"`
	MaxModelLen      int                `json:"max_model_len"`
	TopProvider      *openAITopProvider `json:"top_provider,omitempty"`
	// Reasoning is OpenRouter's per-model reasoning capability object. Other
	// OpenAI-compat servers omit this field entirely, which unmarshals as nil.
	Reasoning *openAIModelReasoning `json:"reasoning,omitempty"`
}

// openAITopProvider mirrors OpenRouter's `top_provider` object, which reports
// the routed backend's effective context length and completion cap when smaller
// than the model family's theoretical maximum.
type openAITopProvider struct {
	ContextLength       int `json:"context_length"`
	MaxCompletionTokens int `json:"max_completion_tokens"`
}

// openAIModelReasoning mirrors OpenRouter's GET /v1/models `reasoning` object.
type openAIModelReasoning struct {
	SupportedEfforts  []string `json:"supported_efforts,omitempty"`
	DefaultEffort     string   `json:"default_effort,omitempty"`
	DefaultEnabled    bool     `json:"default_enabled,omitempty"`
	Mandatory         bool     `json:"mandatory,omitempty"`
	SupportsMaxTokens bool     `json:"supports_max_tokens,omitempty"`
}

const (
	mistralToolUserBridgeContent = "."
	orphanedToolResponseContent  = `{"error":"Tool call interrupted — no response recorded."}`
)

var (
	mistralFamilyRE   = regexp.MustCompile(`(?i)(mistral|devstral|mixtral|codestral|magistral|ministral)`)
	wrappedToolCallRE = regexp.MustCompile(`(?s)<tool_call>\s*(.*?)\s*</tool_call>`)
	innerFunctionRE   = regexp.MustCompile(`(?s)<function=(\w+)>(.*?)</function>`)
	bareFunctionRE    = regexp.MustCompile(`(?s)<function=(\w+)>(.*?)</function>`)
	parameterRE       = regexp.MustCompile(`(?s)<parameter=(\w+)>(.*?)</parameter>`)
)

// IsMistralFamilyModel reports whether modelID belongs to the Mistral model family.
func IsMistralFamilyModel(modelID string) bool {
	return mistralFamilyRE.MatchString(modelID)
}

// BuildNonStreamRetryBody strips stream_options and forces stream=false for retry.
func BuildNonStreamRetryBody(original map[string]any) map[string]any {
	out := make(map[string]any, len(original))
	for k, v := range original {
		if k == "stream_options" {
			continue
		}
		out[k] = v
	}
	out["stream"] = false
	return out
}

// ParseXMLToolCalls extracts Qwen-style XML tool calls from assistant content.
func ParseXMLToolCalls(content string, mode config.ToolCallParsingMode) []openAIToolCall {
	effective := mode
	if effective == "" {
		effective = config.ToolCallParsingLenient
	}

	var calls []openAIToolCall
	switch effective {
	case config.ToolCallParsingLoose:
		calls = matchAllFunctionBlocks(content)
	default:
		wrapped := matchWrappedToolCalls(content)
		if effective == config.ToolCallParsingStrict || !hasOrphanedToolCallCloser(content) {
			calls = wrapped
		} else {
			bare := matchBareFunctionBlocksOutsideWrappers(content)
			calls = append(wrapped, bare...)
			for i := range calls {
				calls[i].ID = fmt.Sprintf("call_xml_%d", i)
			}
		}
	}
	return calls
}

func matchWrappedToolCalls(content string) []openAIToolCall {
	var calls []openAIToolCall
	for _, wrapper := range wrappedToolCallRE.FindAllStringSubmatch(content, -1) {
		body := wrapper[1]
		for _, fn := range innerFunctionRE.FindAllStringSubmatch(body, -1) {
			calls = append(calls, functionMatchToToolCall(fn[1], fn[2], len(calls)))
		}
	}
	return calls
}

func matchAllFunctionBlocks(content string) []openAIToolCall {
	var calls []openAIToolCall
	for _, fn := range bareFunctionRE.FindAllStringSubmatch(content, -1) {
		calls = append(calls, functionMatchToToolCall(fn[1], fn[2], len(calls)))
	}
	return calls
}

func matchBareFunctionBlocksOutsideWrappers(content string) []openAIToolCall {
	stripped := wrappedToolCallRE.ReplaceAllStringFunc(content, func(m string) string {
		return strings.Repeat(" ", len(m))
	})
	return matchAllFunctionBlocks(stripped)
}

func hasOrphanedToolCallCloser(content string) bool {
	openers := strings.Count(content, "<tool_call>")
	closers := strings.Count(content, "</tool_call>")
	return closers > openers
}

func functionMatchToToolCall(funcName, paramsBody string, idIndex int) openAIToolCall {
	args := map[string]string{}
	for _, m := range parameterRE.FindAllStringSubmatch(paramsBody, -1) {
		args[m[1]] = strings.TrimSpace(m[2])
	}
	argJSON, _ := json.Marshal(args)
	return openAIToolCall{
		ID:   fmt.Sprintf("call_xml_%d", idIndex),
		Type: "function",
		Function: openAIFunctionCall{
			Name:      funcName,
			Arguments: string(argJSON),
		},
	}
}

// InternalCallIDArg is the scheduler's private key on a tool-call args map.
// Tools read it to learn their own call id. It is not a model parameter, so
// every wire conversion drops it. Leaving it in replayed history teaches the
// model to emit the key on later calls.
const InternalCallIDArg = "_call_id"

// withoutInternalCallID returns args without InternalCallIDArg. The input map
// is left unchanged so history keeps the key for in-process tools.
func withoutInternalCallID(args map[string]any) map[string]any {
	if _, ok := args[InternalCallIDArg]; !ok {
		return args
	}
	out := maps.Clone(args)
	delete(out, InternalCallIDArg)
	return out
}

// emptyToolCallArguments is the wire value for a tool call carrying no
// arguments. Gemini-native history stores a no-argument call with a nil Args
// map, and json.Marshal of a nil map is the literal "null", which strict
// endpoints reject ("Assistant tool call function.arguments must be a JSON
// object") — poisoning every later request that replays that turn, including
// the summarizer's.
const emptyToolCallArguments = "{}"

// marshalToolCallArgs serializes tool-call arguments for the OpenAI and
// Anthropic wire formats. A nil, empty, or unserializable map yields an empty
// JSON object so the request stays well formed; a marshal failure is logged
// rather than discarded.
func marshalToolCallArgs(args map[string]any) string {
	args = withoutInternalCallID(args)
	if len(args) == 0 {
		return emptyToolCallArguments
	}
	b, err := json.Marshal(args)
	if err != nil {
		slog.Warn("provider: tool call arguments not serializable; sending empty object", "error", err)
		return emptyToolCallArguments
	}
	return string(b)
}

func patchToolUserTransitionForMistral(messages []OpenAIMessage, modelID string) []OpenAIMessage {
	if !IsMistralFamilyModel(modelID) {
		return messages
	}
	out := make([]OpenAIMessage, 0, len(messages)+1)
	for i, current := range messages {
		out = append(out, current)
		if i+1 < len(messages) &&
			current.Role == OpenAIRoleTool &&
			messages[i+1].Role == OpenAIRoleUser {
			bridge := mistralToolUserBridgeContent
			out = append(out, OpenAIMessage{Role: OpenAIRoleAssistant, Content: &bridge})
		}
	}
	return out
}

// repairToolCallIntegrity enforces the tool-call/result invariants that every
// OpenAI-compatible chat provider requires (OpenAI, OpenRouter, Mistral, local
// vLLM, …): each tool message must immediately follow an assistant message whose
// tool_calls contain its id, every assistant tool_call must be answered exactly
// once, and no tool result may be orphaned. Violations produce hard 400s such as
// Mistral's "Unexpected tool call id <id> in tool results"
// (invalid_request_message_order) when a turn is cancelled mid-flight or a long
// session leaves a dangling pair.
//
// The block of tool results following an assistant turn is paired positionally
// with that assistant's tool_calls. Our scheduler executes calls in order and
// appends responses in the same order, so positional pairing matches by
// construction and recovers the original content even when ids drifted; the
// result's id is forced to its paired call's id. Missing answers are synthesized,
// extra results are dropped, and any tool message with no preceding assistant
// tool_calls is removed.
func repairToolCallIntegrity(messages []OpenAIMessage) []OpenAIMessage {
	out := make([]OpenAIMessage, 0, len(messages))
	for i := 0; i < len(messages); i++ {
		current := messages[i]

		if current.Role == OpenAIRoleTool {
			// Orphan tool result: no preceding assistant tool_calls owns it.
			continue
		}

		if current.Role != OpenAIRoleAssistant || len(current.ToolCalls) == 0 {
			out = append(out, current)
			continue
		}

		out = append(out, current)

		// Gather the contiguous run of tool results that answer this turn.
		results := make([]OpenAIMessage, 0, len(current.ToolCalls))
		j := i + 1
		for j < len(messages) && messages[j].Role == OpenAIRoleTool {
			results = append(results, messages[j])
			j++
		}
		i = j - 1

		for idx, tc := range current.ToolCalls {
			if idx < len(results) {
				paired := results[idx]
				paired.ToolCallID = tc.ID
				out = append(out, paired)
				continue
			}
			content := orphanedToolResponseContent
			out = append(out, OpenAIMessage{
				Role:       OpenAIRoleTool,
				ToolCallID: tc.ID,
				Content:    &content,
			})
		}
		// Extra results beyond the number of tool_calls are dropped.
	}
	return out
}

type pendingToolCall struct {
	id        string
	name      string
	arguments strings.Builder
}

type sseStreamState struct {
	pending       map[int]*pendingToolCall
	requireArgs   map[string]bool
	contentBuffer strings.Builder
	lastFinish    string
	lastResponse  string
	lastUsage     *openAIUsage
}

// toolsRequiringArgs indexes the declared tools whose schema lists at least one
// required parameter. A tool call naming one of these but carrying no arguments
// cannot be executed, which is what distinguishes a dropped payload from a
// legitimate no-argument call.
func toolsRequiringArgs(tools []ToolDeclaration) map[string]bool {
	out := make(map[string]bool, len(tools))
	for _, tool := range tools {
		if schemaHasRequiredParams(tool.Parameters) {
			out[tool.Name] = true
		}
	}
	return out
}

// schemaHasRequiredParams reads the "required" list out of a JSON-schema map.
// Built-in tools declare it as []string; MCP tools arrive decoded from JSON as
// []any.
func schemaHasRequiredParams(schema map[string]any) bool {
	switch required := schema["required"].(type) {
	case []string:
		return len(required) > 0
	case []any:
		return len(required) > 0
	default:
		return false
	}
}

func parseSSEStream(
	r io.Reader,
	parseMode config.ToolCallParsingMode,
	requireArgs map[string]bool,
	onChunk func(StreamResponse) bool,
) (needsNonStreamRetry bool, err error) {
	return parseSSEStreamObserved(r, sseParseConfig{parseMode: parseMode, requireArgs: requireArgs}, onChunk)
}

// sseParseConfig carries parseSSEStreamObserved's options. onOutput, when set,
// is called for every chunk that shows the model producing something —
// including tool-call argument deltas, which are buffered and never reach
// onChunk until the stream ends.
type sseParseConfig struct {
	parseMode   config.ToolCallParsingMode
	requireArgs map[string]bool
	onOutput    func()
}

// chatChunkIsOutput reports whether a chat-completions chunk carries model
// output or a terminal frame. A role-only first delta does not count: some
// servers send it before prefill finishes.
func chatChunkIsOutput(chunk *openAIStreamChunk) bool {
	if chunk.Usage != nil {
		return true
	}
	if len(chunk.Choices) == 0 {
		return false
	}
	choice := chunk.Choices[0]
	return choice.FinishReason != nil || len(choice.Delta.ToolCalls) > 0 ||
		deltaReasoning(choice.Delta) != "" || deltaContent(choice.Delta) != ""
}

func parseSSEStreamObserved(
	r io.Reader,
	cfg sseParseConfig,
	onChunk func(StreamResponse) bool,
) (needsNonStreamRetry bool, err error) {
	parseMode, requireArgs := cfg.parseMode, cfg.requireArgs
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	state := &sseStreamState{pending: map[int]*pendingToolCall{}, requireArgs: requireArgs}

	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 || line[0] == ':' {
			continue
		}
		if bytes.Equal(line, sseDataDoneLine) {
			return flushSSEState(state, parseMode, onChunk)
		}
		payload, ok := bytes.CutPrefix(line, sseDataSpacePrefix)
		if !ok {
			continue
		}
		var chunk openAIStreamChunk
		if err := json.Unmarshal(payload, &chunk); err != nil {
			continue
		}
		if cfg.onOutput != nil && chatChunkIsOutput(&chunk) {
			cfg.onOutput()
		}
		// Capture usage from any chunk (OpenRouter sends a usage-only final frame
		// with no choices; we must not skip it).
		if chunk.Usage != nil {
			state.lastUsage = chunk.Usage
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		choice := chunk.Choices[0]
		if chunk.ID != "" {
			state.lastResponse = chunk.ID
		}
		if choice.FinishReason != nil {
			state.lastFinish = *choice.FinishReason
		}

		if len(choice.Delta.ToolCalls) > 0 {
			for _, tc := range choice.Delta.ToolCalls {
				existing, ok := state.pending[tc.Index]
				if !ok {
					existing = &pendingToolCall{id: tc.ID}
					if existing.id == "" {
						existing.id = fmt.Sprintf("call_%d", tc.Index)
					}
					state.pending[tc.Index] = existing
				}
				if tc.ID != "" {
					existing.id = tc.ID
				}
				if tc.Function != nil {
					if tc.Function.Name != "" {
						existing.name = tc.Function.Name
					}
					if tc.Function.Arguments != "" {
						existing.arguments.WriteString(tc.Function.Arguments)
					}
				}
			}
			continue
		}

		if reasoning := deltaReasoning(choice.Delta); reasoning != "" {
			if !onChunk(StreamResponse{ReasoningDelta: reasoning}) {
				return false, nil
			}
		}

		deltaText := deltaContent(choice.Delta)
		if deltaText != "" {
			state.contentBuffer.WriteString(deltaText)
			if !onChunk(StreamResponse{TextDelta: deltaText}) {
				return false, nil
			}
		}
	}

	if err := scanner.Err(); err != nil {
		return false, err
	}
	return flushSSEState(state, parseMode, onChunk)
}

func flushSSEState(
	state *sseStreamState,
	parseMode config.ToolCallParsingMode,
	onChunk func(StreamResponse) bool,
) (needsNonStreamRetry bool, err error) {
	if len(state.pending) > 0 {
		calls := pendingToToolCalls(state.pending)
		if anyToolCallMissingArgs(calls, state.requireArgs) {
			// The engine named a tool but delivered none of its arguments.
			// Some engines pass the model's raw tool-call markup through as
			// content instead, so try that before paying for a regeneration.
			xmlCalls := openAIToolCallsToDomain(ParseXMLToolCalls(state.contentBuffer.String(), parseMode))
			if !salvageMissingToolArgs(calls, xmlCalls, state.requireArgs) {
				return true, nil
			}
		}
		if !onChunk(StreamResponse{ToolCalls: calls}) {
			return false, nil
		}
	} else if state.lastFinish == "tool_calls" {
		xmlCalls := openAIToolCallsToDomain(ParseXMLToolCalls(state.contentBuffer.String(), parseMode))
		if len(xmlCalls) > 0 {
			if !onChunk(StreamResponse{ToolCalls: xmlCalls}) {
				return false, nil
			}
		} else {
			needsNonStreamRetry = true
		}
	}
	if needsNonStreamRetry {
		return true, nil
	}
	// A reply the server cut short (output limit, content filter) still closes
	// the stream cleanly, so surface why before Done.
	if openAIFinishIsAbnormal(state.lastFinish) {
		if !onChunk(StreamResponse{FinishReason: state.lastFinish}) {
			return false, nil
		}
	}
	// Emit provider-reported usage (and optional OpenRouter cost) before Done.
	if state.lastUsage != nil {
		u := &Usage{
			InputTokens:  state.lastUsage.PromptTokens,
			OutputTokens: state.lastUsage.CompletionTokens,
		}
		if state.lastUsage.PromptTokensDetails != nil {
			u.CachedTokens = state.lastUsage.PromptTokensDetails.CachedTokens
			u.CachedReported = true
		}
		if state.lastUsage.CompletionTokensDetails != nil {
			u.ReasoningTokens = state.lastUsage.CompletionTokensDetails.ReasoningTokens
		}
		if state.lastUsage.Cost != nil {
			u.CostUSD = *state.lastUsage.Cost
			u.CostKnown = true
		}
		if !onChunk(StreamResponse{Usage: u}) {
			return false, nil
		}
	}
	if !onChunk(StreamResponse{Done: true}) {
		return false, nil
	}
	return false, nil
}

func deltaContent(delta openAIStreamDelta) string {
	if delta.Content != nil {
		return *delta.Content
	}
	return ""
}

// deltaReasoning extracts incremental reasoning ("thinking") text from a stream
// delta. Providers use either reasoning_content (DeepSeek-style) or reasoning
// (OpenRouter); both are surfaced separately from the answer content.
func deltaReasoning(delta openAIStreamDelta) string {
	if delta.ReasoningContent != nil {
		return *delta.ReasoningContent
	}
	if delta.Reasoning != nil {
		return *delta.Reasoning
	}
	return ""
}

func pendingToToolCalls(pending map[int]*pendingToolCall) []ToolCall {
	indices := slices.Sorted(maps.Keys(pending))
	out := make([]ToolCall, 0, len(indices))
	for _, idx := range indices {
		tc := pending[idx]
		out = append(out, openAIToolCallToDomain(openAIToolCall{
			ID:   tc.id,
			Type: "function",
			Function: openAIFunctionCall{
				Name:      tc.name,
				Arguments: tc.arguments.String(),
			},
		}))
	}
	return out
}

// anyToolCallMissingArgs reports whether any call names a tool that requires
// parameters yet arrived with none. Incremental tool-call parsers can emit the
// function name and drop every argument -- vLLM's qwen3_coder parser does this
// when a parameter value is large and multi-line, which is exactly the shape of
// a whole-file write_file content. The result is indistinguishable from a model
// that sent "{}", so both are treated as a truncated stream and recovered.
//
// Calls whose arguments failed to decode are excluded: UnmarshalToolArguments
// tags those with a parse error, and that diagnostic is more useful to the model
// than a regeneration.
func anyToolCallMissingArgs(calls []ToolCall, requireArgs map[string]bool) bool {
	for _, call := range calls {
		if len(call.Args) == 0 && requireArgs[call.Name] {
			return true
		}
	}
	return false
}

// salvageMissingToolArgs fills the arguments of name-only calls, in place, from
// same-named calls parsed out of the streamed content, and reports whether every
// one of them was filled. A false result means the caller must fall back to the
// non-streaming retry.
//
// The salvage is per-call rather than a wholesale swap of the streamed slice for
// the parsed one. A turn can carry several tool calls, and only one of them need
// be truncated: replacing the whole slice would discard the calls that arrived
// intact, and would promote any markup the model merely quoted or discussed in
// prose into a call of its own. Matching is by function name, each parsed call is
// consumed at most once so N truncated calls to the same tool draw N distinct
// salvages, and the server-assigned call ID is kept (only Args are filled) so the
// AD-052 tool-call/result pairing still sees the ids the wire history carries.
func salvageMissingToolArgs(calls, parsed []ToolCall, requireArgs map[string]bool) bool {
	used := make([]bool, len(parsed))
	for i := range calls {
		if len(calls[i].Args) > 0 || !requireArgs[calls[i].Name] {
			continue
		}
		filled := false
		for j := range parsed {
			if used[j] || parsed[j].Name != calls[i].Name || len(parsed[j].Args) == 0 {
				continue
			}
			used[j] = true
			calls[i].Args = parsed[j].Args
			filled = true
			break
		}
		if !filled {
			return false
		}
	}
	return true
}

func openAIToolCallToDomain(tc openAIToolCall) ToolCall {
	return ToolCall{
		ID:   tc.ID,
		Name: tc.Function.Name,
		Args: UnmarshalToolArguments(tc.Function.Arguments),
	}
}

func openAIToolCallsToDomain(calls []openAIToolCall) []ToolCall {
	out := make([]ToolCall, 0, len(calls))
	for _, call := range calls {
		out = append(out, openAIToolCallToDomain(call))
	}
	return out
}

func decodeNonStreamResponse(body []byte, parseMode config.ToolCallParsingMode) ([]StreamResponse, error) {
	var resp openAINonStreamResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, err
	}
	if len(resp.Choices) == 0 {
		return []StreamResponse{{Done: true}}, nil
	}
	choice := resp.Choices[0]
	var chunks []StreamResponse
	if choice.Message.Content != nil && *choice.Message.Content != "" {
		chunks = append(chunks, StreamResponse{TextDelta: *choice.Message.Content})
	}
	if len(choice.Message.ToolCalls) > 0 {
		chunks = append(chunks, StreamResponse{ToolCalls: openAIToolCallsToDomain(choice.Message.ToolCalls)})
	} else if choice.FinishReason == "tool_calls" && choice.Message.Content != nil {
		xmlCalls := openAIToolCallsToDomain(ParseXMLToolCalls(*choice.Message.Content, parseMode))
		if len(xmlCalls) > 0 {
			chunks = append(chunks, StreamResponse{ToolCalls: xmlCalls})
		}
	}
	chunks = append(chunks, StreamResponse{Done: true})
	return chunks, nil
}

func encodeChatRequestBody(req openAIChatRequest) ([]byte, error) {
	return json.Marshal(req)
}

func decodeChatRequestBody(data []byte) (map[string]any, error) {
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func cloneRequestBodyForRetry(streamBody []byte) ([]byte, error) {
	raw, err := decodeChatRequestBody(streamBody)
	if err != nil {
		return nil, err
	}
	retry := BuildNonStreamRetryBody(raw)
	return json.Marshal(retry)
}

func isSSEContentType(contentType string) bool {
	ct := strings.ToLower(strings.TrimSpace(contentType))
	return strings.HasPrefix(ct, "text/event-stream") ||
		strings.HasPrefix(ct, "application/json") ||
		ct == ""
}

func readBodyPreview(r io.Reader, limit int) string {
	buf, err := io.ReadAll(io.LimitReader(r, int64(limit)))
	if err != nil {
		return "<unreadable>"
	}
	s := string(buf)
	if len(s) >= limit {
		return s[:limit] + "…"
	}
	return s
}

func stripBOM(b []byte) []byte {
	return bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF})
}
