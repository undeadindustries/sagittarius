package provider

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
)

// defaultOpenAITimeout is 0, meaning no client-side stream deadline by default:
// long agent turns and slow local/remote models are not cut off mid-stream. The
// session context (SIGINT / Ctrl+C) still cancels in flight. Users who want a
// hard cap can set providers.<id>.timeout (seconds) in settings, which
// resolveTimeout applies. This mirrors the Gemini-native path, which already
// defaults to 0.
const defaultOpenAITimeout = 0

const (
	// defaultConnectTimeout bounds the wait for response headers. Servers
	// send headers before prefill, so this only measures reachability and
	// queueing; a healthy endpoint answers in well under a second.
	defaultConnectTimeout = 30 * time.Second
	// defaultFirstTokenTimeout bounds the wait between headers and the first
	// model output. It is generous because prefill of a 100k-token prompt on
	// local hardware, or a long hidden reasoning phase, takes minutes.
	defaultFirstTokenTimeout = 300 * time.Second
)

// EndpointConfig holds resolved connection parameters for a provider endpoint.
type EndpointConfig struct {
	ProviderID           string
	BaseURL              string
	Model                string
	WireFormat           config.WireFormat
	Timeout              time.Duration
	ConnectTimeout       time.Duration
	FirstTokenTimeout    time.Duration
	Bearer               string
	WorkspaceID          string
	RequiresAPIKey       bool
	ToolCallParsing      config.ToolCallParsingMode
	ReasoningEffort      string
	UseResponseChaining  bool
	Temperature          *float64
	SystemPromptOverride string
	ToolsEnabled         bool
	// Vertex holds the Vertex AI connection settings; nil for every provider
	// except gemini-vertex.
	Vertex *VertexEndpoint
	// Enterprise holds the Gemini Enterprise (:streamAssist) connection
	// settings; nil for every provider except gemini-enterprise.
	Enterprise *GeminiEnterpriseEndpoint
}

// VertexEndpoint is the configured (not yet resolved) Vertex AI connection.
// Empty Project or Location fall back to the environment and the
// service-account key at generator build time.
type VertexEndpoint struct {
	Project         string
	Location        string
	CredentialsFile string
}

// GeminiEnterpriseEndpoint is the configured (not yet resolved) Gemini
// Enterprise Discovery Engine (:streamAssist) connection. Empty fields fall
// back to SAGITTARIUS_GEMINI_ENTERPRISE_* / GOOGLE_CLOUD_PROJECT environment
// variables and Discovery Engine defaults at connection resolution time.
type GeminiEnterpriseEndpoint struct {
	Project         string
	Location        string
	Engine          string
	Assistant       string
	Collection      string
	DataStores      string
	WebGrounding    *bool
	CredentialsFile string
	BaseURL         string
}

// ExtractServerRoot normalizes a provider URL to a server root suitable for
// appending /v1/models, /v1/chat/completions, or /v1/responses. It strips a
// trailing completions/responses path — honoring both the OpenAI /v1/... layout
// and providers that expose the endpoint at a non-/v1 path (e.g. z.ai's
// .../api/coding/paas/v4/chat/completions) — then any trailing /v1 (AD-072).
func ExtractServerRoot(rawURL string) string {
	s := strings.TrimRight(strings.TrimSpace(rawURL), "/")
	// Order matters: "/chat/completions" must be tested before "/completions"
	// because the former also ends with the latter.
	for _, suffix := range []string{"/chat/completions", "/completions", "/responses", "/messages"} {
		if strings.HasSuffix(s, suffix) {
			s = strings.TrimSuffix(s, suffix)
			break
		}
	}
	s = strings.TrimSuffix(s, "/v1")
	return strings.TrimRight(s, "/")
}

// ChatCompletionsURL returns the POST target for OpenAI chat completions. Any
// URL already ending in /chat/completions is honored verbatim (so non-/v1 hosts
// like z.ai are not mangled); otherwise the canonical /v1/chat/completions path
// is appended to the server root.
func ChatCompletionsURL(baseURL string) string {
	s := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if strings.HasSuffix(s, "/chat/completions") ||
		strings.HasSuffix(s, ":streamRawPredict") ||
		strings.HasSuffix(s, ":rawPredict") {
		return s
	}
	return ExtractServerRoot(s) + "/v1/chat/completions"
}

// ResponsesURL returns the POST target for the OpenAI Responses API. Any URL
// already ending in /responses is honored verbatim; otherwise the canonical
// /v1/responses path is appended to the server root.
func ResponsesURL(baseURL string) string {
	s := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if strings.HasSuffix(s, "/responses") {
		return s
	}
	return ExtractServerRoot(s) + "/v1/responses"
}

// MessagesURL returns the POST target for the Anthropic Messages API. Any URL
// already ending in /messages is honored verbatim; otherwise /v1/messages is
// appended to the server root.
func MessagesURL(baseURL string) string {
	s := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if strings.HasSuffix(s, "/messages") ||
		strings.HasSuffix(s, ":streamRawPredict") ||
		strings.HasSuffix(s, ":rawPredict") {
		return s
	}
	return ExtractServerRoot(s) + "/v1/messages"
}

// ResolveEndpointConfig merges registry defaults, custom definitions, and
// per-instance overrides for the active provider in settings.
func ResolveEndpointConfig(settings *config.Settings) (EndpointConfig, error) {
	if settings == nil {
		return EndpointConfig{}, fmt.Errorf("resolve endpoint: settings are required")
	}

	providerID := settings.ActiveProvider()
	if providerID == "" {
		return EndpointConfig{}, fmt.Errorf("resolve endpoint: no active provider configured")
	}

	if def, ok := config.LookupBuiltInProvider(providerID); ok {
		switch def.WireFormat {
		case config.WireFormatGemini:
			return geminiEndpointConfig(settings, providerID, def)
		case config.WireFormatGeminiEnterprise:
			return geminiEnterpriseEndpointConfig(settings, providerID, def)
		default:
			return resolveBuiltInEndpoint(settings, providerID, def)
		}
	}

	if settings.Providers != nil {
		if custom, ok := settings.Providers.Custom[providerID]; ok {
			return resolveCustomEndpoint(settings, providerID, custom)
		}
	}

	// Preset fallback: a legacy openai/openai-responses id (or any preset) with
	// no persisted providers.custom.<id> block still resolves against the preset
	// defaults + typed instance overrides (AD-072).
	if def, ok := config.ProviderDefaults(providerID); ok {
		return resolveBuiltInEndpoint(settings, providerID, def)
	}

	return EndpointConfig{}, fmt.Errorf("resolve endpoint: unknown provider %q", providerID)
}

// ResolveEndpointForProvider resolves the endpoint config for an arbitrary
// provider id, regardless of which provider is currently active. It clones the
// settings with providerID forced active so model discovery and edit previews can
// target any configured provider.
func ResolveEndpointForProvider(settings *config.Settings, providerID string) (EndpointConfig, error) {
	if settings == nil {
		return EndpointConfig{}, fmt.Errorf("resolve endpoint: settings are required")
	}
	providerID = config.NormalizeProviderID(providerID)
	if providerID == "" {
		return EndpointConfig{}, fmt.Errorf("resolve endpoint: provider id is required")
	}
	clone := *settings
	prov := config.ProvidersSettings{}
	if clone.Providers != nil {
		prov = *clone.Providers
	}
	prov.Active = providerID
	clone.Providers = &prov
	return ResolveEndpointConfig(&clone)
}

func resolveBuiltInEndpoint(
	settings *config.Settings,
	providerID string,
	def config.BuiltInProvider,
) (EndpointConfig, error) {
	inst := providerInstance(settings, providerID)
	wireFormat := def.WireFormat
	if inst != nil && inst.WireFormat != "" {
		wireFormat = inst.WireFormat
	}

	baseURL := def.DefaultBaseURL
	if inst != nil && inst.BaseURL != "" {
		baseURL = inst.BaseURL
	}
	if baseURL == "" && wireFormat != config.WireFormatGemini {
		return EndpointConfig{}, fmt.Errorf("resolve endpoint: provider %q has no baseUrl configured", providerID)
	}

	model := def.DefaultModel
	if inst != nil && inst.Model != "" {
		model = inst.Model
	}
	if model == "" {
		model = "local-model"
	}

	normalizedURL := normalizeEndpointURL(baseURL, wireFormat)

	return withStallTimeouts(EndpointConfig{
		ProviderID:           providerID,
		BaseURL:              normalizedURL,
		Model:                model,
		WireFormat:           wireFormat,
		Timeout:              resolveTimeout(inst, defaultOpenAITimeout),
		RequiresAPIKey:       def.RequiresAPIKey,
		ToolCallParsing:      resolveToolCallParsing(inst),
		ReasoningEffort:      resolveReasoningEffort(inst, model),
		UseResponseChaining:  resolveUseResponseChaining(inst),
		Temperature:          config.ResolveEffectiveTemperature(settings, providerID, model),
		SystemPromptOverride: resolveSystemPromptOverride(inst),
		ToolsEnabled:         resolveToolsEnabled(inst),
	}, inst), nil
}

func geminiEndpointConfig(
	settings *config.Settings,
	providerID string,
	def config.BuiltInProvider,
) (EndpointConfig, error) {
	// providers.active may hold an alias ("gemini", "vertex"); the Vertex
	// branch and instance lookup must see the canonical id or an aliased
	// Vertex selection would silently fall back to the API-key backend.
	providerID = config.NormalizeProviderID(providerID)
	inst := providerInstance(settings, providerID)
	wireFormat := def.WireFormat
	if inst != nil && inst.WireFormat != "" {
		wireFormat = inst.WireFormat
	}
	model := def.DefaultModel
	if inst != nil && inst.Model != "" {
		model = inst.Model
	}
	var vertex *VertexEndpoint
	if providerID == string(config.BuiltInGeminiVertex) {
		vertex = &VertexEndpoint{}
		if inst != nil {
			vertex.Project = strings.TrimSpace(inst.Project)
			vertex.Location = strings.TrimSpace(inst.Location)
			vertex.CredentialsFile = strings.TrimSpace(inst.CredentialsFile)
		}
		if inst == nil || inst.WireFormat == "" {
			wireFormat = config.ResolveModelWireFormat(settings, providerID, model)
		}
	}
	return withStallTimeouts(EndpointConfig{
		ProviderID:           providerID,
		Model:                model,
		WireFormat:           wireFormat,
		Timeout:              resolveTimeout(inst, 0),
		RequiresAPIKey:       def.RequiresAPIKey,
		ToolCallParsing:      resolveToolCallParsing(inst),
		ReasoningEffort:      resolveReasoningEffort(inst, model),
		Temperature:          config.ResolveEffectiveTemperature(settings, providerID, model),
		SystemPromptOverride: resolveSystemPromptOverride(inst),
		ToolsEnabled:         resolveToolsEnabled(inst),
		Vertex:               vertex,
	}, inst), nil
}

func geminiEnterpriseEndpointConfig(
	settings *config.Settings,
	providerID string,
	def config.BuiltInProvider,
) (EndpointConfig, error) {
	providerID = config.NormalizeProviderID(providerID)
	inst := providerInstance(settings, providerID)
	wireFormat := def.WireFormat
	if inst != nil && inst.WireFormat != "" {
		wireFormat = inst.WireFormat
	}
	model := def.DefaultModel
	if inst != nil && inst.Model != "" {
		model = inst.Model
	}
	// Gemini Enterprise (:streamAssist) has no native functionDeclarations wire
	// field, so tools default to false unless the user explicitly opts into the
	// <sagittarius_tool_call> ReAct shim via enableTools: true.
	toolsEnabled := false
	if inst != nil && inst.EnableTools != nil {
		toolsEnabled = *inst.EnableTools
	}
	ent := &GeminiEnterpriseEndpoint{}
	if inst != nil {
		ent.Project = strings.TrimSpace(inst.Project)
		ent.Location = strings.TrimSpace(inst.Location)
		ent.Engine = strings.TrimSpace(inst.Engine)
		ent.Assistant = strings.TrimSpace(inst.Assistant)
		ent.Collection = strings.TrimSpace(inst.Collection)
		ent.DataStores = strings.TrimSpace(inst.DataStores)
		ent.WebGrounding = inst.WebGrounding
		ent.CredentialsFile = strings.TrimSpace(inst.CredentialsFile)
		ent.BaseURL = strings.TrimSpace(inst.BaseURL)
	}
	return withStallTimeouts(EndpointConfig{
		ProviderID:           providerID,
		BaseURL:              ent.BaseURL,
		Model:                model,
		WireFormat:           wireFormat,
		Timeout:              resolveTimeout(inst, 0),
		RequiresAPIKey:       def.RequiresAPIKey,
		SystemPromptOverride: resolveSystemPromptOverride(inst),
		ToolsEnabled:         toolsEnabled,
		Enterprise:           ent,
	}, inst), nil
}

func resolveCustomEndpoint(
	settings *config.Settings,
	providerID string,
	custom config.CustomProviderDefinition,
) (EndpointConfig, error) {
	if strings.TrimSpace(custom.BaseURL) == "" {
		return EndpointConfig{}, fmt.Errorf("resolve endpoint: custom provider %q has no baseUrl", providerID)
	}

	inst := providerInstance(settings, providerID)
	wireFormat := config.WireFormatOpenAIChat
	if custom.WireFormat != "" {
		wireFormat = custom.WireFormat
	}
	if inst != nil && inst.WireFormat != "" {
		wireFormat = inst.WireFormat
	}

	baseURL := custom.BaseURL
	if inst != nil && inst.BaseURL != "" {
		baseURL = inst.BaseURL
	}

	model := custom.DefaultModel
	if inst != nil && inst.Model != "" {
		model = inst.Model
	}
	if model == "" {
		model = "local-model"
	}

	workspaceID := strings.TrimSpace(custom.WorkspaceID)
	if inst != nil && strings.TrimSpace(inst.WorkspaceID) != "" {
		workspaceID = strings.TrimSpace(inst.WorkspaceID)
	}

	requiresKey := custom.APIKeyEnvVar != ""
	return withStallTimeouts(EndpointConfig{
		ProviderID:           providerID,
		BaseURL:              normalizeEndpointURL(baseURL, wireFormat),
		Model:                model,
		WireFormat:           wireFormat,
		Timeout:              resolveTimeout(inst, defaultOpenAITimeout),
		WorkspaceID:          workspaceID,
		RequiresAPIKey:       requiresKey,
		ToolCallParsing:      resolveToolCallParsing(inst),
		ReasoningEffort:      resolveReasoningEffort(inst, model),
		UseResponseChaining:  resolveUseResponseChaining(inst),
		Temperature:          config.ResolveEffectiveTemperature(settings, providerID, model),
		SystemPromptOverride: resolveSystemPromptOverride(inst),
		ToolsEnabled:         resolveToolsEnabled(inst),
	}, inst), nil
}

func normalizeEndpointURL(baseURL string, wireFormat config.WireFormat) string {
	switch wireFormat {
	case config.WireFormatOpenAIResponses:
		return ResponsesURL(baseURL)
	case config.WireFormatAnthropic:
		return MessagesURL(baseURL)
	default:
		return ChatCompletionsURL(baseURL)
	}
}

func providerInstance(settings *config.Settings, providerID string) *config.ProviderInstanceConfig {
	if settings == nil || settings.Providers == nil {
		return nil
	}
	switch providerID {
	case string(config.BuiltInOpenAI):
		return settings.Providers.OpenAI
	case string(config.BuiltInGeminiAPIKey):
		return settings.Providers.GeminiAPIKey
	case string(config.BuiltInOpenAIResponses):
		return settings.Providers.OpenAIResponses
	default:
		if raw, ok := settings.Providers.Extra[providerID]; ok {
			var cfg config.ProviderInstanceConfig
			if err := json.Unmarshal(raw, &cfg); err == nil {
				return &cfg
			}
		}
		return nil
	}
}

func resolveTimeout(inst *config.ProviderInstanceConfig, fallback time.Duration) time.Duration {
	if inst != nil && inst.Timeout != nil && *inst.Timeout > 0 {
		return time.Duration(*inst.Timeout) * time.Second
	}
	return fallback
}

// resolveStallSeconds reads a stall budget in seconds. Unlike timeout, an
// explicit 0 is meaningful: it disables that stage. Negative values are
// treated as unset.
func resolveStallSeconds(seconds *int, fallback time.Duration) time.Duration {
	if seconds == nil || *seconds < 0 {
		return fallback
	}
	return time.Duration(*seconds) * time.Second
}

// withStallTimeouts fills the connect and first-token budgets from inst.
func withStallTimeouts(ep EndpointConfig, inst *config.ProviderInstanceConfig) EndpointConfig {
	var connect, firstToken *int
	if inst != nil {
		connect, firstToken = inst.ConnectTimeout, inst.FirstTokenTimeout
	}
	ep.ConnectTimeout = resolveStallSeconds(connect, defaultConnectTimeout)
	ep.FirstTokenTimeout = resolveStallSeconds(firstToken, defaultFirstTokenTimeout)
	return ep
}

func resolveToolCallParsing(inst *config.ProviderInstanceConfig) config.ToolCallParsingMode {
	if inst != nil && inst.ToolCallParsing != "" {
		return inst.ToolCallParsing
	}
	return config.ToolCallParsingLenient
}

func resolveReasoningEffort(inst *config.ProviderInstanceConfig, model string) string {
	if inst == nil {
		return ""
	}
	// Per-model override wins over provider-level setting.
	if mc, ok := config.LookupModelConfig(inst, model); ok && mc.ReasoningEffort != "" {
		return strings.TrimSpace(mc.ReasoningEffort)
	}
	return strings.TrimSpace(inst.ReasoningEffort)
}

func resolveUseResponseChaining(inst *config.ProviderInstanceConfig) bool {
	if inst == nil || inst.UseResponseChaining == nil {
		return false
	}
	return *inst.UseResponseChaining
}

func resolveSystemPromptOverride(inst *config.ProviderInstanceConfig) string {
	if inst == nil {
		return ""
	}
	return strings.TrimSpace(inst.SystemPromptOverride)
}

func resolveToolsEnabled(inst *config.ProviderInstanceConfig) bool {
	if inst == nil || inst.EnableTools == nil {
		return true
	}
	return *inst.EnableTools
}
