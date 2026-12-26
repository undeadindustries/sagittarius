package provider

import (
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
)

// Role identifies who produced a message in a conversation turn.
type Role string

const (
	RoleUser  Role = "user"
	RoleModel Role = "model"
)

// Part is a single content fragment within a Message.
type Part struct {
	Text string
	// Reasoning carries model thinking/reasoning text for this assistant turn
	// (populated on the openai-chat path so it can be replayed as
	// reasoning_content when ReasoningHistory resolves to keep).
	Reasoning        string
	FunctionCall     *ToolCall
	FunctionResponse *FunctionResponse
	// InlineData carries an in-memory binary attachment (png, jpeg, webp, gif)
	// on a user turn.
	InlineData *InlineData
	// ThoughtSignature carries provider-opaque reasoning metadata that must
	// round-trip unchanged on model turns: Gemini thoughtSignature bytes and
	// Anthropic thinking block signature strings.
	ThoughtSignature []byte
	// RedactedThinking carries the opaque data payload of an Anthropic
	// redacted_thinking block so it round-trips unmodified in tool loops.
	RedactedThinking string
}

// InlineData is raw binary payload paired with its validated MIME type and
// optional decoded pixel dimensions for images.
type InlineData struct {
	MIMEType string
	Data     []byte
	Width    int
	Height   int
}

// FunctionResponse carries the result of a tool invocation back to the model.
type FunctionResponse struct {
	Name     string
	CallID   string
	Response map[string]any
	Images   []InlineData
	Duration time.Duration
}

// Message is one turn in a multi-turn conversation.
// Provider, Model, and Wire record provenance on RoleModel turns so switching
// providers or resuming a session never leaks foreign signatures or reasoning
// to an incompatible endpoint.
type Message struct {
	Role     Role
	Origin   string
	Parts    []Part
	Provider string
	Model    string
	Wire     config.WireFormat
}

// ToolCall is a model-initiated function invocation.
type ToolCall struct {
	ID   string
	Name string
	Args map[string]any
}

// ToolDeclaration describes a callable function exposed to the model.
type ToolDeclaration struct {
	Name        string
	Description string
	Parameters  map[string]any
}

// GenerateRequest is the provider-neutral input for content generation.
type GenerateRequest struct {
	Model             string
	SystemInstruction string
	Messages          []Message
	Tools             []ToolDeclaration
	Temperature       *float64
	MaxOutputTokens   *int32
	StopSequences     []string
	// IncludeThoughts requests that the provider stream readable thought text
	// alongside the answer. For the Gemini native adapter this sets
	// ThinkingConfig.IncludeThoughts; for OpenAI-family adapters the field is
	// ignored (they expose reasoning through their own wire fields).
	IncludeThoughts bool
	// Reasoning carries the resolved reasoning ask for this round (see
	// config.ResolveReasoningRequest), or nil when nothing should be sent
	// (current default behavior). Each adapter interprets it in terms of its
	// own wire mechanism: Gemini maps it to ThinkingConfig.ThinkingBudget/
	// ThinkingLevel, OpenAI Responses maps it to reasoning.effort, and
	// openai-chat maps it to a unified reasoning:{enabled,effort} object.
	Reasoning *ReasoningRequest
	// ThinkingBudgetTokens caps the tokens the model may spend reasoning in
	// this round. Zero means unset. Adapters advertise it to servers that
	// enforce a budget natively (llama.cpp reasoning_budget_tokens, Gemini
	// ThinkingBudget); servers that do not recognize it ignore the field.
	ThinkingBudgetTokens int
	// SuppressThinking asks the provider to skip reasoning entirely for this
	// round. It is set only when a previous round was cut short by the
	// client-side thinking budget, so the retry must answer rather than think
	// again. Adapters send every suppression key they know, because no single
	// key works across llama.cpp, OpenRouter and Qwen-on-vLLM.
	SuppressThinking bool
	// KeepReasoningHistory instructs the openai-chat wire mapper to replay
	// Part.Reasoning as reasoning_content on assistant messages.
	KeepReasoningHistory bool
	// ChatTemplateKwargs carries resolved per-model or auto-detected
	// chat_template_kwargs for servers that render a Jinja chat template
	// (vLLM, SGLang, llama-server).
	ChatTemplateKwargs map[string]any
	// Optional per-request Anthropic model capabilities (resolved per round
	// by Runner for req.Model so a cached generator never leaks an earlier
	// model's output limit, thinking types, or supported effort levels).
	ModelMaxOutputTokens            int
	ModelThinkingTypes              []string
	ModelSupportedEfforts           []string
	ModelReasoningSupportsMaxTokens bool
	// OneShot marks auxiliary/stateless utility requests (context summarization,
	// auto-title, memory compaction, goal evaluation) that share a cached
	// ContentGenerator instance so stateful adapters never read or mutate the
	// conversation's server-side session chain.
	OneShot bool
}

// ThinkingBudgetMessage is the wrap-up text a server injects at the end of a
// spent thinking budget, immediately before the thinking close tag, so the
// model sees why its reasoning ended rather than finding it cut mid-thought.
//
// It is not cosmetic. llama.cpp measured Qwen3.5 9B HumanEval at 89% when the
// budget ended with a message against 79% for a bare truncation — worse than
// disabling thinking entirely. The trailing newline is deliberate: without it,
// reasoning has been observed to run past the close tag.
const ThinkingBudgetMessage = "\n\n... reasoning budget exceeded. I have enough to answer now.\n"

// maxThinkingBudgetTokens bounds a configured budget before it is narrowed to
// the int32 the Gemini SDK takes, so a nonsensical value cannot wrap negative.
const maxThinkingBudgetTokens = 1 << 30

// ReasoningRequest describes the resolved reasoning ask for one round.
// Effort pins a level (minimal/low/medium/high/xhigh/none); empty means
// "no pinned level". Enabled, when Effort is empty, means "turn reasoning
// on and let the provider apply its own default effort" -- the closest
// thing to adaptive that a fixed-effort-only wire format offers.
type ReasoningRequest struct {
	Effort  string
	Enabled bool
}

// ProducesReasoning reports whether this ask will make the model reason at all,
// and therefore whether asking for readable reasoning text is meaningful. An
// effort of none/off disables thinking, so there would be nothing to stream back
// and requesting a summary alongside it would contradict the same request. A nil
// receiver reports false.
func (r *ReasoningRequest) ProducesReasoning() bool {
	return r != nil && r.Enabled && !effortSuppressesReasoning(r.Effort)
}

// effortSuppressesReasoning reports whether an effort level turns thinking off
// rather than dialing it down.
func effortSuppressesReasoning(effort string) bool {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "none", "off":
		return true
	}
	return false
}

// Usage holds provider-reported token counts and optional cost for one request.
// CostKnown is true only when the provider explicitly reported a cost (currently
// only OpenRouter). A zero-cost value with CostKnown=true means the model was
// free, not that cost was unavailable.
type Usage struct {
	InputTokens     int
	OutputTokens    int
	CachedTokens    int
	CachedReported  bool
	ReasoningTokens int
	// ReasoningSeparate is true when ReasoningTokens are not already included
	// in OutputTokens. Gemini reports candidate and thought counts apart;
	// OpenAI-style APIs fold reasoning into completion tokens, so the flag
	// stays false there and GeneratedTokens does not double-count.
	ReasoningSeparate bool
	CostUSD           float64
	CostKnown         bool
}

// GeneratedTokens returns the tokens produced while the model was decoding
// this response. Gemini's candidate count excludes thinking tokens, so those
// are added only when ReasoningSeparate is set.
func (u Usage) GeneratedTokens() int {
	if u.ReasoningSeparate {
		return u.OutputTokens + u.ReasoningTokens
	}
	return u.OutputTokens
}

// StreamResponse is one chunk emitted from GenerateContentStream.
// Multiple fields may be set in a single chunk (e.g. text and tool calls).
// Usage, when non-nil, carries the provider-reported token counts and optional
// cost. It is set once on the final chunk (alongside or just before Done=true).
type StreamResponse struct {
	TextDelta string
	// ReasoningDelta carries incremental model reasoning ("thinking") text,
	// kept separate from TextDelta so the UI can show it in a dedicated,
	// optional thinking view rather than mixing it into the answer. Populated by:
	//   - Gemini native: Part.Thought text when IncludeThoughts is set
	//   - OpenAI-chat / OpenRouter: reasoning or reasoning_content SSE fields
	//   - OpenAI Responses: response.reasoning_summary_text.delta
	//   - Anthropic native: thinking_delta when display is "summarized"
	ReasoningDelta string
	ToolCalls      []ToolCall
	Usage          *Usage
	Done           bool
	Error          error
	// ModelParts, when non-nil, carries the complete set of model content parts
	// for the turn (including Gemini thoughtSignature metadata). It is set once
	// on the final chunk so the runner can store the model message verbatim
	// rather than reconstructing it from flat text + tool calls. OpenAI-family
	// generators leave this nil and the runner falls back to text/tool-call
	// reconstruction.
	ModelParts []Part
	// FinishReason is set once, near the end of the stream, only when the
	// provider ended the reply abnormally (output limit, a recitation or safety
	// stop, a blocked prompt). It is empty for a normal finish, so a non-empty
	// value always warrants telling the user; see FinishNotice.
	FinishReason string
	// RetryNotice carries a short user-facing status line emitted when a
	// provider adapter retries a dropped or 5xx request before any output
	// reached the stream. The runner surfaces it as StreamInfo and logs it.
	RetryNotice string
}
