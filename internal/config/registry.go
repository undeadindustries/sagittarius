package config

import (
	"fmt"
	"regexp"
	"strings"
)

// WireFormat identifies the HTTP wire protocol spoken by a provider endpoint.
type WireFormat string

const (
	WireFormatOpenAIChat       WireFormat = "openai-chat"
	WireFormatOpenAIResponses  WireFormat = "openai-responses"
	WireFormatGemini           WireFormat = "gemini"
	WireFormatGeminiEnterprise WireFormat = "gemini-enterprise"
	WireFormatAnthropic        WireFormat = "anthropic"
)

var anthropicWorkspaceIDRE = regexp.MustCompile(`^wrkspc_[A-Za-z0-9]+$`)

// ValidateAnthropicWorkspaceID validates an optional Anthropic workspace id.
// An empty value is valid (for workspace-scoped keys); non-empty values must
// match Anthropic's wrkspc_... identifier shape so display names like "Default"
// are rejected before reaching the API.
func ValidateAnthropicWorkspaceID(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	if !anthropicWorkspaceIDRE.MatchString(id) {
		return fmt.Errorf("workspaceId %q must start with wrkspc_ followed by letters or digits (find it in Claude Console -> Settings -> Workspaces)", id)
	}
	return nil
}

// BuiltInProviderID identifies a built-in provider registry entry.
type BuiltInProviderID string

const (
	BuiltInGeminiAPIKey BuiltInProviderID = "gemini-apikey"
	// BuiltInGeminiVertex is Gemini through Google Cloud Vertex AI
	// (aiplatform.googleapis.com, billed pay-as-you-go to a GCP project). It
	// signs in with Google Cloud credentials rather than an API key.
	BuiltInGeminiVertex BuiltInProviderID = "gemini-vertex"
	// BuiltInGeminiEnterprise is Gemini Enterprise (Agentspace) via Discovery
	// Engine (discoveryengine.googleapis.com :streamAssist), consuming a
	// per-user Gemini Enterprise seat license via human OAuth/ADC credentials.
	BuiltInGeminiEnterprise BuiltInProviderID = "gemini-enterprise"
	// BuiltInOpenAI and BuiltInOpenAIResponses are no longer native built-ins
	// (they were collapsed into the ProviderPresets templates, AD-072). The ids
	// are retained because they remain the canonical settings.json ids for the
	// migrated custom providers, the typed instance-override store
	// (ProvidersSettings.OpenAI / OpenAIResponses), and legacy references. They
	// are intentionally absent from BuiltInProviders — only Gemini is built-in.
	BuiltInOpenAI          BuiltInProviderID = "openai"
	BuiltInOpenAIResponses BuiltInProviderID = "openai-responses"
)

// BuiltInProvider describes a frozen registry entry shipped with the binary.
// Shape mirrors fork providerRegistry.ts BUILT_IN_PROVIDERS (subset for Phase 02).
type BuiltInProvider struct {
	ID                  BuiltInProviderID
	DisplayName         string
	DefaultBaseURL      string
	APIKeyEnvVar        string
	WireFormat          WireFormat
	DefaultModel        string
	DefaultContextLimit int
	RequiresAPIKey      bool
}

// BuiltInProviders maps built-in provider ids to their registry defaults.
// The genai-SDK providers are the only native built-ins because they have no
// base URL: Gemini (GEMINI_API_KEY/GOOGLE_API_KEY) and Vertex AI (Google Cloud
// credentials). Every other known provider (OpenAI, OpenRouter, Anthropic, …)
// is a ProviderPreset template that materializes an ordinary
// providers.custom.<id> definition (AD-072).
var BuiltInProviders = map[BuiltInProviderID]BuiltInProvider{
	BuiltInGeminiAPIKey: {
		ID:                  BuiltInGeminiAPIKey,
		DisplayName:         "Gemini",
		DefaultBaseURL:      "",
		APIKeyEnvVar:        "GEMINI_API_KEY",
		WireFormat:          WireFormatGemini,
		DefaultModel:        "gemini-2.5-pro",
		DefaultContextLimit: 1_048_576,
		RequiresAPIKey:      true,
	},
	BuiltInGeminiVertex: {
		ID:             BuiltInGeminiVertex,
		DisplayName:    "Vertex AI",
		DefaultBaseURL: "",
		APIKeyEnvVar:   "",
		WireFormat:     WireFormatGemini,
		// Vertex projects cannot always call older Gemini ids in the global
		// location (gemini-2.5-pro returned NOT_FOUND on a Gemini Enterprise
		// project); gemini-3.5-flash was verified there.
		DefaultModel:        "gemini-3.5-flash",
		DefaultContextLimit: 1_048_576,
		RequiresAPIKey:      false,
	},
	BuiltInGeminiEnterprise: {
		ID:                  BuiltInGeminiEnterprise,
		DisplayName:         "Gemini Enterprise",
		DefaultBaseURL:      "",
		APIKeyEnvVar:        "",
		WireFormat:          WireFormatGeminiEnterprise,
		DefaultModel:        "default",
		DefaultContextLimit: 1_048_576,
		RequiresAPIKey:      false,
	},
}

// VertexDefaultLocation is the Vertex AI location used when neither settings
// nor GOOGLE_CLOUD_LOCATION name one. "global" serves current Gemini models
// without pinning requests to a single region.
const VertexDefaultLocation = "global"

// Gemini Enterprise Discovery Engine defaults used when settings and
// environment variables omit optional resource segments.
const (
	EnterpriseDefaultLocation   = "global"
	EnterpriseDefaultAssistant  = "default_assistant"
	EnterpriseDefaultCollection = "default_collection"
)

// LookupBuiltInProvider returns the registry entry for id, or false if unknown.
func LookupBuiltInProvider(id string) (BuiltInProvider, bool) {
	def, ok := BuiltInProviders[BuiltInProviderID(NormalizeProviderID(id))]
	return def, ok
}

// ProviderDefaults returns the registry-style defaults for a known provider id:
// a native built-in (Gemini) or a preset template converted to a BuiltInProvider
// shape. It lets endpoint resolution and validation treat presets as "known"
// providers even before a providers.custom.<id> definition has been persisted,
// so existing openai/openai-responses settings keep resolving after the
// built-in collapse (AD-072).
func ProviderDefaults(id string) (BuiltInProvider, bool) {
	if def, ok := LookupBuiltInProvider(id); ok {
		return def, true
	}
	if p, ok := LookupProviderPreset(NormalizeProviderID(id)); ok {
		return BuiltInProvider{
			ID:                  BuiltInProviderID(p.ID),
			DisplayName:         p.DisplayName,
			DefaultBaseURL:      p.BaseURL,
			APIKeyEnvVar:        p.APIKeyEnvVar,
			WireFormat:          p.WireFormat,
			DefaultModel:        p.DefaultModel,
			DefaultContextLimit: p.DefaultContextLimit,
			RequiresAPIKey:      p.APIKeyEnvVar != "",
		}, true
	}
	return BuiltInProvider{}, false
}

// NormalizeProviderID maps user-facing aliases to canonical settings.json ids.
// The canonical id for Gemini remains "gemini-apikey" (fork-compatible); users
// may type "gemini" in /provider use and completion.
func NormalizeProviderID(id string) string {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "gemini":
		return string(BuiltInGeminiAPIKey)
	case "vertex", "vertex-ai", "vertexai":
		return string(BuiltInGeminiVertex)
	case "enterprise", "gemini-enterprise", "agentspace":
		return string(BuiltInGeminiEnterprise)
	default:
		return strings.TrimSpace(id)
	}
}

// ProviderDisplayID returns the short id shown in /providers list and completion.
func ProviderDisplayID(canonicalID string) string {
	switch canonicalID {
	case string(BuiltInGeminiAPIKey):
		return "gemini"
	case string(BuiltInGeminiVertex):
		return "vertex"
	case string(BuiltInGeminiEnterprise):
		return "gemini-enterprise"
	}
	return canonicalID
}

func ProviderDefaultContextLimit(id string) int {
	if def, ok := LookupBuiltInProvider(id); ok {
		return def.DefaultContextLimit
	}
	if p, ok := LookupProviderPreset(NormalizeProviderID(id)); ok {
		return p.DefaultContextLimit
	}
	return 0
}

// openAIChatSettingKeys are the per-instance keys editable for an openai-chat
// provider. Mirrors fork providerRegistry.ts OPENAI_COMPAT_SETTING_KEYS plus the
// Sagittarius per-provider tool-output masking knobs (AD-015), which are modelled
// per provider here rather than in a single global local.* block.
var openAIChatSettingKeys = []string{
	"model",
	"baseUrl",
	"contextLimit",
	"promptMode",
	"personality",
	"enableTools",
	"timeout",
	"connectTimeout",
	"firstTokenTimeout",
	"compressionThreshold",
	"preserveFraction",
	"temperature",
	"toolCallParsing",
	"systemPromptOverride",
	"showThinking",
	"toolOutputMaskingEnabled",
	"toolOutputMaskingProtectionFraction",
	"toolOutputMaskingPrunableFraction",
	"toolOutputMaskingProtectLatestTurn",
}

// openAIResponsesSettingKeys are the per-instance keys editable for an
// openai-responses provider. Mirrors fork OPENAI_RESPONSES_SETTING_KEYS: the
// openai-chat set minus toolCallParsing (Responses returns structured
// function_call items) plus reasoningEffort and useResponseChaining.
var openAIResponsesSettingKeys = []string{
	"model",
	"baseUrl",
	"contextLimit",
	"promptMode",
	"personality",
	"enableTools",
	"timeout",
	"connectTimeout",
	"firstTokenTimeout",
	"compressionThreshold",
	"preserveFraction",
	"temperature",
	"reasoningEffort",
	"useResponseChaining",
	"systemPromptOverride",
	"showThinking",
}

// anthropicSettingKeys are the per-instance keys editable for a native
// Anthropic provider: Responses minus useResponseChaining, plus workspaceId and
// the tool-output masking knobs (since context management is enabled).
var anthropicSettingKeys = []string{
	"model",
	"baseUrl",
	"workspaceId",
	"contextLimit",
	"promptMode",
	"personality",
	"enableTools",
	"timeout",
	"connectTimeout",
	"firstTokenTimeout",
	"compressionThreshold",
	"preserveFraction",
	"temperature",
	"reasoningEffort",
	"systemPromptOverride",
	"showThinking",
	"toolOutputMaskingEnabled",
	"toolOutputMaskingProtectionFraction",
	"toolOutputMaskingPrunableFraction",
	"toolOutputMaskingProtectLatestTurn",
}

// geminiSettingKeys are the per-instance keys editable for a Gemini-native
// provider. Upstream owns the other Gemini defaults (fork GEMINI_SETTING_KEYS
// = []), but the first-token stall budget is Sagittarius's own and its
// timeout error sends users to /providers to raise it. connectTimeout is
// absent because the genai SDK does not report when headers arrive, so the
// Gemini adapter cannot enforce it.
var geminiSettingKeys = []string{
	"enableTools",
	"firstTokenTimeout",
}

// geminiEnterpriseSettingKeys are the per-instance keys editable for the
// built-in Gemini Enterprise (:streamAssist) provider.
var geminiEnterpriseSettingKeys = []string{
	"project",
	"location",
	"engine",
	"assistant",
	"collection",
	"dataStores",
	"credentialsFile",
	"webGrounding",
	"enableTools",
	"timeout",
	"firstTokenTimeout",
}

// ValidSettingKeys returns the editable providers.<id>.* leaf keys for a wire
// format.
func ValidSettingKeys(wf WireFormat) []string {
	switch wf {
	case WireFormatGemini:
		return append([]string(nil), geminiSettingKeys...)
	case WireFormatGeminiEnterprise:
		return append([]string(nil), geminiEnterpriseSettingKeys...)
	case WireFormatOpenAIChat:
		return append([]string(nil), openAIChatSettingKeys...)
	case WireFormatOpenAIResponses:
		return append([]string(nil), openAIResponsesSettingKeys...)
	case WireFormatAnthropic:
		return append([]string(nil), anthropicSettingKeys...)
	default:
		return nil
	}
}

// ProviderWireFormat resolves the wire format for a provider id. For custom
// providers the caller passes the definition (its WireFormat wins, defaulting to
// openai-chat). Unknown ids return an empty wire format.
func ProviderWireFormat(id string, custom *CustomProviderDefinition) WireFormat {
	if def, ok := LookupBuiltInProvider(id); ok {
		return def.WireFormat
	}
	if custom != nil {
		if custom.WireFormat != "" {
			return custom.WireFormat
		}
		return WireFormatOpenAIChat
	}
	// No custom definition yet: fall back to a preset template so a legacy
	// openai/openai-responses id (or any preset) still exposes the right
	// editable settings before migration materializes a custom block.
	if p, ok := LookupProviderPreset(NormalizeProviderID(id)); ok {
		if p.WireFormat != "" {
			return p.WireFormat
		}
		return WireFormatOpenAIChat
	}
	return ""
}

// vertexSettingKeys are the Vertex AI connection and tool keys, editable only
// for gemini-vertex on top of the Gemini wire-format keys.
var vertexSettingKeys = []string{"project", "location", "credentialsFile", "enableTools"}

// ValidSettingKeysForProvider returns the editable leaf keys for a provider id,
// resolving its wire format from the registry or custom definition.
func ValidSettingKeysForProvider(id string, custom *CustomProviderDefinition) []string {
	switch NormalizeProviderID(id) {
	case string(BuiltInGeminiVertex):
		return dedupeSettingKeys(vertexSettingKeys, geminiSettingKeys)
	case string(BuiltInGeminiEnterprise):
		return append([]string(nil), geminiEnterpriseSettingKeys...)
	default:
		return ValidSettingKeys(ProviderWireFormat(id, custom))
	}
}

func dedupeSettingKeys(groups ...[]string) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, g := range groups {
		for _, k := range g {
			if _, ok := seen[k]; ok {
				continue
			}
			seen[k] = struct{}{}
			out = append(out, k)
		}
	}
	return out
}
