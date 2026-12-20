package agent

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/ui/onboardingdialog"
)

const geminiProviderID = string(config.BuiltInGeminiAPIKey)

// OnboardingDialogDeps returns the adapter the first-run onboarding overlay uses.
func (a *App) OnboardingDialogDeps() onboardingdialog.Deps {
	return &onboardingDeps{inner: &providerDialogDeps{app: a}}
}

type onboardingDeps struct {
	inner *providerDialogDeps
}

// settings returns the current global snapshot for read-only inspection; all
// mutations go through persistGlobal so Documents.Merged and shared stores stay
// synchronized.
func (d *onboardingDeps) settings() *config.Settings {
	if d.inner.app.docs != nil && d.inner.app.docs.Global != nil {
		return d.inner.app.docs.Global
	}
	return d.inner.app.deps.Settings
}

func (d *onboardingDeps) persistGlobal(fn func(*config.Settings) error) error {
	return d.inner.app.persistGlobal(fn)
}

func (d *onboardingDeps) PrepareGemini(ctx context.Context, apiKey string) (string, error) {
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" {
		return "", fmt.Errorf("API key is required")
	}
	if err := credentials.SetProviderAPIKey(ctx, geminiProviderID, apiKey); err != nil {
		return "", err
	}
	d.inner.credCache().invalidateProvider(geminiProviderID)
	if err := d.persistGlobal(func(s *config.Settings) error {
		return provider.SetActiveProvider(s, geminiProviderID)
	}); err != nil {
		return "", err
	}
	return geminiProviderID, nil
}

// PrepareVertex stores an optional service-account key, records the project
// (explicit, else the key's), and makes Vertex AI the active provider. With no
// key it relies on Application Default Credentials; model discovery then
// reports any missing credential, project, or role.
func (d *onboardingDeps) PrepareVertex(ctx context.Context, serviceAccountJSON, project string) (string, error) {
	id := string(config.BuiltInGeminiVertex)
	project = strings.TrimSpace(project)
	if strings.TrimSpace(serviceAccountJSON) != "" {
		sa, err := credentials.SetVertexServiceAccountJSON(ctx, serviceAccountJSON)
		if err != nil {
			return "", err
		}
		d.inner.credCache().invalidateVertexSA()
		if project == "" {
			project = sa.ProjectID
		}
	}
	if err := d.persistGlobal(func(s *config.Settings) error {
		if project != "" {
			if err := provider.ApplyProviderSetting(s, id, "project", project); err != nil {
				return err
			}
		}
		return provider.SetActiveProvider(s, id)
	}); err != nil {
		return "", err
	}
	return id, nil
}

// PrepareGeminiEnterprise configures Gemini Enterprise (:streamAssist) with
// project, location (defaulting to global), and Discovery Engine app/engine ID
// globally. It leaves providers.active untouched until CompleteSetup activates
// the selected model via selectLiveModel.
func (d *onboardingDeps) PrepareGeminiEnterprise(_ context.Context, project, location, engine string) (string, error) {
	id := string(config.BuiltInGeminiEnterprise)
	project = strings.TrimSpace(project)
	location = strings.TrimSpace(location)
	engine = strings.TrimSpace(engine)
	if location == "" {
		location = config.EnterpriseDefaultLocation
	}
	if project == "" && firstTrimmed(
		os.Getenv("SAGITTARIUS_GEMINI_ENTERPRISE_PROJECT"),
		os.Getenv("GOOGLE_CLOUD_PROJECT"),
		os.Getenv("CLOUDSDK_CORE_PROJECT"),
	) == "" {
		return "", fmt.Errorf("project ID is required")
	}
	if engine == "" && firstTrimmed(
		os.Getenv("SAGITTARIUS_GEMINI_ENTERPRISE_ENGINE"),
		os.Getenv("SAGITTARIUS_GEMINI_ENTERPRISE_APP_ID"),
	) == "" {
		return "", fmt.Errorf("gemini enterprise app / engine ID is required")
	}
	if err := d.persistGlobal(func(s *config.Settings) error {
		if project != "" {
			if err := provider.ApplyProviderSetting(s, id, "project", project); err != nil {
				return err
			}
		}
		if err := provider.ApplyProviderSetting(s, id, "location", location); err != nil {
			return err
		}
		if engine != "" {
			if err := provider.ApplyProviderSetting(s, id, "engine", engine); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return "", err
	}
	return id, nil
}

func (d *onboardingDeps) PreparePreset(ctx context.Context, presetID, apiKey string) (string, error) {
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" {
		return "", fmt.Errorf("API key is required")
	}
	var id string
	if err := d.persistGlobal(func(s *config.Settings) error {
		var pErr error
		id, pErr = ensurePresetProvider(s, presetID)
		return pErr
	}); err != nil {
		return "", err
	}
	if err := credentials.SetProviderAPIKey(ctx, id, apiKey); err != nil {
		return "", err
	}
	d.inner.credCache().invalidateProvider(id)
	if err := d.persistGlobal(func(s *config.Settings) error {
		return provider.SetActiveProvider(s, id)
	}); err != nil {
		return "", err
	}
	return id, nil
}

func (d *onboardingDeps) PrepareCustom(ctx context.Context, baseURL, apiKey string) (string, error) {
	baseURL = strings.TrimSpace(baseURL)
	apiKey = strings.TrimSpace(apiKey)
	if baseURL == "" {
		return "", fmt.Errorf("base URL is required")
	}
	if err := provider.ValidateCustomProviderBaseURL(baseURL); err != nil {
		return "", fmt.Errorf("add custom provider: %w", err)
	}
	var id string
	if err := d.persistGlobal(func(s *config.Settings) error {
		if existingID, ok := findCustomProviderByBaseURL(s, baseURL); ok {
			id = existingID
			return nil
		}
		id = claimCustomProviderID(s, baseURL)
		def := config.CustomProviderDefinition{
			DisplayName: "Custom",
			BaseURL:     baseURL,
			WireFormat:  config.WireFormatOpenAIChat,
		}
		return provider.AddCustomProvider(s, id, def)
	}); err != nil {
		return "", err
	}
	if apiKey != "" {
		if err := credentials.SetProviderAPIKey(ctx, id, apiKey); err != nil {
			return "", fmt.Errorf("provider added but key save failed: %w", err)
		}
	}
	d.inner.credCache().invalidateProvider(id)
	if err := d.persistGlobal(func(s *config.Settings) error {
		return provider.SetActiveProvider(s, id)
	}); err != nil {
		return "", err
	}
	return id, nil
}

func (d *onboardingDeps) DiscoverModels(ctx context.Context, providerID string) ([]string, error) {
	return d.inner.DiscoverModels(ctx, providerID)
}

func (d *onboardingDeps) CompleteSetup(ctx context.Context, providerID, model string) error {
	providerID = config.NormalizeProviderID(providerID)
	model = strings.TrimSpace(model)
	if providerID == "" || model == "" {
		return fmt.Errorf("provider and model are required")
	}
	infos, discovered := discoverReasoningInfosIfNeeded(ctx, d.settings(), providerID, []string{model})
	if err := d.persistGlobal(func(s *config.Settings) error {
		if err := provider.SetProviderModel(s, providerID, model); err != nil {
			return err
		}
		if err := provider.SetActiveModels(s, providerID, []string{model}); err != nil {
			return err
		}
		applyReasoningInfos(s, providerID, []string{model}, infos, discovered)
		return nil
	}); err != nil {
		return err
	}
	_, _, err := d.inner.app.selectLiveModel(ctx, providerID, model, config.ScopeGlobal, true)
	return err
}

// ensurePresetProvider materializes a config.ProviderPreset into a
// providers.custom.<id> entry (reusing the preset id) if one does not already
// exist, returning the provider id to use.
func ensurePresetProvider(settings *config.Settings, presetID string) (string, error) {
	if settings == nil {
		return "", fmt.Errorf("settings not loaded")
	}
	p, ok := config.LookupProviderPreset(presetID)
	if !ok {
		return "", fmt.Errorf("unknown provider preset %q", presetID)
	}
	if settings.Providers == nil {
		settings.Providers = &config.ProvidersSettings{}
	}
	if settings.Providers.Custom == nil {
		settings.Providers.Custom = map[string]config.CustomProviderDefinition{}
	}
	if _, exists := settings.Providers.Custom[p.ID]; !exists {
		settings.Providers.Custom[p.ID] = p.ToCustomProviderDefinition()
	}
	return p.ID, nil
}

func claimCustomProviderID(settings *config.Settings, baseURL string) string {
	return provider.ClaimCustomProviderID(settings, baseURL)
}

func findCustomProviderByBaseURL(settings *config.Settings, baseURL string) (string, bool) {
	if settings == nil || settings.Providers == nil || len(settings.Providers.Custom) == 0 {
		return "", false
	}
	want := normalizeCustomBaseURL(baseURL)
	if want == "" {
		return "", false
	}
	ids := make([]string, 0, len(settings.Providers.Custom))
	for id := range settings.Providers.Custom {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		if normalizeCustomBaseURL(settings.Providers.Custom[id].BaseURL) == want {
			return id, true
		}
	}
	return "", false
}

func normalizeCustomBaseURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return strings.TrimRight(strings.ToLower(trimmed), "/")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String()
}
