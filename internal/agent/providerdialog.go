package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/slash"
	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/internal/ui/modelpickdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/modelsdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/modesdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/providersdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/systempromptdialog"
)

// mapDialogKind translates a slash dialog request into the UI event kind.
func mapDialogKind(kind slash.DialogKind) ui.DialogKind {
	switch kind {
	case slash.DialogProviders:
		return ui.DialogProviders
	case slash.DialogModels:
		return ui.DialogModels
	case slash.DialogModelPick:
		return ui.DialogModelPick
	case slash.DialogModes:
		return ui.DialogModes
	case slash.DialogSubagents:
		return ui.DialogSubagents
	case slash.DialogSystemPrompt:
		return ui.DialogSystemPrompt
	case slash.DialogMCP:
		return ui.DialogMCP
	case slash.DialogTools:
		return ui.DialogTools
	case slash.DialogSettings:
		return ui.DialogSettings
	case slash.DialogSessionPick:
		return ui.DialogSessionPick
	case slash.DialogBtw:
		return ui.DialogBtw
	default:
		return ""
	}
}

// mapScrollRole maps a slash restored-scrollback role onto its ui counterpart.
func mapScrollRole(role slash.ScrollRole) ui.ScrollbackRole {
	switch role {
	case slash.ScrollUser:
		return ui.ScrollbackUser
	case slash.ScrollAssistant:
		return ui.ScrollbackAssistant
	default:
		return ui.ScrollbackInfo
	}
}

// ProviderDialogDeps returns the side-effect adapter the providers wizard uses.
// It is consumed by the Bubble Tea layer when opening the providers overlay.
func (a *App) ProviderDialogDeps() providersdialog.Deps {
	return &providerDialogDeps{app: a}
}

// providerDialogDeps implements providersdialog.Deps over the App's runner,
// loader, settings, and credential store.
type providerDialogDeps struct {
	app *App
}

// settings is the merged (global + project) view the dialog displays. Custom
// provider definitions in it always come from the global tier (see
// config.mergeProviders), so it is safe for every read.
func (d *providerDialogDeps) settings() *config.Settings { return d.app.effectiveSettings() }

// ProjectAvailable reports whether this session has a project settings tier.
func (d *providerDialogDeps) ProjectAvailable() bool {
	return d.app.docs != nil && d.app.docs.ProjectAvailable()
}

// scopeDocument returns the document a scope writes to, for "set in this
// scope" display. It never allocates a project document as a side effect, so
// a project view with no file yet reads as nil (nothing set there).
func (a *App) scopeDocument(scope config.SettingScope) *config.Settings {
	if scope == config.ScopeChat {
		return a.ChatSettingsSnapshot()
	}
	if a.docs == nil {
		return a.deps.Settings
	}
	if scope == config.ScopeProject {
		return a.docs.Project
	}
	return a.docs.Global
}

// connectionSettingKeys decide where requests and the API key go. They are
// global-only (the merge ignores them in a project file), so a project-scoped
// edit of one is written globally rather than saved where it has no effect.
var connectionSettingKeys = map[string]bool{
	"baseUrl": true, "wireFormat": true, "workspaceId": true,
	"project": true, "location": true, "credentialsFile": true,
	"engine": true, "assistant": true, "collection": true, "dataStores": true,
}

// settingScope routes key to the global tier when it is a connection field.
func settingScope(key string, scope config.SettingScope) config.SettingScope {
	if connectionSettingKeys[key] {
		return config.ScopeGlobal
	}
	return scope
}

const (
	// credProbeTimeout bounds any single OS keychain lookup performed during
	// offline credential-status checks so a stalled keychain daemon cannot hang
	// the UI or daemon RPC handler.
	credProbeTimeout = 2 * time.Second
	// credCacheTTL is how long positive and negative keychain existence probes
	// are reused before re-probing. Mutations invalidate immediately.
	credCacheTTL = 30 * time.Second

	credCacheVertexSAKey = "vertex-sa"
	credCacheAPIKeyPref  = "apikey:"
)

type credCacheEntry struct {
	present   bool
	expiresAt time.Time
}

// credentialStatusCache caches offline OS keychain existence probes so
// repeated ListProviders calls do not shell out on every keypress or RPC.
// The zero value is ready to use; mu is never held across keychain I/O.
type credentialStatusCache struct {
	mu      sync.RWMutex
	gen     uint64
	entries map[string]credCacheEntry

	// Injectable hooks for deterministic unit tests.
	now           func() time.Time
	probeAPIKey   func(ctx context.Context, providerID string) bool
	probeVertexSA func(ctx context.Context) bool
}

func (c *credentialStatusCache) nowTime() time.Time {
	if c != nil && c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *credentialStatusCache) hasStoredAPIKey(providerID string) bool {
	normID := config.NormalizeProviderID(providerID)
	if normID == "" {
		return false
	}
	probe := func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), credProbeTimeout)
		defer cancel()
		if c != nil && c.probeAPIKey != nil {
			return c.probeAPIKey(ctx, normID)
		}
		key, err := credentials.ResolveProviderAPIKey(ctx, normID)
		return err == nil && strings.TrimSpace(key) != ""
	}
	if c == nil {
		return probe()
	}
	return c.lookupOrProbe(credCacheAPIKeyPref+normID, probe)
}

func (c *credentialStatusCache) hasStoredVertexSA() bool {
	probe := func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), credProbeTimeout)
		defer cancel()
		if c != nil && c.probeVertexSA != nil {
			return c.probeVertexSA(ctx)
		}
		raw, err := credentials.ResolveVertexServiceAccountJSON(ctx)
		return err == nil && len(raw) > 0
	}
	if c == nil {
		return probe()
	}
	return c.lookupOrProbe(credCacheVertexSAKey, probe)
}

func (c *credentialStatusCache) lookupOrProbe(key string, probe func() bool) bool {
	now := c.nowTime()
	c.mu.RLock()
	gen := c.gen
	entry, ok := c.entries[key]
	c.mu.RUnlock()
	if ok && now.Before(entry.expiresAt) {
		return entry.present
	}

	present := probe()
	expiresAt := c.nowTime().Add(credCacheTTL)

	c.mu.Lock()
	if c.gen == gen {
		if c.entries == nil {
			c.entries = make(map[string]credCacheEntry)
		}
		c.entries[key] = credCacheEntry{
			present:   present,
			expiresAt: expiresAt,
		}
	}
	c.mu.Unlock()
	return present
}

func (c *credentialStatusCache) invalidateProvider(providerID string) {
	if c == nil {
		return
	}
	normID := config.NormalizeProviderID(providerID)
	c.mu.Lock()
	c.gen++
	if c.entries != nil {
		delete(c.entries, credCacheAPIKeyPref+normID)
		if normID == string(config.BuiltInGeminiVertex) {
			delete(c.entries, credCacheVertexSAKey)
		}
	}
	c.mu.Unlock()
}

func (c *credentialStatusCache) invalidateVertexSA() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.gen++
	if c.entries != nil {
		delete(c.entries, credCacheVertexSAKey)
	}
	c.mu.Unlock()
}

// WarmCredentialCache populates the offline keychain status cache for all
// built-in and custom providers in the current merged settings. Callers that
// hold a session mutex (such as daemon RPC handlers) should invoke this before
// locking so keychain I/O never runs under the session lock.
func (a *App) WarmCredentialCache() {
	if a == nil {
		return
	}
	s := a.effectiveSettings()
	for id := range config.BuiltInProviders {
		_ = builtInCredentialStatus(s, string(id), &a.credCache)
	}
	if s != nil && s.Providers != nil {
		for id, custom := range s.Providers.Custom {
			_ = customCredentialStatus(id, custom, &a.credCache)
		}
	}
}

func (d *providerDialogDeps) credCache() *credentialStatusCache {
	if d == nil || d.app == nil {
		return nil
	}
	return &d.app.credCache
}

func (d *providerDialogDeps) ListProviders() []providersdialog.ProviderEntry {
	s := d.settings()
	active := ""
	if s != nil {
		active = s.ActiveProvider()
	}
	cache := d.credCache()

	// Built-ins first, sorted by display name.
	builtins := make([]providersdialog.ProviderEntry, 0, len(config.BuiltInProviders))
	for id, def := range config.BuiltInProviders {
		canonical := string(id)
		credStatus := builtInCredentialStatus(s, canonical, cache)
		builtins = append(builtins, providersdialog.ProviderEntry{
			ID:               canonical,
			DisplayID:        config.ProviderDisplayID(canonical),
			DisplayName:      def.DisplayName,
			WireFormat:       def.WireFormat,
			IsActive:         canonical == active,
			Configured:       isBuiltInProviderConfigured(s, canonical, credStatus),
			Model:            d.modelFor(canonical),
			CredentialStatus: credStatus,
		})
	}
	sort.Slice(builtins, func(i, j int) bool {
		return builtins[i].DisplayName < builtins[j].DisplayName
	})

	// Customs after built-ins, sorted alphabetically by display name.
	customs := make([]providersdialog.ProviderEntry, 0)
	if s != nil && s.Providers != nil {
		for id, custom := range s.Providers.Custom {
			name := custom.DisplayName
			if name == "" {
				name = id
			}
			wf := custom.WireFormat
			if wf == "" {
				wf = config.WireFormatOpenAIChat
			}
			customs = append(customs, providersdialog.ProviderEntry{
				ID:               id,
				DisplayID:        id,
				DisplayName:      name,
				WireFormat:       wf,
				IsCustom:         true,
				IsActive:         id == active,
				Configured:       true,
				Model:            d.modelFor(id),
				CredentialStatus: customCredentialStatus(id, custom, cache),
			})
		}
	}
	sort.Slice(customs, func(i, j int) bool {
		return customs[i].DisplayName < customs[j].DisplayName
	})

	return append(builtins, customs...)
}

func (d *providerDialogDeps) modelFor(id string) string {
	endpoint, err := provider.ResolveEndpointForProvider(d.settings(), id)
	if err != nil {
		return ""
	}
	return endpoint.Model
}

// builtInCredentialStatus reports offline credential readiness for a built-in
// provider without performing network or GCE metadata calls.
func builtInCredentialStatus(s *config.Settings, canonicalID string, cache *credentialStatusCache) string {
	switch canonicalID {
	case string(config.BuiltInGeminiEnterprise):
		return enterpriseCredentialStatusForProvider(s, canonicalID)
	case string(config.BuiltInGeminiVertex):
		if cache.hasStoredVertexSA() {
			return "stored"
		}
		if s != nil {
			if inst := s.ProviderInstance(canonicalID); inst != nil && strings.TrimSpace(inst.CredentialsFile) != "" {
				return "file"
			}
		}
		if hasLocalVertexADC() {
			return "adc"
		}
		return "missing"
	case string(config.BuiltInGeminiAPIKey):
		if strings.TrimSpace(os.Getenv("GEMINI_API_KEY")) != "" || strings.TrimSpace(os.Getenv("GOOGLE_API_KEY")) != "" {
			return "env"
		}
		if cache.hasStoredAPIKey(canonicalID) {
			return "stored"
		}
		return "missing"
	default:
		return ""
	}
}

// isBuiltInProviderConfigured reports whether a built-in provider has been
// explicitly set up (credentials, required connection fields, or curated
// models) so the UI can distinguish configured providers from unconfigured
// templates in "+ Add Provider".
func isBuiltInProviderConfigured(s *config.Settings, canonicalID, credStatus string) bool {
	var inst *config.ProviderInstanceConfig
	if s != nil {
		inst = s.ProviderInstance(canonicalID)
	}
	hasModels := inst != nil && len(inst.ActiveModels) > 0
	switch canonicalID {
	case string(config.BuiltInGeminiEnterprise):
		if hasModels {
			return true
		}
		if inst != nil && (strings.TrimSpace(inst.Engine) != "" || strings.TrimSpace(inst.Project) != "" || strings.TrimSpace(inst.CredentialsFile) != "") {
			return true
		}
		return strings.TrimSpace(os.Getenv("SAGITTARIUS_GEMINI_ENTERPRISE_ENGINE")) != "" ||
			strings.TrimSpace(os.Getenv("SAGITTARIUS_GEMINI_ENTERPRISE_APP_ID")) != ""
	case string(config.BuiltInGeminiVertex):
		if hasModels || credStatus == "stored" {
			return true
		}
		return inst != nil && (strings.TrimSpace(inst.Project) != "" || strings.TrimSpace(inst.CredentialsFile) != "")
	case string(config.BuiltInGeminiAPIKey):
		if hasModels || credStatus == "stored" || credStatus == "env" {
			return true
		}
		return inst != nil && strings.TrimSpace(inst.Model) != ""
	default:
		return hasModels
	}
}

func customCredentialStatus(id string, custom config.CustomProviderDefinition, cache *credentialStatusCache) string {
	if envVar := strings.TrimSpace(custom.APIKeyEnvVar); envVar != "" {
		if strings.TrimSpace(os.Getenv(envVar)) != "" {
			return "env"
		}
	}
	if cache.hasStoredAPIKey(id) {
		return "stored"
	}
	// Custom endpoints with a base URL and no APIKeyEnvVar (e.g. local or LAN
	// vLLM / llama-server instances) are keyless by default; vendor presets
	// always declare APIKeyEnvVar and stay "missing" until configured.
	if strings.TrimSpace(custom.APIKeyEnvVar) == "" && strings.TrimSpace(custom.BaseURL) != "" {
		return "none"
	}
	return "missing"
}

func hasLocalVertexADC() bool {
	if envPath := strings.TrimSpace(os.Getenv("GOOGLE_APPLICATION_CREDENTIALS")); envPath != "" {
		if info, err := os.Stat(envPath); err == nil && !info.IsDir() && info.Size() > 0 {
			return true
		}
	}
	adcPath := provider.WellKnownGcloudADCPath()
	if adcPath == "" {
		return false
	}
	info, err := os.Stat(adcPath)
	return err == nil && !info.IsDir() && info.Size() > 0
}

// enterpriseCredentialStatusForProvider reports the offline credential status
// for Gemini Enterprise without performing network or GCE metadata calls:
// "file" when credentialsFile is configured, "adc" when human ADC credentials
// exist locally, or "missing" otherwise (never "stored" service-account key).
func enterpriseCredentialStatusForProvider(s *config.Settings, canonicalID string) string {
	if canonicalID != string(config.BuiltInGeminiEnterprise) {
		return ""
	}
	if s != nil {
		if inst := s.ProviderInstance(canonicalID); inst != nil && strings.TrimSpace(inst.CredentialsFile) != "" {
			return "file"
		}
	}
	if hasLocalHumanADC() {
		return "adc"
	}
	return "missing"
}

func hasLocalHumanADC() bool {
	if envPath := strings.TrimSpace(os.Getenv("GOOGLE_APPLICATION_CREDENTIALS")); envPath != "" {
		raw, err := os.ReadFile(envPath)
		return err == nil && isHumanCredentialJSON(raw)
	}
	adcPath := provider.WellKnownGcloudADCPath()
	if adcPath == "" {
		return false
	}
	raw, err := os.ReadFile(adcPath)
	return err == nil && isHumanCredentialJSON(raw)
}

func isHumanCredentialJSON(raw []byte) bool {
	var probe struct {
		Type                           string `json:"type"`
		ServiceAccountImpersonationURL string `json:"service_account_impersonation_url"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return false
	}
	if strings.TrimSpace(probe.ServiceAccountImpersonationURL) != "" {
		return false
	}
	switch strings.TrimSpace(probe.Type) {
	case "authorized_user", "external_account", "external_account_authorized_user":
		return true
	default:
		return false
	}
}

func (d *providerDialogDeps) ActiveProviderID() string {
	if d.settings() == nil {
		return ""
	}
	return d.settings().ActiveProvider()
}

func (d *providerDialogDeps) SwitchProvider(ctx context.Context, id string, scope config.SettingScope) error {
	if d.app == nil || d.settings() == nil {
		return fmt.Errorf("settings not loaded")
	}
	_, _, err := d.app.selectLiveModel(ctx, id, "", scope, true)
	return err
}

func (d *providerDialogDeps) SetAPIKey(ctx context.Context, id, key string) error {
	if err := credentials.SetProviderAPIKey(ctx, id, key); err != nil {
		return err
	}
	d.credCache().invalidateProvider(id)
	provider.InvalidateCatalogCache(id)
	d.app.refreshWebUtilityClientForProvider(id)
	if d.ActiveProviderID() == config.NormalizeProviderID(id) {
		_, _, err := d.app.deps.Hooks.RebuildRunner(ctx)
		return err
	}
	return nil
}

func (d *providerDialogDeps) AddCustomProvider(ctx context.Context, id string, def config.CustomProviderDefinition, apiKey string) error {
	if d.app == nil {
		return fmt.Errorf("settings not loaded")
	}
	if err := d.app.persistGlobal(func(s *config.Settings) error {
		return provider.AddCustomProvider(s, id, def)
	}); err != nil {
		return err
	}
	if apiKey != "" {
		if err := credentials.SetProviderAPIKey(ctx, id, apiKey); err != nil {
			return fmt.Errorf("provider added but key save failed: %w", err)
		}
	}
	d.credCache().invalidateProvider(id)
	provider.InvalidateCatalogCache(id)
	return nil
}

func (d *providerDialogDeps) RemoveCustomProvider(ctx context.Context, id string) error {
	if d.app == nil {
		return fmt.Errorf("settings not loaded")
	}
	wasActive := d.ActiveProviderID() == config.NormalizeProviderID(id)
	if err := d.app.persistGlobal(func(s *config.Settings) error {
		return provider.RemoveCustomProvider(s, id)
	}); err != nil {
		return err
	}
	d.pruneProjectPins()
	// Best-effort credential cleanup; ignore errors (key may not be stored).
	_ = credentials.DeleteProviderAPIKey(ctx, id)
	d.credCache().invalidateProvider(id)
	provider.InvalidateCatalogCache(id)
	d.app.refreshWebUtilityClientForProvider(id)

	if !wasActive {
		return nil
	}

	// RemoveCustomProvider blanked providers.active. Promote another activated
	// model so the rebuilt runner targets a valid provider instead of failing
	// with "no active provider configured" (leaving the live generator pointed
	// at the deleted provider). The pair comes from the activated set, so it
	// needs no further validation.
	fallback, ok := firstActivatedModel(d.app.effectiveSettings())
	if !ok {
		// No provider left to fall back to; persistGlobal already saved the
		// cleared active state. The stale generator is unavoidable until a
		// new provider is added.
		return nil
	}
	if _, _, err := d.app.selectLiveModel(ctx, fallback.ProviderID, fallback.Model, config.ScopeGlobal, false); err != nil {
		return fmt.Errorf("removed provider but rebuilding with fallback %s failed: %w",
			config.ProviderDisplayID(fallback.ProviderID), err)
	}
	return nil
}

// firstActivatedModel returns the first activated (provider, model) pair, used
// to promote a new active provider when the current one is deleted.
func firstActivatedModel(settings *config.Settings) (provider.ProviderModelPair, bool) {
	pairs := provider.AllActiveModels(settings)
	if len(pairs) == 0 {
		return provider.ProviderModelPair{}, false
	}
	return pairs[0], true
}

func (d *providerDialogDeps) DiscoverModels(ctx context.Context, id string) ([]string, error) {
	endpoint, err := provider.ResolveEndpointForProvider(d.settings(), id)
	if err != nil {
		return nil, err
	}
	if endpoint.WireFormat != config.WireFormatGemini &&
		endpoint.WireFormat != config.WireFormatGeminiEnterprise &&
		endpoint.BaseURL == "" {
		return nil, fmt.Errorf("provider %q has no endpoint URL to query", config.ProviderDisplayID(id))
	}
	infos, err := discoverModelInfos(ctx, d.settings(), id)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "not scoped to a workspace") {
			return nil, fmt.Errorf("discover models from %s: %w (set workspace id wrkspc_... in provider settings)", config.ProviderDisplayID(id), err)
		}
		return nil, fmt.Errorf("discover models from %s: %w", config.ProviderDisplayID(id), err)
	}
	models := modelIDsFromInfos(infos)
	if len(models) == 0 {
		return nil, fmt.Errorf("no models returned from %s (check base URL and API key)", config.ProviderDisplayID(id))
	}
	return models, nil
}

// discoverModelInfos resolves a provider's endpoint and queries it for the model
// list (including context limits). Callers that do best-effort background cache
// fills ignore the returned error; interactive discovery surfaces it.
func discoverModelInfos(ctx context.Context, settings *config.Settings, id string) ([]provider.ModelInfo, error) {
	endpoint, err := provider.ResolveEndpointForProvider(settings, id)
	if err != nil {
		return nil, err
	}
	resolveBearer := func() string {
		if endpoint.Bearer != "" {
			return endpoint.Bearer
		}
		// Always attempt keychain/env lookup best-effort even when APIKeyEnvVar
		// is blank so authenticated local endpoints (e.g. oMLX) receive Bearer auth.
		if key, kerr := credentials.ResolveProviderAPIKey(ctx, endpoint.ProviderID); kerr == nil && key != "" {
			return key
		}
		return ""
	}
	if endpoint.Enterprise != nil {
		return provider.DiscoverGeminiEnterpriseModels(ctx, endpoint.Enterprise)
	}
	if endpoint.Vertex != nil {
		return provider.DiscoverVertexModels(ctx, endpoint.Vertex)
	}
	if endpoint.WireFormat == config.WireFormatGemini {
		return provider.DiscoverGeminiModels(ctx, resolveBearer(), nil)
	}
	if endpoint.WireFormat == config.WireFormatAnthropic {
		if endpoint.BaseURL == "" {
			return nil, nil
		}
		return provider.DiscoverAnthropicModels(ctx, endpoint.BaseURL, resolveBearer(), endpoint.WorkspaceID, nil)
	}
	if endpoint.BaseURL == "" {
		return nil, nil
	}
	return provider.DiscoverModelsWithError(ctx, endpoint.BaseURL, resolveBearer(), nil)
}

// reasoningDiscoveryAppliesForModel reports whether activation-time catalog
// discovery is used to learn reasoning capability for (providerID, model).
// Gemini and openai-responses use static tables only; openai-chat and anthropic
// (including Vertex AI Model Garden partner models) cache capabilities from discovery.
func reasoningDiscoveryAppliesForModel(settings *config.Settings, providerID, model string) bool {
	wf := config.ResolveModelWireFormat(settings, providerID, model)
	if wf == "" {
		endpoint, err := provider.ResolveEndpointForProvider(settings, providerID)
		if err != nil {
			return false
		}
		wf = endpoint.WireFormat
	}
	switch wf {
	case config.WireFormatGemini, config.WireFormatGeminiEnterprise, config.WireFormatOpenAIResponses:
		return false
	}
	return true
}

// discoverReasoningInfosIfNeeded fetches the provider's model catalog once when
// any of the selected models lack a cached context limit or (for wires without
// a static reasoning table) a cached reasoning capability. Returns infos and
// discovered=true only when the catalog call succeeded with a non-empty list.
// Network I/O only — does not mutate settings.
func discoverReasoningInfosIfNeeded(ctx context.Context, settings *config.Settings, providerID string, models []string) (infos []provider.ModelInfo, discovered bool) {
	if settings == nil || len(models) == 0 {
		return nil, false
	}
	needFetch := false
	for _, m := range models {
		if !provider.HasCachedModelContextLimit(settings, providerID, m) {
			needFetch = true
			break
		}
		if reasoningDiscoveryAppliesForModel(settings, providerID, m) && !provider.ReasoningCapabilityKnown(settings, providerID, m) {
			needFetch = true
			break
		}
	}
	if !needFetch {
		return nil, false
	}
	infos, err := discoverModelInfos(ctx, settings, providerID)
	if err != nil || len(infos) == 0 {
		return nil, false
	}
	return infos, true
}

// lookupModelFacts performs a TTL-cached, singleflight-deduplicated catalog
// lookup for a single (providerID, model) when its context limit is not yet
// cached in settings. Returns ok=false on cache hit, network error, or miss.
func lookupModelFacts(ctx context.Context, settings *config.Settings, providerID, model string) (provider.ModelInfo, bool) {
	model = strings.TrimSpace(model)
	if settings == nil || model == "" {
		return provider.ModelInfo{}, false
	}
	if provider.HasCachedModelContextLimit(settings, providerID, model) {
		return provider.ModelInfo{}, false
	}
	endpoint, err := provider.ResolveEndpointForProvider(settings, providerID)
	if err != nil {
		return provider.ModelInfo{}, false
	}
	bearer := endpoint.Bearer
	if bearer == "" {
		if key, kerr := credentials.ResolveProviderAPIKey(ctx, endpoint.ProviderID); kerr == nil && key != "" {
			bearer = key
		}
	}
	return provider.LookupDiscoveredModel(ctx, endpoint, bearer, model)
}

// applyReasoningInfos caches discovered context limits, output-token caps,
// thinking types, and reasoning capabilities for every selected model. When
// discovered is true and a model has no reasoning block in infos, writes
// ReasoningProbed so we do not re-fetch on every save while still leaving
// ModelReasoningOptions known=false. Does not persist.
func applyReasoningInfos(settings *config.Settings, providerID string, models []string, infos []provider.ModelInfo, discovered bool) {
	if settings == nil || len(models) == 0 {
		return
	}
	for _, m := range models {
		limit := provider.DiscoveredContextLimit(infos, m)
		if limit == 0 {
			limit = provider.CloudStaticContextLimit(settings, providerID, m)
		}
		if limit > 0 {
			_, _ = provider.MaybeSetModelContextLimit(settings, providerID, m, limit)
		}
		for _, info := range infos {
			if info.ID == m {
				_, _ = provider.MaybeSetModelCapabilities(settings, providerID, m, info.MaxOutputTokens, info.ThinkingTypes)
				break
			}
		}
		if !reasoningDiscoveryAppliesForModel(settings, providerID, m) {
			continue
		}
		if reasoning := provider.ReasoningInfoForModel(infos, m); reasoning != nil {
			_, _ = provider.MaybeSetReasoningCapability(settings, providerID, m, reasoning)
			continue
		}
		if discovered {
			_, _ = provider.MarkReasoningProbed(settings, providerID, m)
		}
	}
}

func modelIDsFromInfos(infos []provider.ModelInfo) []string {
	models := make([]string, 0, len(infos))
	for _, info := range infos {
		models = append(models, info.ID)
	}
	provider.SortModelIDs(models)
	return models
}

func (d *providerDialogDeps) SetModel(ctx context.Context, id, model string, scope config.SettingScope) error {
	if d.app == nil {
		return fmt.Errorf("settings not loaded")
	}
	// Prefetch catalog off the Documents write lock (MutateGlobal holds it).
	// Query live discovery first so local vLLM / llama-server max_model_len
	// wins over any static family fallback, and only apply StaticContextLimit
	// on cloud presets targeting non-local endpoints.
	infos, _ := discoverModelInfos(ctx, d.settings(), id)
	limit := provider.DiscoveredContextLimit(infos, model)
	if limit == 0 {
		limit = provider.CloudStaticContextLimit(d.settings(), id, model)
	}
	needReasoning := !provider.ReasoningCapabilityKnown(d.settings(), id, model)
	discovered := needReasoning && reasoningDiscoveryAppliesForModel(d.settings(), id, model) && len(infos) > 0
	if err := d.app.persistScope(scope, func(s *config.Settings) error {
		return provider.SetProviderModel(s, config.NormalizeProviderID(id), model)
	}); err != nil {
		return err
	}
	if err := d.cacheModelFacts(id, []string{model}, limit, modelDiscovery{infos: infos, discovered: discovered}); err != nil {
		return err
	}
	return d.rebuildIfActive(ctx, id)
}

// CurrentModel returns the provider's resolved live/default model id, used by the
// activation screen to keep the live model inside the curated active set.
func (d *providerDialogDeps) CurrentModel(id string) string {
	endpoint, err := provider.ResolveEndpointForProvider(d.settings(), id)
	if err != nil {
		return ""
	}
	return endpoint.Model
}

// modelDiscovery is one catalog fetch's result, passed to cacheModelFacts.
type modelDiscovery struct {
	infos      []provider.ModelInfo
	discovered bool
}

// cacheModelFacts writes the discovered context limit and reasoning capability
// to the global file whatever scope the user picked: they describe the model,
// not a preference, and every project shares them.
func (d *providerDialogDeps) cacheModelFacts(id string, models []string, limit int, disc modelDiscovery) error {
	if limit <= 0 && len(disc.infos) == 0 && !disc.discovered {
		return nil
	}
	return d.app.persistGlobal(func(s *config.Settings) error {
		if limit > 0 && len(models) == 1 {
			// Best effort: a failed cache write only costs a later rediscovery.
			_, _ = provider.MaybeSetModelContextLimit(s, id, models[0], limit)
		}
		applyReasoningInfos(s, id, models, disc.infos, disc.discovered)
		return nil
	})
}

func (d *providerDialogDeps) ApplySetting(ctx context.Context, id, key, value string, scope config.SettingScope) error {
	if d.app == nil {
		return fmt.Errorf("settings not loaded")
	}
	if key == "credentialsFile" && strings.TrimSpace(value) != "" {
		if err := validateCredentialsFile(id, value); err != nil {
			return err
		}
	}
	if err := d.app.persistScope(settingScope(key, scope), func(s *config.Settings) error {
		return provider.ApplyProviderSetting(s, id, key, value)
	}); err != nil {
		return err
	}
	return d.rebuildIfActive(ctx, id)
}

// validateCredentialsFile checks a provider's credentials file before its path
// is saved, so a typo or incompatible credential type fails here instead of on
// the next turn. Vertex AI requires a service-account JSON key, whereas Gemini
// Enterprise requires human OAuth / Workforce Identity user credentials.
func validateCredentialsFile(providerID, value string) error {
	path, err := provider.ExpandCredentialsPath(value)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read credentials file: %w", err)
	}
	if config.NormalizeProviderID(providerID) == string(config.BuiltInGeminiEnterprise) {
		var probe struct {
			Type                           string `json:"type"`
			ServiceAccountImpersonationURL string `json:"service_account_impersonation_url"`
		}
		if err := json.Unmarshal(raw, &probe); err != nil {
			return fmt.Errorf("credentials file %s: invalid JSON: %w", path, err)
		}
		if strings.TrimSpace(probe.ServiceAccountImpersonationURL) != "" {
			return fmt.Errorf("credentials file %s: Gemini Enterprise requires human user OAuth/ADC credentials (service accounts cannot consume a per-user Gemini Enterprise license); run 'gcloud auth application-default login'", path)
		}
		switch strings.TrimSpace(probe.Type) {
		case "service_account", "impersonated_service_account", "gdch_service_account":
			return fmt.Errorf("credentials file %s: Gemini Enterprise requires human user OAuth/ADC credentials (service accounts cannot consume a per-user Gemini Enterprise license); run 'gcloud auth application-default login'", path)
		case "authorized_user", "external_account", "external_account_authorized_user":
			return nil
		default:
			return fmt.Errorf("credentials file %s: unsupported credential type %q (expected authorized_user or external_account)", path, probe.Type)
		}
	}
	if _, err := credentials.ParseServiceAccountJSON(raw); err != nil {
		return fmt.Errorf("credentials file %s: %w", path, err)
	}
	return nil
}

// SetServiceAccountKey stores a pasted Vertex AI service-account key in the OS
// keychain. When no project is configured it saves the key's project globally,
// which also makes Vertex AI show up in model pickers.
func (d *providerDialogDeps) SetServiceAccountKey(ctx context.Context, id, raw string) (string, error) {
	if d.app == nil {
		return "", fmt.Errorf("settings not loaded")
	}
	if config.NormalizeProviderID(id) != string(config.BuiltInGeminiVertex) {
		return "", fmt.Errorf("service account keys apply to Vertex AI only")
	}
	sa, err := credentials.SetVertexServiceAccountJSON(ctx, raw)
	if err != nil {
		return "", err
	}
	d.credCache().invalidateVertexSA()
	project := provider.InstanceSettingValues(d.settings(), id)["project"]
	if project == "" {
		if err := d.app.persistGlobal(func(s *config.Settings) error {
			return provider.ApplyProviderSetting(s, id, "project", sa.ProjectID)
		}); err != nil {
			return "", fmt.Errorf("key saved, but setting project failed: %w", err)
		}
		project = sa.ProjectID
	}
	if err := d.rebuildIfActive(ctx, id); err != nil {
		return "", err
	}
	return fmt.Sprintf("Saved key for %s. Project: %s. Run Test connection to check access.", sa.ClientEmail, project), nil
}

// ClearServiceAccountKey removes the stored key so Vertex AI uses the key file
// setting or Application Default Credentials.
func (d *providerDialogDeps) ClearServiceAccountKey(ctx context.Context, id string) error {
	if config.NormalizeProviderID(id) != string(config.BuiltInGeminiVertex) {
		return fmt.Errorf("service account keys apply to Vertex AI only")
	}
	if err := credentials.DeleteVertexServiceAccountJSON(ctx); err != nil {
		return err
	}
	d.credCache().invalidateVertexSA()
	return d.rebuildIfActive(ctx, id)
}

// TestConnection checks Vertex AI or Gemini Enterprise credentials, project
// access, IAM role, and model availability without generating user history.
func (d *providerDialogDeps) TestConnection(ctx context.Context, id string) (string, error) {
	endpoint, err := provider.ResolveEndpointForProvider(d.settings(), id)
	if err != nil {
		return "", err
	}
	if endpoint.Enterprise != nil {
		res, err := provider.TestGeminiEnterpriseConnection(ctx, endpoint.Enterprise, endpoint.Model)
		if err != nil {
			return "", err
		}
		return res.Summary(), nil
	}
	if endpoint.Vertex == nil {
		return "", fmt.Errorf("connection test is available for Vertex AI and Gemini Enterprise only")
	}
	res, err := provider.TestVertexConnection(ctx, endpoint.Vertex, endpoint.Model)
	if err != nil {
		return "", err
	}
	summary := res.Summary()
	if res.Source == provider.VertexSourceFile {
		if warn := looseKeyFileWarning(endpoint.Vertex.CredentialsFile); warn != "" {
			summary += " " + warn
		}
	}
	return summary, nil
}

// SetupGuide returns copy-pasteable setup instructions for Vertex AI or Gemini
// Enterprise, substituting any configured or environment project and engine IDs.
func (d *providerDialogDeps) SetupGuide(id string) string {
	eff := d.EffectiveProviderSettings(id)
	switch config.NormalizeProviderID(id) {
	case string(config.BuiltInGeminiVertex):
		return provider.VertexSetupGuide(eff["project"])
	case string(config.BuiltInGeminiEnterprise):
		return provider.GeminiEnterpriseSetupGuide(eff["project"], eff["engine"])
	default:
		return ""
	}
}

// keyFilePermissionMask covers group and other permission bits.
const keyFilePermissionMask = 0o077

// looseKeyFileWarning flags a key file other local users can read. It warns
// rather than refuses, because some setups (shared CI images) need it.
func looseKeyFileWarning(path string) string {
	path, err := provider.ExpandCredentialsPath(path)
	if err != nil || path == "" {
		return ""
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm()&keyFilePermissionMask == 0 {
		return ""
	}
	return fmt.Sprintf("Warning: %s is readable by other users; run chmod 600 on it.", path)
}

func (d *providerDialogDeps) UpdateCustomDefinition(ctx context.Context, id, field, value string) error {
	if d.app == nil {
		return fmt.Errorf("settings not loaded")
	}
	// Virtual fields: decompose/recompose the stored baseUrl. Read the current
	// value outside the write lock so Compose doesn't need settings access.
	existing := ""
	if s := d.settings(); s != nil && s.Providers != nil {
		if custom, ok := s.Providers.Custom[id]; ok {
			existing = custom.BaseURL
		}
	}
	writeField, writeValue := field, value
	if field == "hostOrURL" || field == "port" {
		h, p, _ := provider.ParseCustomProviderEndpoint(existing)
		if field == "hostOrURL" {
			h = value
		} else {
			p = value
		}
		composed, err := provider.ComposeCustomProviderBaseURL(h, p)
		if err != nil {
			return fmt.Errorf("compose URL: %w", err)
		}
		writeField, writeValue = "baseUrl", composed
	}
	if err := d.app.persistGlobal(func(s *config.Settings) error {
		return provider.UpdateCustomProviderDefinition(s, id, writeField, writeValue)
	}); err != nil {
		return err
	}
	return d.rebuildIfActive(ctx, id)
}

// ProviderSettings returns the values written in scope's file, so the edit
// sheet can tell "set here" apart from inherited or default values. Custom
// definition fields always come from the merged (global-only) definitions.
func (d *providerDialogDeps) ProviderSettings(id string, scope config.SettingScope) map[string]string {
	values := map[string]string{}
	if doc := d.app.scopeDocument(scope); doc != nil {
		values = provider.InstanceSettingValues(doc, id)
	}
	if scope == config.ScopeProject {
		global := provider.InstanceSettingValues(d.app.scopeDocument(config.ScopeGlobal), id)
		for key := range connectionSettingKeys {
			delete(values, key)
			if v, ok := global[key]; ok {
				values[key] = v
			}
		}
	}
	if s := d.settings(); s != nil && s.Providers != nil {
		if custom, ok := s.Providers.Custom[id]; ok {
			values["displayName"] = custom.DisplayName
			values["baseUrl"] = custom.BaseURL
			if custom.WireFormat != "" {
				values["wireFormat"] = string(custom.WireFormat)
			}
			if custom.WorkspaceID != "" && values["workspaceId"] == "" {
				values["workspaceId"] = custom.WorkspaceID
			}
			values["apiKeyEnvVar"] = custom.APIKeyEnvVar
			// Virtual decomposed URL fields for the edit sheet.
			if custom.BaseURL != "" {
				h, p, _ := provider.ParseCustomProviderEndpoint(custom.BaseURL)
				values["hostOrURL"] = h
				values["port"] = p
			}
		}
	}
	return values
}

// GenerateProviderID returns a collision-free provider id auto-derived from
// the given base URL using the stored custom provider registry.
func (d *providerDialogDeps) GenerateProviderID(baseURL string) string {
	return provider.ClaimCustomProviderID(d.settings(), baseURL)
}

func (d *providerDialogDeps) ValidSettingKeys(id string) []string {
	var custom *config.CustomProviderDefinition
	if s := d.settings(); s != nil && s.Providers != nil {
		if c, ok := s.Providers.Custom[id]; ok {
			custom = &c
		}
	}
	return config.ValidSettingKeysForProvider(config.NormalizeProviderID(id), custom)
}

// ActiveModels returns the raw curated active-model set (no fallback) so the
// activation screen can pre-check the saved models.
func (d *providerDialogDeps) ActiveModels(id string) []string {
	return provider.CuratedActiveModels(d.settings(), id)
}

// GlobalActiveModels returns the curated active-model set saved in the global
// settings tier for id, without project overrides or fallbacks.
func (d *providerDialogDeps) GlobalActiveModels(id string) []string {
	return provider.CuratedActiveModels(d.app.scopeDocument(config.ScopeGlobal), id)
}

// ProjectActiveModels returns the curated active-model set saved in the project
// settings tier for id, without global inheritance or fallbacks.
func (d *providerDialogDeps) ProjectActiveModels(id string) []string {
	if !d.ProjectAvailable() {
		return nil
	}
	return provider.CuratedActiveModels(d.app.scopeDocument(config.ScopeProject), id)
}

// SetActiveModels persists the curated active-model set and caches reasoning
// capability for the selected models only (one discovery call when needed).
// Activation does not change the live model, so no runner rebuild is required.
func (d *providerDialogDeps) SetActiveModels(ctx context.Context, id string, models []string, scope config.SettingScope) error {
	if d.app == nil {
		return fmt.Errorf("settings not loaded")
	}
	// Network discovery off the Documents write lock.
	catalog := d.settings()
	infos, discovered := discoverReasoningInfosIfNeeded(ctx, catalog, id, models)
	if err := d.app.persistScope(scope, func(s *config.Settings) error {
		return provider.SetActiveModelsWithCatalog(s, catalog, id, models)
	}); err != nil {
		return err
	}
	if scope == config.ScopeGlobal || len(models) == 0 {
		d.pruneProjectPins()
	}
	return d.cacheModelFacts(id, models, 0, modelDiscovery{infos: infos, discovered: discovered})
}

// pruneProjectPins removes project-scoped mode/subagent/evaluator pins that
// became stale after a global curation change, custom-provider removal, or
// cleared project curation, validating against the merged catalog.
func (d *providerDialogDeps) pruneProjectPins() {
	if d.app == nil || d.app.docs == nil || !d.app.docs.ProjectAvailable() || d.app.docs.Project == nil {
		return
	}
	if provider.PruneModelOverridesAgainst(d.app.docs.Project, d.app.docs.Merged()) {
		_ = d.app.docs.Save(config.ScopeProject)
	}
}

// EffectiveProviderSettings returns resolved display strings (overrides plus
// computed defaults) for the keys the edit sheet annotates.
func (d *providerDialogDeps) EffectiveProviderSettings(id string) map[string]string {
	out := map[string]string{}
	s := d.settings()
	if s == nil {
		return out
	}
	canonical := config.NormalizeProviderID(id)
	model := d.modelFor(id)
	inst := s.ProviderInstance(canonical)

	if t := config.ResolveEffectiveTemperature(s, canonical, model); t != nil {
		out["temperature"] = strconv.FormatFloat(*t, 'g', -1, 64)
	} else {
		out["temperature"] = "model decides"
	}

	variant := config.ResolveVariant(s, canonical, model)
	if inst != nil && inst.CompressionThreshold != nil {
		out["compressionThreshold"] = strconv.FormatFloat(*inst.CompressionThreshold, 'g', -1, 64)
	} else {
		out["compressionThreshold"] = strconv.FormatFloat(config.VariantCompressionThreshold(variant), 'g', -1, 64)
	}

	if inst != nil && inst.ContextLimit != nil {
		out["contextLimit"] = strconv.Itoa(*inst.ContextLimit)
	}

	enabled := "true"
	if canonical == string(config.BuiltInGeminiEnterprise) {
		enabled = "false"
	}
	if inst != nil && inst.EnableTools != nil {
		enabled = strconv.FormatBool(*inst.EnableTools)
	}
	out["enableTools"] = enabled

	parsing := string(config.ToolCallParsingLenient)
	if inst != nil && inst.ToolCallParsing != "" {
		parsing = string(inst.ToolCallParsing)
	}
	out["toolCallParsing"] = parsing

	var instProject, instLocation, instEngine, instAssistant, instCollection string
	if inst != nil {
		instProject = inst.Project
		instLocation = inst.Location
		instEngine = inst.Engine
		instAssistant = inst.Assistant
		instCollection = inst.Collection
	}
	switch canonical {
	case string(config.BuiltInGeminiVertex):
		if proj := firstTrimmed(instProject, os.Getenv("GOOGLE_CLOUD_PROJECT")); proj != "" {
			out["project"] = proj
		}
		out["location"] = firstTrimmed(instLocation, os.Getenv("GOOGLE_CLOUD_LOCATION"), config.VertexDefaultLocation)
	case string(config.BuiltInGeminiEnterprise):
		if proj := firstTrimmed(
			instProject,
			os.Getenv("SAGITTARIUS_GEMINI_ENTERPRISE_PROJECT"),
			os.Getenv("GOOGLE_CLOUD_PROJECT"),
			os.Getenv("CLOUDSDK_CORE_PROJECT"),
		); proj != "" {
			out["project"] = proj
		}
		out["location"] = firstTrimmed(
			instLocation,
			os.Getenv("SAGITTARIUS_GEMINI_ENTERPRISE_LOCATION"),
			config.EnterpriseDefaultLocation,
		)
		if eng := firstTrimmed(
			instEngine,
			os.Getenv("SAGITTARIUS_GEMINI_ENTERPRISE_ENGINE"),
			os.Getenv("SAGITTARIUS_GEMINI_ENTERPRISE_APP_ID"),
		); eng != "" {
			out["engine"] = eng
		}
		out["assistant"] = firstTrimmed(
			instAssistant,
			os.Getenv("SAGITTARIUS_GEMINI_ENTERPRISE_ASSISTANT"),
			config.EnterpriseDefaultAssistant,
		)
		out["collection"] = firstTrimmed(
			instCollection,
			os.Getenv("SAGITTARIUS_GEMINI_ENTERPRISE_COLLECTION"),
			config.EnterpriseDefaultCollection,
		)
		var instDataStores string
		var instWebGrounding *bool
		if inst != nil {
			instDataStores = inst.DataStores
			instWebGrounding = inst.WebGrounding
		}
		if ds := firstTrimmed(instDataStores, os.Getenv("SAGITTARIUS_GEMINI_ENTERPRISE_DATA_STORES")); ds != "" {
			out["dataStores"] = ds
		}
		out["webGrounding"] = strconv.FormatBool(provider.ResolveEnterpriseWebGrounding(&provider.GeminiEnterpriseEndpoint{
			WebGrounding: instWebGrounding,
		}))
	}

	return out
}

func firstTrimmed(values ...string) string {
	for _, v := range values {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

// SystemPromptPresetID returns the preset id matching the provider's current
// personality + variant.
func (d *providerDialogDeps) SystemPromptPresetID(id string) string {
	return provider.CurrentSystemPromptPreset(d.settings(), id)
}

// ApplySystemPromptPreset writes the preset's personality/variant and returns an
// info line describing the suggested sampling knobs (and which were kept pinned).
func (d *providerDialogDeps) ApplySystemPromptPreset(ctx context.Context, id, presetID string, scope config.SettingScope) (string, error) {
	if d.app == nil || d.settings() == nil {
		return "", fmt.Errorf("settings not loaded")
	}
	var res provider.PresetApplyResult
	if err := d.app.persistScope(scope, func(s *config.Settings) error {
		var err error
		res, err = provider.ApplySystemPromptPreset(s, id, presetID)
		return err
	}); err != nil {
		return "", err
	}
	if rerr := d.rebuildIfActive(ctx, id); rerr != nil {
		return "", rerr
	}
	return formatPresetInfo(res), nil
}

func formatPresetInfo(res provider.PresetApplyResult) string {
	temp := "left to the model"
	if res.DefaultTemperature != nil {
		temp = strconv.FormatFloat(*res.DefaultTemperature, 'g', -1, 64)
	}
	if res.TemperaturePinned {
		temp += " (kept at your custom value)"
	}
	comp := strconv.FormatFloat(res.CompressionThreshold, 'g', -1, 64)
	if res.CompressionPinned {
		comp += " (kept at your custom value)"
	}
	return fmt.Sprintf("System prompt → %s. Suggested temperature %s and compression threshold %s for generic models.",
		res.Label, temp, comp)
}

func (d *providerDialogDeps) ClearSetting(ctx context.Context, id, key string, scope config.SettingScope) error {
	if d.app == nil {
		return fmt.Errorf("settings not loaded")
	}
	if err := d.app.persistScope(settingScope(key, scope), func(s *config.Settings) error {
		return provider.ClearProviderSetting(s, id, key)
	}); err != nil {
		return err
	}
	return d.rebuildIfActive(ctx, id)
}

func (d *providerDialogDeps) ResetSettings(ctx context.Context, id string, scope config.SettingScope) error {
	if d.app == nil {
		return fmt.Errorf("settings not loaded")
	}
	if err := d.app.persistScope(scope, func(s *config.Settings) error {
		return provider.ResetProviderInstanceOverrides(s, id)
	}); err != nil {
		return err
	}
	return d.rebuildIfActive(ctx, id)
}

func (d *providerDialogDeps) rebuildIfActive(ctx context.Context, id string) error {
	if d.ActiveProviderID() == config.NormalizeProviderID(id) {
		_, _, err := d.app.deps.Hooks.RebuildRunner(ctx)
		return err
	}
	return nil
}

// ModelsDialogDeps returns the side-effect adapter the /models per-model settings editor uses.
func (a *App) ModelsDialogDeps() modelsdialog.Deps {
	return &modelsDialogDeps{app: a}
}

// modelsDialogDeps implements modelsdialog.Deps: the per-model settings editor
// lists all active (provider, model) pairs globally and edits per-model overrides.
type modelsDialogDeps struct {
	app *App
}

func (d *modelsDialogDeps) ListAllActiveModels() []modelsdialog.ModelEntry {
	s := d.app.effectiveSettings()
	if s == nil {
		return nil
	}
	pairs := provider.AllActiveModels(s)
	entries := make([]modelsdialog.ModelEntry, 0, len(pairs))
	for _, p := range pairs {
		entries = append(entries, modelsdialog.ModelEntry{
			ProviderID:    p.ProviderID,
			ProviderLabel: p.DisplayID,
			Model:         p.Model,
		})
	}
	return entries
}

// ProjectAvailable reports whether this session has a project settings tier.
func (d *modelsDialogDeps) ProjectAvailable() bool {
	return d.app.docs != nil && d.app.docs.ProjectAvailable()
}

// GetModelSettings returns the per-model values written in scope's file.
func (d *modelsDialogDeps) GetModelSettings(providerID, model string, scope config.SettingScope) map[string]string {
	doc := d.app.scopeDocument(scope)
	if doc == nil {
		return nil
	}
	return provider.ModelConfigValues(doc, providerID, model)
}

func (d *modelsDialogDeps) SetModelSetting(ctx context.Context, providerID, model, key, value string, scope config.SettingScope) error {
	if d.app == nil {
		return fmt.Errorf("settings not loaded")
	}
	if err := d.app.persistScope(scope, func(s *config.Settings) error {
		return provider.SetModelConfig(s, providerID, model, key, value)
	}); err != nil {
		return err
	}
	return d.rebuildIfActive(ctx, providerID)
}

func (d *modelsDialogDeps) ReasoningCapabilityHint(providerID, model string) string {
	s := d.app.effectiveSettings()
	if s == nil {
		return ""
	}
	return config.DescribeReasoningCapability(s, providerID, model)
}

func (d *modelsDialogDeps) ReasoningOptions(providerID, model string) (efforts []string, defaultEffort string, known bool) {
	s := d.app.effectiveSettings()
	if s == nil {
		return nil, "", false
	}
	efforts, defaultEffort, _, known = config.ModelReasoningOptions(s, providerID, model)
	return efforts, defaultEffort, known
}

func (d *modelsDialogDeps) ClearModelSetting(ctx context.Context, providerID, model, key string, scope config.SettingScope) error {
	if d.app == nil {
		return fmt.Errorf("settings not loaded")
	}
	if err := d.app.persistScope(scope, func(s *config.Settings) error {
		return provider.ClearModelConfig(s, providerID, model, key)
	}); err != nil {
		return err
	}
	return d.rebuildIfActive(ctx, providerID)
}

func (d *modelsDialogDeps) rebuildIfActive(ctx context.Context, providerID string) error {
	if s := d.app.effectiveSettings(); s != nil && s.ActiveProvider() == config.NormalizeProviderID(providerID) {
		_, _, err := d.app.deps.Hooks.RebuildRunner(ctx)
		return err
	}
	if d.app.runner != nil {
		if eff := d.app.effectiveSettings(); eff != nil {
			d.app.runner.SetSettings(eff)
		}
	}
	return nil
}

// SystemPromptDialogDeps returns the adapter for the /system-prompt picker.
func (a *App) SystemPromptDialogDeps() systempromptdialog.Deps {
	return &systemPromptDialogDeps{app: a}
}

type systemPromptDialogDeps struct {
	app *App
}

func (d *systemPromptDialogDeps) CurrentPresetID() string {
	if d.app == nil {
		return ""
	}
	s := d.app.effectiveSettings()
	if s == nil {
		return ""
	}
	return config.ProjectSystemPromptPresetID(s)
}

func (d *systemPromptDialogDeps) ProjectAvailable() bool {
	return d.app != nil && d.app.docs != nil && d.app.docs.ProjectAvailable()
}

func (d *systemPromptDialogDeps) ApplyPreset(ctx context.Context, presetID string, scope config.SettingScope) (string, error) {
	if d.app == nil || d.app.deps.Hooks == nil {
		return "", fmt.Errorf("app not available")
	}
	return d.app.deps.Hooks.ApplySystemPromptPreset(ctx, presetID, scope)
}

func (d *systemPromptDialogDeps) ListCustomPrompts() ([]string, error) {
	return d.app.ListCustomPrompts()
}

func (d *systemPromptDialogDeps) LoadCustomPrompt(name string) (string, error) {
	return d.app.LoadCustomPrompt(name)
}

func (d *systemPromptDialogDeps) SaveCustomPrompt(ctx context.Context, name, body string, create bool) (string, error) {
	return d.app.SaveCustomPrompt(ctx, name, body, create)
}

func (d *systemPromptDialogDeps) ImportCustomPrompt(ctx context.Context, name, path string, create bool) (string, error) {
	return d.app.ImportCustomPrompt(ctx, name, path, create)
}

func (d *systemPromptDialogDeps) RenameCustomPrompt(ctx context.Context, oldName, newName string) (string, error) {
	return d.app.RenameCustomPrompt(ctx, oldName, newName)
}

func (d *systemPromptDialogDeps) DeleteCustomPrompt(ctx context.Context, name string) (string, error) {
	return d.app.DeleteCustomPrompt(ctx, name)
}

// ModelPickDialogDeps returns the side-effect adapter the /model global picker uses.
func (a *App) ModelPickDialogDeps() modelpickdialog.Deps {
	return &modelPickDialogDeps{baseDialogDeps{app: a}}
}

type modelPickDialogDeps struct {
	baseDialogDeps
}

func (d *modelPickDialogDeps) AllActiveModels() []modelpickdialog.ModelEntry {
	s := d.effective()
	if s == nil {
		return nil
	}
	pairs := provider.AllActiveModels(s)
	entries := make([]modelpickdialog.ModelEntry, 0, len(pairs))
	for _, p := range pairs {
		entries = append(entries, modelpickdialog.ModelEntry{
			ProviderID:  p.ProviderID,
			DisplayID:   p.DisplayID,
			DisplayName: p.DisplayName,
			Model:       p.Model,
		})
	}
	return entries
}

func (d *modelPickDialogDeps) CurrentProviderID() string {
	if d.effective() == nil {
		return ""
	}
	return d.effective().ActiveProvider()
}

func (d *modelPickDialogDeps) CurrentModel() string {
	id := d.CurrentProviderID()
	if id == "" {
		return ""
	}
	endpoint, err := provider.ResolveEndpointForProvider(d.effective(), id)
	if err != nil {
		return ""
	}
	return endpoint.Model
}

func (d *modelPickDialogDeps) ContextFitNotice() string {
	return d.app.contextFitNotice()
}

func (d *modelPickDialogDeps) ModelSwitchWarning(providerID, model string) string {
	return d.app.ModelSwitchWarningFor(providerID, model)
}

func (d *modelPickDialogDeps) SelectCurrentModel(ctx context.Context, providerID, model string, scope config.SettingScope) error {
	if d.app.docs == nil {
		return fmt.Errorf("settings not loaded")
	}
	_, err := d.app.selectCurrentModel(ctx, providerID, model, scope)
	return err
}

func (d *modelPickDialogDeps) OrchestratorActive() bool {
	active, _, _, _ := d.app.OrchestratorStatus()
	return active
}

func (d *modelPickDialogDeps) OrchestratorConfigured() bool {
	_, configured, _, _ := d.app.OrchestratorStatus()
	return configured
}

func (d *modelPickDialogDeps) OrchestratorSummary() string {
	_, _, summary, _ := d.app.OrchestratorStatus()
	return summary
}

func (d *modelPickDialogDeps) SelectOrchestrator(ctx context.Context, scope config.SettingScope) error {
	_, err := d.app.SetOrchestratorEnabled(ctx, true, scope)
	return err
}

// ModesDialogDeps returns the side-effect adapter the /modes editor uses.
func (a *App) ModesDialogDeps() modesdialog.Deps {
	return &modesDialogDeps{baseDialogDeps{app: a}}
}

type modesDialogDeps struct {
	baseDialogDeps
}

func (d *modesDialogDeps) settings() *config.Settings { return d.effective() }

func (d *modesDialogDeps) ListModes() []modesdialog.ModeEntry {
	// Read from merged settings (Global -> Project -> Chat) so overrides at
	// every tier are visible.
	s := d.app.mergedSettings()
	if s == nil {
		s = d.settings()
	}
	var modes *config.SagittariusModes
	if s != nil && s.Sagittarius != nil {
		modes = s.Sagittarius.Modes
	}
	modeNames := []string{"agent", "ask", "debug", "plan", "team-lead"}
	entries := make([]modesdialog.ModeEntry, 0, len(modeNames))
	for _, name := range modeNames {
		prov, model := modeModeConfigValues(modes, name)
		entries = append(entries, modesdialog.ModeEntry{
			Mode:     name,
			Provider: prov,
			Model:    model,
		})
	}
	return entries
}

func modeModeConfigValues(modes *config.SagittariusModes, modeName string) (prov, model string) {
	if modes == nil {
		return "", ""
	}
	var mc *config.SagittariusModeConfig
	switch modeName {
	case "agent":
		mc = modes.Agent
	case "plan":
		mc = modes.Plan
	case "ask":
		mc = modes.Ask
	case "debug":
		mc = modes.Debug
	case "team-lead":
		mc = modes.TeamLead
	}
	if mc == nil {
		return "", ""
	}
	return mc.Provider, mc.Model
}

func (d *modesDialogDeps) AllActiveModels() []modesdialog.ModelEntry {
	s := d.settings()
	if s == nil {
		return nil
	}
	pairs := provider.AllActiveModels(s)
	entries := make([]modesdialog.ModelEntry, 0, len(pairs))
	for _, p := range pairs {
		entries = append(entries, modesdialog.ModelEntry{
			ProviderID: p.ProviderID,
			DisplayID:  p.DisplayID,
			Model:      p.Model,
		})
	}
	return entries
}

func (d *modesDialogDeps) SetModeOverride(ctx context.Context, modeName, providerID, model string, scope config.SettingScope) error {
	if d.app == nil {
		return fmt.Errorf("settings not loaded")
	}
	return d.app.setModeOverride(ctx, modeName, providerID, model, scope)
}

func (d *modesDialogDeps) ClearModeOverride(ctx context.Context, modeName string, scope config.SettingScope) error {
	if d.app == nil {
		return fmt.Errorf("settings not loaded")
	}
	return d.app.clearModeOverride(ctx, modeName, scope)
}

// ResetAllOverrides clears all four interaction-mode routing pins in scope. It
// satisfies modesdialog.Resetter so both /modes and modes/set resetAll work.
func (d *modesDialogDeps) ResetAllOverrides(ctx context.Context, scope config.SettingScope) (string, error) {
	if d.app == nil {
		return "", fmt.Errorf("settings not loaded")
	}
	return d.app.resetModeOverrides(ctx, scope)
}

// Header summarizes Orchestrator routing status for /modes. It satisfies
// modesdialog.HeaderProvider.
func (d *modesDialogDeps) Header() string {
	active, configured, _, _ := d.app.OrchestratorStatus()
	switch {
	case active:
		return "Orchestrator: active — /orchestrator off to pause"
	case configured:
		return "Orchestrator: paused (single model) — /orchestrator on to resume"
	default:
		return "Assign overrides below to activate Orchestrator auto-routing"
	}
}

// SubagentsDialogDeps returns the side-effect adapter the /subagents routing
// editor uses. It implements modesdialog.Deps over the five routing slots
// (default/research/coding/reviewer/utility), so the slot-override editor is
// shared with /modes.
func (a *App) SubagentsDialogDeps() modesdialog.Deps {
	return &subagentsDialogDeps{baseDialogDeps{app: a}}
}

type subagentsDialogDeps struct {
	baseDialogDeps
}

func (d *subagentsDialogDeps) mergedSubagentSettings() *config.Settings {
	return d.app.mergedSettings()
}

func (d *subagentsDialogDeps) ListModes() []modesdialog.ModeEntry {
	s := d.mergedSubagentSettings()
	entries := make([]modesdialog.ModeEntry, 0, len(config.SubagentSlots))
	for _, slot := range config.SubagentSlots {
		prov, model := subagentSlotValues(s, slot)
		entries = append(entries, modesdialog.ModeEntry{
			Mode:     slot,
			Provider: prov,
			Model:    model,
		})
	}
	return entries
}

func subagentSlotValues(s *config.Settings, slot string) (prov, model string) {
	if s == nil || s.Sagittarius == nil {
		return "", ""
	}
	switch slot {
	case config.SubagentSlotUtility:
		if s.Sagittarius.Goal == nil {
			return "", ""
		}
		return s.Sagittarius.Goal.EvaluatorProvider, s.Sagittarius.Goal.EvaluatorModel
	case config.SubagentSlotDefault:
		if s.Sagittarius.Subagents == nil {
			return "", ""
		}
		return s.Sagittarius.Subagents.Default.Provider, s.Sagittarius.Subagents.Default.Model
	}
	if s.Sagittarius.Subagents == nil {
		return "", ""
	}
	var cls *config.SagittariusSubagentClass
	switch config.SubagentClass(slot) {
	case config.SubagentResearch:
		cls = s.Sagittarius.Subagents.Research
	case config.SubagentCoding:
		cls = s.Sagittarius.Subagents.Coding
	case config.SubagentReviewer:
		cls = s.Sagittarius.Subagents.Reviewer
	}
	if cls == nil {
		return "", ""
	}
	return cls.Provider, cls.Model
}

func (d *subagentsDialogDeps) AllActiveModels() []modesdialog.ModelEntry {
	s := d.mergedSubagentSettings()
	if s == nil {
		return nil
	}
	pairs := provider.AllActiveModels(s)
	entries := make([]modesdialog.ModelEntry, 0, len(pairs))
	for _, p := range pairs {
		entries = append(entries, modesdialog.ModelEntry{
			ProviderID: p.ProviderID,
			DisplayID:  p.DisplayID,
			Model:      p.Model,
		})
	}
	return entries
}

func (d *subagentsDialogDeps) SetModeOverride(_ context.Context, slot, providerID, model string, scope config.SettingScope) error {
	if d.app == nil {
		return fmt.Errorf("settings not loaded")
	}
	return d.app.setSubagentOverride(slot, providerID, model, scope)
}

func (d *subagentsDialogDeps) ClearModeOverride(_ context.Context, slot string, scope config.SettingScope) error {
	if d.app == nil {
		return fmt.Errorf("settings not loaded")
	}
	return d.app.setSubagentOverride(slot, "", "", scope)
}

// ResetAllOverrides clears every routing pin in scope, preserving enablement
// switches. It satisfies modesdialog.Resetter, which arms the dialog's R key.
func (d *subagentsDialogDeps) ResetAllOverrides(_ context.Context, scope config.SettingScope) (string, error) {
	if d.app == nil {
		return "", fmt.Errorf("settings not loaded")
	}
	return d.app.resetSubagentOverrides(scope)
}

// Header summarizes enablement switches so the routing dialog shows which
// classes are actually on. Switches live in /settings; the dialog edits pins
// only. It satisfies modesdialog.HeaderProvider.
func (d *subagentsDialogDeps) Header() string {
	s := d.mergedSubagentSettings()
	onOff := func(v bool) string {
		if v {
			return "on"
		}
		return "off"
	}
	research := onOff(config.ResearchSubagentsEnabled(s, nil))
	coding := onOff(config.CodingSubagentsEnabled(s, nil))
	review := onOff(config.ReviewSubagentsEnabled(s, nil))
	return fmt.Sprintf("research %s · coding %s · reviewer %s — switches in /settings", research, coding, review)
}
