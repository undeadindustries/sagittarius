package onboardingdialog

import (
	"context"
)

// Deps performs the settings and credential side effects for first-run setup.
// Implementations live in the agent layer.
type Deps interface {
	PrepareGemini(ctx context.Context, apiKey string) (providerID string, err error)
	// PrepareVertex sets up the Vertex AI provider. serviceAccountJSON may be
	// empty to sign in with Application Default Credentials; project may be
	// empty to use the key's project or GOOGLE_CLOUD_PROJECT.
	PrepareVertex(ctx context.Context, serviceAccountJSON, project string) (providerID string, err error)
	// PrepareGeminiEnterprise configures the Gemini Enterprise (:streamAssist)
	// provider globally with project, location (defaults to global), and
	// Discovery Engine app/engine ID, relying on human ADC credentials.
	PrepareGeminiEnterprise(ctx context.Context, project, location, engine string) (providerID string, err error)
	// PreparePreset provisions a provider from a config.ProviderPreset id
	// (openrouter, anthropic, …), stores the key, and returns the resolved id.
	PreparePreset(ctx context.Context, presetID, apiKey string) (providerID string, err error)
	PrepareCustom(ctx context.Context, baseURL, apiKey string) (providerID string, err error)
	DiscoverModels(ctx context.Context, providerID string) ([]string, error)
	CompleteSetup(ctx context.Context, providerID, model string) error
}

// OpenRouterProviderID is retained for tests and legacy references; the preset
// table (config.ProviderPresets) is now the source of truth.
const OpenRouterProviderID = "openrouter"
