package provider

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
)

// ProviderModelPair is a (provider, model) selection from the global active list.
type ProviderModelPair struct {
	ProviderID  string // canonical provider id (e.g. "gemini-apikey")
	DisplayID   string // short display id shown to user (e.g. "gemini")
	DisplayName string // human-readable provider name (e.g. "Gemini API Key")
	Model       string
}

// AllActiveModels aggregates every curated (provider, model) pair across all
// built-in and custom providers, sorted case-insensitively by "<displayId>/<model>"
// so every picker presents one predictable alphabetical list.
func AllActiveModels(settings *config.Settings) []ProviderModelPair {
	var out []ProviderModelPair
	ids := make([]string, 0, len(config.BuiltInProviders))
	for id := range config.BuiltInProviders {
		ids = append(ids, string(id))
	}
	sortedIDs(ids)
	for _, id := range ids {
		def := config.BuiltInProviders[config.BuiltInProviderID(id)]
		for _, m := range ActiveModelsFor(settings, id) {
			out = append(out, ProviderModelPair{
				ProviderID:  id,
				DisplayID:   config.ProviderDisplayID(id),
				DisplayName: def.DisplayName,
				Model:       m,
			})
		}
	}
	if settings != nil && settings.Providers != nil && len(settings.Providers.Custom) > 0 {
		cids := make([]string, 0, len(settings.Providers.Custom))
		for id := range settings.Providers.Custom {
			cids = append(cids, id)
		}
		sortedIDs(cids)
		for _, id := range cids {
			custom := settings.Providers.Custom[id]
			name := custom.DisplayName
			if name == "" {
				name = id
			}
			for _, m := range ActiveModelsFor(settings, id) {
				out = append(out, ProviderModelPair{
					ProviderID:  id,
					DisplayID:   id,
					DisplayName: name,
					Model:       m,
				})
			}
		}
	}
	slices.SortFunc(out, compareProviderModelPair)
	return out
}

func compareProviderModelPair(a, b ProviderModelPair) int {
	ak := strings.ToLower(a.DisplayID + "/" + a.Model)
	bk := strings.ToLower(b.DisplayID + "/" + b.Model)
	if c := strings.Compare(ak, bk); c != 0 {
		return c
	}
	if c := strings.Compare(a.DisplayID, b.DisplayID); c != 0 {
		return c
	}
	if c := strings.Compare(a.Model, b.Model); c != 0 {
		return c
	}
	return strings.Compare(a.ProviderID, b.ProviderID)
}

// providerKnown reports whether providerID is resolvable: a native built-in
// (Gemini), a preset template (materialized on demand), or a persisted custom
// provider. It centralizes the validity check that the built-in collapse
// (AD-072) generalized from "built-in or custom" to "known-defaults or custom".
func providerKnown(settings *config.Settings, providerID string) bool {
	if _, ok := config.ProviderDefaults(providerID); ok {
		return true
	}
	if settings != nil && settings.Providers != nil && settings.Providers.Custom != nil {
		if _, ok := settings.Providers.Custom[providerID]; ok {
			return true
		}
	}
	return false
}

// sortedIDs sorts ids in place lexicographically.
func sortedIDs(ids []string) {
	for i := 1; i < len(ids); i++ {
		for j := i; j > 0 && ids[j] < ids[j-1]; j-- {
			ids[j], ids[j-1] = ids[j-1], ids[j]
		}
	}
}

// SelectCurrentModel atomically switches the active provider to providerID and
// sets its model override to model, then saves settings via loader.
// It validates that model is present in providerID's active-model list (so the
// caller cannot pick an uncurated model accidentally). The active-model check is
// skipped when the active-model list is empty (uncurated provider).
func SelectCurrentModel(loader *config.Loader, settings *config.Settings, providerID, model string) error {
	providerID, model, err := ValidateModelSelection(settings, providerID, model)
	if err != nil {
		return err
	}
	if err := SetActiveProvider(settings, providerID); err != nil {
		return err
	}
	if err := SetProviderModel(settings, providerID, model); err != nil {
		return err
	}
	if loader != nil {
		if err := loader.Save(settings); err != nil {
			return err
		}
	}
	return nil
}

// ValidateModelSelection checks a (provider, model) pick against settings
// without changing them and returns the normalized pair. It is separate from
// SelectCurrentModel so a caller can validate against the merged view and then
// write to one scope's file. The active-set check is skipped for an uncurated
// provider (empty active-model list).
func ValidateModelSelection(settings *config.Settings, providerID, model string) (string, string, error) {
	providerID = config.NormalizeProviderID(providerID)
	model = strings.TrimSpace(model)
	if providerID == "" {
		return "", "", fmt.Errorf("select model: provider id is required")
	}
	if model == "" {
		return "", "", fmt.Errorf("select model: model is required")
	}
	if !providerKnown(settings, providerID) {
		return "", "", fmt.Errorf("select model: unknown provider %q", providerID)
	}
	if curated := CuratedActiveModels(settings, providerID); len(curated) > 0 && !slices.Contains(curated, model) {
		return "", "", fmt.Errorf("select model: model %q is not in the active set for %q", model, providerID)
	}
	return providerID, model, nil
}

// IsOpenAIChatMode reports whether the active provider uses openai-chat wire format.
// Phase 11 context layers key off this hook (fork isLocalMode semantics).
func IsOpenAIChatMode(settings *config.Settings) bool {
	endpoint, err := ResolveEndpointConfig(settings)
	if err != nil {
		return false
	}
	return endpoint.WireFormat == config.WireFormatOpenAIChat
}

// IsOpenAIResponsesMode reports whether the active provider uses openai-responses wire format.
func IsOpenAIResponsesMode(settings *config.Settings) bool {
	endpoint, err := ResolveEndpointConfig(settings)
	if err != nil {
		return false
	}
	return endpoint.WireFormat == config.WireFormatOpenAIResponses
}

// SetActiveProvider updates providers.active to providerID.
func SetActiveProvider(settings *config.Settings, providerID string) error {
	providerID = config.NormalizeProviderID(providerID)
	if providerID == "" {
		return fmt.Errorf("set active provider: id is required")
	}
	if settings == nil {
		return fmt.Errorf("set active provider: settings are required")
	}
	if settings.Providers == nil {
		settings.Providers = &config.ProvidersSettings{}
	}
	if !providerKnown(settings, providerID) {
		return fmt.Errorf("set active provider: unknown provider %q", providerID)
	}
	settings.Providers.Active = providerID
	return nil
}

// SaveActiveProvider sets the active provider and persists settings via loader.
//
// Switching providers invalidates session state scoped to the previous
// backend automatically rather than via an explicit clear here: the
// Runner-owned /reasoning override self-invalidates because it is keyed to
// the (provider, model) pair it was set for (see Runner.ReasoningOverride),
// and the Responses API previous_response_id is per-generator state,
// invalidated by building a fresh generator on switch.
func SaveActiveProvider(loader *config.Loader, settings *config.Settings, providerID string) error {
	if loader == nil {
		return fmt.Errorf("save active provider: loader is required")
	}
	if err := SetActiveProvider(settings, providerID); err != nil {
		return err
	}
	return loader.Save(settings)
}

// SetProviderModel updates the model override for providerID.
func SetProviderModel(settings *config.Settings, providerID, model string) error {
	model = strings.TrimSpace(model)
	if model == "" {
		return fmt.Errorf("set provider model: model is required")
	}
	if settings == nil {
		return fmt.Errorf("set provider model: settings are required")
	}
	cfg, err := ensureProviderInstance(settings, providerID)
	if err != nil {
		return err
	}
	cfg.Model = model
	return setProviderInstance(settings, providerID, cfg)
}

// WriteActiveModel records providers.active and the model override for providerID
// into settings without requiring providerID to be defined in this specific
// settings document. This is used when applying a model selection to the
// project tier where custom provider definitions remain in global settings.
func WriteActiveModel(settings *config.Settings, providerID, model string) error {
	providerID = config.NormalizeProviderID(providerID)
	model = strings.TrimSpace(model)
	if providerID == "" {
		return fmt.Errorf("write active model: provider id is required")
	}
	if model == "" {
		return fmt.Errorf("write active model: model is required")
	}
	if settings == nil {
		return fmt.Errorf("write active model: settings are required")
	}
	if settings.Providers == nil {
		settings.Providers = &config.ProvidersSettings{}
	}
	settings.Providers.Active = providerID

	inst := providerInstance(settings, providerID)
	var cfg config.ProviderInstanceConfig
	if inst != nil {
		cfg = *inst
	}
	cfg.Model = model
	return setProviderInstance(settings, providerID, &cfg)
}

// WithActiveProvider returns a shallow copy of settings with Providers.Active
// set to providerID, leaving the original settings untouched. Use it for
// runtime mode-provider overrides so temporary switches never leak into
// persisted global or project documents.
func WithActiveProvider(settings *config.Settings, providerID string) *config.Settings {
	if settings == nil {
		return nil
	}
	norm := config.NormalizeProviderID(providerID)
	if norm == "" {
		return settings
	}
	return settings.WithPinnedActiveProvider(norm)
}

// PruneModelOverrides clears every stale (provider, model) pin in settings,
// validating against settings itself. Use PruneModelOverridesAgainst when
// pruning a project tier whose custom provider definitions and curated
// active-model sets live in the merged (global+project) document.
func PruneModelOverrides(settings *config.Settings) bool {
	return PruneModelOverridesAgainst(settings, settings)
}

// PruneModelOverridesAgainst clears every stale (provider, model) pin in
// target: the four per-mode overrides, the subagent default/research/coding/
// reviewer slots, and the goal evaluator pair. Each pair is validated against
// catalog (falling back to target when catalog is nil) so project-scoped pins
// referencing global custom providers or global curated activeModels are not
// misclassified as stale. target is mutated in place; the caller is responsible
// for persisting if the function returns true.
func PruneModelOverridesAgainst(target, catalog *config.Settings) bool {
	if target == nil || target.Sagittarius == nil {
		return false
	}
	if catalog == nil {
		catalog = target
	}
	changed := false
	if target.Sagittarius.Modes != nil {
		modes := target.Sagittarius.Modes
		for _, mc := range []*config.SagittariusModeConfig{modes.Agent, modes.Plan, modes.Ask, modes.Debug, modes.TeamLead} {
			if pruneModeSlot(catalog, mc) {
				changed = true
			}
		}
	}
	if target.Sagittarius.Subagents != nil {
		sub := target.Sagittarius.Subagents
		for _, cls := range []*config.SagittariusSubagentClass{sub.Research, sub.Coding, sub.Reviewer} {
			if pruneSubagentSlot(catalog, cls) {
				changed = true
			}
		}
		if pruneSubagentConfigSlot(catalog, &sub.Default) {
			changed = true
		}
	}
	if pruneGoalEvaluatorSlot(catalog, target.Sagittarius.Goal) {
		changed = true
	}
	return changed
}

// PruneModeOverrides is kept for existing callers and tests; it prunes every
// stale (provider, model) pin, not just mode overrides.
func PruneModeOverrides(settings *config.Settings) bool {
	return PruneModelOverrides(settings)
}

// prunePair reports whether the (provider, model) pin is stale. An empty
// provider resolves against the active provider at runtime, so it is validated
// against the current active provider (the pre-existing mode-override rule).
func prunePair(settings *config.Settings, providerID, model string) bool {
	if model == "" {
		return false
	}
	provID := config.NormalizeProviderID(providerID)
	if provID == "" {
		provID = config.NormalizeProviderID(settings.ActiveProvider())
		if provID == "" {
			return false
		}
	}
	if !providerKnown(settings, provID) {
		return true
	}
	// Check the model is still in the provider's active set. An empty set
	// means the provider's models are unknown — uncurated, or a local server
	// that was down at discovery — not that the model is gone. Pruning there
	// would silently eat legitimate pins (a local model's whole point is that
	// it is not in a curated cloud list), and a genuinely stale pin already
	// fails loud at launch.
	active := ActiveModelsFor(settings, provID)
	if len(active) == 0 {
		return false
	}
	for _, m := range active {
		if m == model {
			return false
		}
	}
	return true
}

func pruneModeSlot(settings *config.Settings, mc *config.SagittariusModeConfig) bool {
	if mc == nil || mc.Model == "" {
		return false
	}
	if !prunePair(settings, mc.Provider, mc.Model) {
		return false
	}
	mc.Model = ""
	mc.Provider = ""
	return true
}

func pruneSubagentSlot(settings *config.Settings, cls *config.SagittariusSubagentClass) bool {
	if cls == nil || cls.Model == "" {
		return false
	}
	if !prunePair(settings, cls.Provider, cls.Model) {
		return false
	}
	cls.Model = ""
	cls.Provider = ""
	return true
}

func pruneSubagentConfigSlot(settings *config.Settings, cfg *config.SagittariusSubagentConfig) bool {
	if cfg == nil || cfg.Model == "" {
		return false
	}
	if !prunePair(settings, cfg.Provider, cfg.Model) {
		return false
	}
	cfg.Model = ""
	cfg.Provider = ""
	return true
}

func pruneGoalEvaluatorSlot(catalog *config.Settings, goal *config.SagittariusGoalConfig) bool {
	if goal == nil || goal.EvaluatorModel == "" {
		return false
	}
	if !prunePair(catalog, goal.EvaluatorProvider, goal.EvaluatorModel) {
		return false
	}
	goal.EvaluatorModel = ""
	goal.EvaluatorProvider = ""
	return true
}

// SetActiveModels persists the curated active-model set for providerID. Values
// are trimmed, empties dropped, and duplicates removed preserving order. An
// empty result clears the curation (back to the uncurated fallback).
func SetActiveModels(settings *config.Settings, providerID string, models []string) error {
	return SetActiveModelsWithCatalog(settings, settings, providerID, models)
}

// SetActiveModelsWithCatalog persists providerID's curated active-model set on
// target and prunes target's stale pins against catalog (updated with
// providerID's new active set on a shallow copy so catalog is never mutated).
// Use this when editing a project settings document whose sibling providers
// and global curated sets live in docs.Merged().
func SetActiveModelsWithCatalog(target, catalog *config.Settings, providerID string, models []string) error {
	if target == nil {
		return fmt.Errorf("set active models: settings are required")
	}
	id := config.NormalizeProviderID(providerID)
	cfg, err := ensureProviderInstance(target, id)
	if err != nil {
		return err
	}
	seen := make(map[string]struct{}, len(models))
	cleaned := make([]string, 0, len(models))
	for _, m := range models {
		m = strings.TrimSpace(m)
		if m == "" {
			continue
		}
		if _, ok := seen[m]; ok {
			continue
		}
		seen[m] = struct{}{}
		cleaned = append(cleaned, m)
	}
	if len(cleaned) == 0 {
		cfg.ActiveModels = nil
	} else {
		cfg.ActiveModels = cleaned
	}
	if err := setProviderInstance(target, id, cfg); err != nil {
		return err
	}
	pruneCatalog := target
	if catalog != nil && catalog != target {
		pruneCatalog = withProviderActiveModels(catalog, id, cfg.ActiveModels)
	}
	PruneModelOverridesAgainst(target, pruneCatalog)
	return nil
}

// withProviderActiveModels returns a shallow copy of settings with providerID's
// ActiveModels replaced by models, leaving settings untouched.
func withProviderActiveModels(settings *config.Settings, providerID string, models []string) *config.Settings {
	if settings == nil {
		return nil
	}
	cp := *settings
	ps := config.ProvidersSettings{}
	if settings.Providers != nil {
		ps = *settings.Providers
		if len(settings.Providers.Extra) > 0 {
			ps.Extra = make(map[string]json.RawMessage, len(settings.Providers.Extra))
			for k, v := range settings.Providers.Extra {
				ps.Extra[k] = v
			}
		}
	}
	cp.Providers = &ps
	inst := providerInstance(&cp, providerID)
	var updated config.ProviderInstanceConfig
	if inst != nil {
		updated = *inst
	}
	updated.ActiveModels = models
	_ = setProviderInstance(&cp, providerID, &updated)
	return &cp
}

// CuratedActiveModels returns the explicitly-saved active-model set for
// providerID with no fallback. An empty result means the provider has not been
// curated yet (the activation screen checks every discovered model by default).
func CuratedActiveModels(settings *config.Settings, providerID string) []string {
	inst := providerInstance(settings, config.NormalizeProviderID(providerID))
	if inst == nil || len(inst.ActiveModels) == 0 {
		return nil
	}
	out := make([]string, len(inst.ActiveModels))
	copy(out, inst.ActiveModels)
	return out
}

// CoerceModelToCurated keeps a provider's configured model inside its curated
// active set. When the provider has a curated activeModels set and its resolved
// model is not a member, the model is set to the first curated entry. It returns
// true when the model was changed (the caller is responsible for persisting).
// Providers without a curated set are left untouched.
func CoerceModelToCurated(settings *config.Settings, providerID string) (bool, error) {
	id := config.NormalizeProviderID(providerID)
	next, ok := CuratedReplacement(settings, id)
	if !ok {
		return false, nil
	}
	if err := SetProviderModel(settings, id, next); err != nil {
		return false, err
	}
	return true, nil
}

// CuratedReplacement reports the model providerID should switch to because
// its resolved model is outside its curated active set: the first curated
// entry. It only reads settings, so a caller can evaluate the merged view and
// write the result to whichever scope supplied the model. ok is false when no
// change is needed, the provider is uncurated, or its endpoint cannot be
// resolved (a rebuild must not fail over this housekeeping).
func CuratedReplacement(settings *config.Settings, providerID string) (model string, ok bool) {
	id := config.NormalizeProviderID(providerID)
	curated := CuratedActiveModels(settings, id)
	if len(curated) == 0 {
		return "", false
	}
	endpoint, err := ResolveEndpointForProvider(settings, id)
	if err != nil {
		return "", false
	}
	current := strings.TrimSpace(endpoint.Model)
	for _, m := range curated {
		if m == current {
			return "", false
		}
	}
	return curated[0], true
}

// InstanceConfig returns a copy of providerID's instance block in settings, or
// nil when settings has none. Callers use it to ask which settings tier owns a
// provider value without decoding the raw custom-provider blocks themselves.
func InstanceConfig(settings *config.Settings, providerID string) *config.ProviderInstanceConfig {
	inst := providerInstance(settings, config.NormalizeProviderID(providerID))
	if inst == nil {
		return nil
	}
	out := *inst
	return &out
}

// ActiveModelsFor returns the curated active-model set for providerID. When the
// provider has not been curated (no activeModels), it falls back to the single
// configured default model so /models is never empty for a usable provider.
func ActiveModelsFor(settings *config.Settings, providerID string) []string {
	id := config.NormalizeProviderID(providerID)
	inst := providerInstance(settings, id)
	if inst != nil && len(inst.ActiveModels) > 0 {
		out := make([]string, len(inst.ActiveModels))
		copy(out, inst.ActiveModels)
		SortModelIDs(out)
		return out
	}
	// Vertex AI needs a Google Cloud project, so unlike the Gemini default it
	// is not offered in model pickers until the user has configured it.
	if inst == nil && id == string(config.BuiltInGeminiVertex) {
		return nil
	}
	// Gemini Enterprise needs an Engine / App ID before it can answer requests,
	// so hide it from model pickers until configured in settings or env.
	if id == string(config.BuiltInGeminiEnterprise) && !isGeminiEnterpriseConfigured(inst) {
		return nil
	}
	endpoint, err := ResolveEndpointForProvider(settings, id)
	if err != nil {
		return nil
	}
	if endpoint.Model == "" || endpoint.Model == "local-model" {
		return nil
	}
	return []string{endpoint.Model}
}

// InstanceSettingValues returns the currently-set provider instance overrides as
// display strings, keyed by setting name. Unset (nil/empty) fields are omitted.
// It is used by the providers wizard edit sheet to show current values.
func InstanceSettingValues(settings *config.Settings, providerID string) map[string]string {
	out := map[string]string{}
	inst := providerInstance(settings, config.NormalizeProviderID(providerID))
	if inst == nil {
		return out
	}
	if inst.Model != "" {
		out["model"] = inst.Model
	}
	if inst.BaseURL != "" {
		out["baseUrl"] = inst.BaseURL
	}
	if inst.WorkspaceID != "" {
		out["workspaceId"] = inst.WorkspaceID
	}
	if inst.Project != "" {
		out["project"] = inst.Project
	}
	if inst.Location != "" {
		out["location"] = inst.Location
	}
	if inst.Engine != "" {
		out["engine"] = inst.Engine
	}
	if inst.Assistant != "" {
		out["assistant"] = inst.Assistant
	}
	if inst.Collection != "" {
		out["collection"] = inst.Collection
	}
	if inst.DataStores != "" {
		out["dataStores"] = inst.DataStores
	}
	if inst.CredentialsFile != "" {
		out["credentialsFile"] = inst.CredentialsFile
	}
	if inst.WebGrounding != nil {
		out["webGrounding"] = strconv.FormatBool(*inst.WebGrounding)
	}
	if inst.PromptMode != "" {
		out["promptMode"] = string(inst.PromptMode)
	}
	if inst.Personality != "" {
		out["personality"] = inst.Personality
	}
	if inst.ToolCallParsing != "" {
		out["toolCallParsing"] = string(inst.ToolCallParsing)
	}
	if inst.SystemPromptOverride != "" {
		out["systemPromptOverride"] = inst.SystemPromptOverride
	}
	if inst.ReasoningEffort != "" {
		out["reasoningEffort"] = inst.ReasoningEffort
	}
	if inst.ContextLimit != nil {
		out["contextLimit"] = strconv.Itoa(*inst.ContextLimit)
	}
	if inst.Timeout != nil {
		out["timeout"] = strconv.Itoa(*inst.Timeout)
	}
	if inst.ConnectTimeout != nil {
		out["connectTimeout"] = strconv.Itoa(*inst.ConnectTimeout)
	}
	if inst.FirstTokenTimeout != nil {
		out["firstTokenTimeout"] = strconv.Itoa(*inst.FirstTokenTimeout)
	}
	if inst.CompressionThreshold != nil {
		out["compressionThreshold"] = strconv.FormatFloat(*inst.CompressionThreshold, 'g', -1, 64)
	}
	if inst.PreserveFraction != nil {
		out["preserveFraction"] = strconv.FormatFloat(*inst.PreserveFraction, 'g', -1, 64)
	}
	if inst.Temperature != nil {
		out["temperature"] = strconv.FormatFloat(*inst.Temperature, 'g', -1, 64)
	}
	if inst.ToolOutputMaskingProtectionFraction != nil {
		out["toolOutputMaskingProtectionFraction"] = strconv.FormatFloat(*inst.ToolOutputMaskingProtectionFraction, 'g', -1, 64)
	}
	if inst.ToolOutputMaskingPrunableFraction != nil {
		out["toolOutputMaskingPrunableFraction"] = strconv.FormatFloat(*inst.ToolOutputMaskingPrunableFraction, 'g', -1, 64)
	}
	if inst.EnableTools != nil {
		out["enableTools"] = strconv.FormatBool(*inst.EnableTools)
	}
	if inst.ShowThinking != nil {
		out["showThinking"] = strconv.FormatBool(*inst.ShowThinking)
	}
	if inst.UseResponseChaining != nil {
		out["useResponseChaining"] = strconv.FormatBool(*inst.UseResponseChaining)
	}
	if inst.ToolOutputMaskingEnabled != nil {
		out["toolOutputMaskingEnabled"] = strconv.FormatBool(*inst.ToolOutputMaskingEnabled)
	}
	if inst.ToolOutputMaskingProtectLatestTurn != nil {
		out["toolOutputMaskingProtectLatestTurn"] = strconv.FormatBool(*inst.ToolOutputMaskingProtectLatestTurn)
	}
	return out
}

// customDefForProvider returns a pointer to the custom definition for providerID,
// or nil if providerID is a built-in or unknown.
func customDefForProvider(settings *config.Settings, providerID string) *config.CustomProviderDefinition {
	if settings == nil || settings.Providers == nil || settings.Providers.Custom == nil {
		return nil
	}
	if def, ok := settings.Providers.Custom[providerID]; ok {
		return &def
	}
	return nil
}

// ApplyProviderSetting validates key against the provider's wire-format allowlist
// (config.ValidSettingKeysForProvider) and applies the parsed value to the
// provider instance overrides. It returns a descriptive error for unknown keys or
// values that fail to parse for their typed field.
func ApplyProviderSetting(settings *config.Settings, providerID, key, value string) error {
	key = strings.TrimSpace(key)
	value = strings.TrimSpace(value)
	if key == "" {
		return fmt.Errorf("apply provider setting: key is required")
	}
	if settings == nil {
		return fmt.Errorf("apply provider setting: settings are required")
	}

	canonical := config.NormalizeProviderID(providerID)
	allowed := config.ValidSettingKeysForProvider(canonical, customDefForProvider(settings, canonical))
	if len(allowed) == 0 {
		return fmt.Errorf("provider %q exposes no editable settings", providerID)
	}
	if !containsString(allowed, key) {
		return fmt.Errorf("setting %q is not editable for provider %q (allowed: %s)", key, providerID, strings.Join(allowed, ", "))
	}

	cfg, err := ensureProviderInstance(settings, canonical)
	if err != nil {
		return err
	}
	if err := assignInstanceSetting(canonical, cfg, key, value); err != nil {
		return err
	}
	return setProviderInstance(settings, canonical, cfg)
}

func isGeminiEnterpriseConfigured(inst *config.ProviderInstanceConfig) bool {
	if inst != nil && strings.TrimSpace(inst.Engine) != "" {
		return true
	}
	return strings.TrimSpace(os.Getenv(envGeminiEnterpriseEngine)) != "" ||
		strings.TrimSpace(os.Getenv(envGeminiEnterpriseAppID)) != ""
}

func assignInstanceSetting(providerID string, cfg *config.ProviderInstanceConfig, key, value string) error {
	switch key {
	case "model":
		cfg.Model = value
	case "baseUrl":
		cfg.BaseURL = value
	case "workspaceId":
		if err := config.ValidateAnthropicWorkspaceID(value); err != nil {
			return err
		}
		cfg.WorkspaceID = strings.TrimSpace(value)
	case "project":
		if providerID == string(config.BuiltInGeminiEnterprise) {
			if value != "" {
				if err := ValidateEnterpriseSegment("project", value); err != nil {
					return err
				}
			}
		} else if err := ValidateVertexProject(value); err != nil {
			return err
		}
		cfg.Project = value
	case "location":
		if providerID == string(config.BuiltInGeminiEnterprise) {
			if err := ValidateEnterpriseLocation(value); err != nil {
				return err
			}
		} else if err := ValidateVertexLocation(value); err != nil {
			return err
		}
		cfg.Location = value
	case "engine":
		if value != "" {
			if err := ValidateEnterpriseSegment("engine", value); err != nil {
				return err
			}
		}
		cfg.Engine = value
	case "assistant":
		if value != "" {
			if err := ValidateEnterpriseSegment("assistant", value); err != nil {
				return err
			}
		}
		cfg.Assistant = value
	case "collection":
		if value != "" {
			if err := ValidateEnterpriseSegment("collection", value); err != nil {
				return err
			}
		}
		cfg.Collection = value
	case "dataStores":
		if value != "" {
			if _, err := ParseEnterpriseDataStores(value); err != nil {
				return err
			}
		}
		cfg.DataStores = value
	case "webGrounding":
		b, err := parseBool(key, value)
		if err != nil {
			return err
		}
		cfg.WebGrounding = b
	case "credentialsFile":
		path, err := ExpandCredentialsPath(value)
		if err != nil {
			return err
		}
		cfg.CredentialsFile = path
	case "promptMode":
		mode := config.PromptMode(value)
		if mode != config.PromptModeLite && mode != config.PromptModeFull {
			return fmt.Errorf("promptMode must be %q or %q", config.PromptModeLite, config.PromptModeFull)
		}
		cfg.PromptMode = mode
	case "toolCallParsing":
		mode := config.ToolCallParsingMode(value)
		switch mode {
		case config.ToolCallParsingStrict, config.ToolCallParsingLenient, config.ToolCallParsingLoose:
			cfg.ToolCallParsing = mode
		default:
			return fmt.Errorf("toolCallParsing must be strict, lenient, or loose")
		}
	case "systemPromptOverride":
		cfg.SystemPromptOverride = value
	case "personality":
		if !config.KnownPersonality(value) {
			return fmt.Errorf("personality %q is not recognized (want programmer, sysadmin, personal-assistant, or creative-assistant)", value)
		}
		canon, _ := config.CanonicalPersonality(value)
		cfg.Personality = canon
	case "reasoningEffort":
		if !IsValidReasoningLevel(value) {
			return fmt.Errorf("reasoningEffort %q is not a valid level", value)
		}
		cfg.ReasoningEffort = value
	case "contextLimit":
		n, err := parseInt(key, value)
		if err != nil {
			return err
		}
		cfg.ContextLimit = n
		pinned := true
		cfg.ContextLimitUserSet = &pinned
	case "timeout":
		n, err := parseInt(key, value)
		if err != nil {
			return err
		}
		cfg.Timeout = n
	case "connectTimeout":
		n, err := parseNonNegativeInt(key, value)
		if err != nil {
			return err
		}
		cfg.ConnectTimeout = n
	case "firstTokenTimeout":
		n, err := parseNonNegativeInt(key, value)
		if err != nil {
			return err
		}
		cfg.FirstTokenTimeout = n
	case "compressionThreshold":
		f, err := parseFloat(key, value)
		if err != nil {
			return err
		}
		cfg.CompressionThreshold = f
	case "preserveFraction":
		f, err := parseFloat(key, value)
		if err != nil {
			return err
		}
		cfg.PreserveFraction = f
	case "temperature":
		f, err := parseFloat(key, value)
		if err != nil {
			return err
		}
		cfg.Temperature = f
	case "toolOutputMaskingProtectionFraction":
		f, err := parseFloat(key, value)
		if err != nil {
			return err
		}
		cfg.ToolOutputMaskingProtectionFraction = f
	case "toolOutputMaskingPrunableFraction":
		f, err := parseFloat(key, value)
		if err != nil {
			return err
		}
		cfg.ToolOutputMaskingPrunableFraction = f
	case "enableTools":
		b, err := parseBool(key, value)
		if err != nil {
			return err
		}
		cfg.EnableTools = b
	case "showThinking":
		b, err := parseBool(key, value)
		if err != nil {
			return err
		}
		cfg.ShowThinking = b
	case "useResponseChaining":
		b, err := parseBool(key, value)
		if err != nil {
			return err
		}
		cfg.UseResponseChaining = b
	case "toolOutputMaskingEnabled":
		b, err := parseBool(key, value)
		if err != nil {
			return err
		}
		cfg.ToolOutputMaskingEnabled = b
	case "toolOutputMaskingProtectLatestTurn":
		b, err := parseBool(key, value)
		if err != nil {
			return err
		}
		cfg.ToolOutputMaskingProtectLatestTurn = b
	default:
		return fmt.Errorf("apply provider setting: unsupported key %q", key)
	}
	return nil
}

// UpdateCustomProviderDefinition edits a definition-level field (displayName,
// baseUrl, wireFormat, apiKeyEnvVar) on providers.custom.<id>. Instance overrides
// (model, temperature, ...) go through ApplyProviderSetting instead.
func UpdateCustomProviderDefinition(settings *config.Settings, id, field, value string) error {
	id = strings.TrimSpace(id)
	field = strings.TrimSpace(field)
	value = strings.TrimSpace(value)
	if settings == nil || settings.Providers == nil || settings.Providers.Custom == nil {
		return fmt.Errorf("update custom provider: %q not found", id)
	}
	def, ok := settings.Providers.Custom[id]
	if !ok {
		return fmt.Errorf("update custom provider: %q not found", id)
	}
	switch field {
	case "displayName":
		if value == "" {
			value = id
		}
		def.DisplayName = value
	case "baseUrl":
		if value == "" {
			return fmt.Errorf("update custom provider: baseUrl is required")
		}
		if err := ValidateCustomProviderBaseURL(value); err != nil {
			return fmt.Errorf("update custom provider: %w", err)
		}
		def.BaseURL = value
	case "wireFormat":
		wf := config.WireFormat(value)
		if wf != config.WireFormatOpenAIChat && wf != config.WireFormatOpenAIResponses && wf != config.WireFormatAnthropic {
			return fmt.Errorf("wireFormat must be %q, %q, or %q", config.WireFormatOpenAIChat, config.WireFormatOpenAIResponses, config.WireFormatAnthropic)
		}
		def.WireFormat = wf
	case "workspaceId":
		if err := config.ValidateAnthropicWorkspaceID(value); err != nil {
			return fmt.Errorf("update custom provider: %w", err)
		}
		def.WorkspaceID = value
	case "apiKeyEnvVar":
		def.APIKeyEnvVar = value
	case "defaultModel":
		def.DefaultModel = value
	default:
		return fmt.Errorf("update custom provider: unsupported field %q", field)
	}
	settings.Providers.Custom[id] = def
	return nil
}

func parseInt(key, value string) (*int, error) {
	n, err := strconv.Atoi(value)
	if err != nil {
		return nil, fmt.Errorf("%s must be an integer: %w", key, err)
	}
	return &n, nil
}

// parseNonNegativeInt parses a seconds budget where 0 means "disabled" and a
// negative value is a typo, not a request.
func parseNonNegativeInt(key, value string) (*int, error) {
	n, err := parseInt(key, value)
	if err != nil {
		return nil, err
	}
	if *n < 0 {
		return nil, fmt.Errorf("%s must be 0 (disabled) or a positive number of seconds", key)
	}
	return n, nil
}

func parseFloat(key, value string) (*float64, error) {
	f, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return nil, fmt.Errorf("%s must be a number: %w", key, err)
	}
	return &f, nil
}

func parseBool(key, value string) (*bool, error) {
	b, err := strconv.ParseBool(value)
	if err != nil {
		return nil, fmt.Errorf("%s must be true or false: %w", key, err)
	}
	return &b, nil
}

func containsString(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}

// AddCustomProvider registers a user-defined OpenAI-compatible provider.
func AddCustomProvider(settings *config.Settings, id string, def config.CustomProviderDefinition) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("add custom provider: id is required")
	}
	if strings.TrimSpace(def.BaseURL) == "" {
		return fmt.Errorf("add custom provider: baseUrl is required")
	}
	if err := ValidateCustomProviderBaseURL(def.BaseURL); err != nil {
		return fmt.Errorf("add custom provider: %w", err)
	}
	if settings == nil {
		return fmt.Errorf("add custom provider: settings are required")
	}
	if settings.Providers == nil {
		settings.Providers = &config.ProvidersSettings{}
	}
	if _, ok := config.LookupBuiltInProvider(id); ok {
		return fmt.Errorf("add custom provider: id %q conflicts with built-in provider", id)
	}
	if settings.Providers.Custom == nil {
		settings.Providers.Custom = make(map[string]config.CustomProviderDefinition)
	}
	if _, exists := settings.Providers.Custom[id]; exists {
		return fmt.Errorf("add custom provider: %q already exists", id)
	}
	if def.DisplayName == "" {
		def.DisplayName = id
	}
	if def.WireFormat == "" {
		def.WireFormat = config.WireFormatOpenAIChat
	}
	switch def.WireFormat {
	case config.WireFormatOpenAIChat, config.WireFormatOpenAIResponses, config.WireFormatAnthropic:
	default:
		return fmt.Errorf("add custom provider: unsupported wireFormat %q", def.WireFormat)
	}
	if err := config.ValidateAnthropicWorkspaceID(def.WorkspaceID); err != nil {
		return fmt.Errorf("add custom provider: %w", err)
	}
	def.WorkspaceID = strings.TrimSpace(def.WorkspaceID)
	settings.Providers.Custom[id] = def
	return nil
}

// RemoveCustomProvider deletes a custom provider entry and any orphan instance
// overrides block that may exist under providers.Extra[id].
func RemoveCustomProvider(settings *config.Settings, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("remove custom provider: id is required")
	}
	if settings == nil || settings.Providers == nil || settings.Providers.Custom == nil {
		return fmt.Errorf("remove custom provider: %q not found", id)
	}
	if _, ok := settings.Providers.Custom[id]; !ok {
		return fmt.Errorf("remove custom provider: %q not found", id)
	}
	wasActive := settings.Providers.Active == id
	delete(settings.Providers.Custom, id)
	// Legacy preset providers (openai, openai-responses) store their instance
	// config on typed fields instead of Providers.Extra. Clearing them prevents
	// config.MigrateLegacyBuiltins from re-materializing the deleted provider
	// on the next settings reload.
	switch id {
	case string(config.BuiltInOpenAI):
		settings.Providers.OpenAI = nil
	case string(config.BuiltInOpenAIResponses):
		settings.Providers.OpenAIResponses = nil
	}
	if settings.Providers.Extra != nil {
		delete(settings.Providers.Extra, id)
	}
	if wasActive {
		settings.Providers.Active = ""
	}
	PruneModelOverrides(settings)
	if wasActive {
		if pairs := AllActiveModels(settings); len(pairs) > 0 {
			settings.Providers.Active = pairs[0].ProviderID
			if inst := providerInstance(settings, pairs[0].ProviderID); inst == nil || strings.TrimSpace(inst.Model) == "" {
				_ = SetProviderModel(settings, pairs[0].ProviderID, pairs[0].Model)
			}
		}
	}
	return nil
}

func ensureProviderInstance(settings *config.Settings, providerID string) (*config.ProviderInstanceConfig, error) {
	providerID = strings.TrimSpace(providerID)
	if providerID == "" {
		return nil, fmt.Errorf("provider instance: id is required")
	}
	if !providerKnown(settings, providerID) {
		return nil, fmt.Errorf("provider instance: unknown provider %q", providerID)
	}
	if settings.Providers == nil {
		settings.Providers = &config.ProvidersSettings{}
	}
	inst := providerInstance(settings, providerID)
	if inst != nil {
		copy := *inst
		return &copy, nil
	}
	return &config.ProviderInstanceConfig{}, nil
}

func setProviderInstance(settings *config.Settings, providerID string, cfg *config.ProviderInstanceConfig) error {
	if settings.Providers == nil {
		settings.Providers = &config.ProvidersSettings{}
	}
	switch providerID {
	case string(config.BuiltInOpenAI):
		settings.Providers.OpenAI = cfg
	case string(config.BuiltInGeminiAPIKey):
		settings.Providers.GeminiAPIKey = cfg
	case string(config.BuiltInOpenAIResponses):
		settings.Providers.OpenAIResponses = cfg
	default:
		if settings.Providers.Extra == nil {
			settings.Providers.Extra = make(map[string]json.RawMessage)
		}
		raw, err := json.Marshal(cfg)
		if err != nil {
			return fmt.Errorf("marshal provider instance: %w", err)
		}
		settings.Providers.Extra[providerID] = raw
	}
	return nil
}

// SetModelConfig applies a per-model override key/value pair. The value is
// validated and type-coerced for known keys; unknown keys are rejected.
func SetModelConfig(settings *config.Settings, providerID, model, key, value string) error {
	providerID = config.NormalizeProviderID(providerID)
	model = strings.TrimSpace(model)
	key = strings.TrimSpace(key)
	value = strings.TrimSpace(value)
	if providerID == "" || model == "" || key == "" {
		return fmt.Errorf("set model config: provider, model, and key are required")
	}
	cfg, err := ensureProviderInstance(settings, providerID)
	if err != nil {
		return err
	}
	if cfg.Models == nil {
		cfg.Models = make(map[string]config.ProviderModelConfig)
	}
	mc := cfg.Models[model]
	switch key {
	case "temperature":
		f, err := parseFloat(key, value)
		if err != nil {
			return err
		}
		mc.Temperature = f
	case "contextLimit":
		n, err := parseInt(key, value)
		if err != nil {
			return err
		}
		mc.ContextLimit = n
	case "reasoningEffort":
		normalized := strings.ToLower(value)
		if normalized == "" || normalized == "default" || normalized == "adaptive" {
			mc.ReasoningEffort = ""
			break
		}
		if err := validateModelReasoningEffort(settings, providerID, model, value); err != nil {
			return err
		}
		mc.ReasoningEffort = value
	case "showThinking":
		b, err := parseBool(key, value)
		if err != nil {
			return err
		}
		mc.ShowThinking = b
	case "reasoningHistory":
		normalized := strings.ToLower(strings.TrimSpace(value))
		if normalized == "" || normalized == "default" {
			mc.ReasoningHistory = ""
			break
		}
		if !config.IsValidReasoningHistoryPolicy(normalized) {
			return fmt.Errorf("set model config: reasoningHistory %q must be one of: %s",
				value, strings.Join(config.ValidReasoningHistoryPolicies, ", "))
		}
		mc.ReasoningHistory = normalized
	case "thinkingBudgetTokens":
		n, err := parseInt(key, value)
		if err != nil {
			return err
		}
		if n != nil && *n < 0 {
			return fmt.Errorf("set model config: %s must not be negative", key)
		}
		mc.ThinkingBudgetTokens = n
	case "hardThinkingBudget":
		b, err := parseBool(key, value)
		if err != nil {
			return err
		}
		mc.HardThinkingBudget = b
	default:
		return fmt.Errorf("set model config: unsupported key %q", key)
	}
	cfg.Models[model] = mc
	return setProviderInstance(settings, providerID, cfg)
}

// validateModelReasoningEffort rejects a level outside the model's known
// options when discovery/static rules provide them; otherwise falls back to
// the generic cross-family allowlist.
func validateModelReasoningEffort(settings *config.Settings, providerID, model, level string) error {
	efforts, _, mandatory, known := config.ModelReasoningOptions(settings, providerID, model)
	if level == "none" || level == "off" {
		if mandatory {
			return fmt.Errorf("reasoningEffort %q is not allowed: reasoning is mandatory for %s", level, model)
		}
		return nil
	}
	if known && len(efforts) > 0 {
		if !slices.Contains(efforts, level) {
			return fmt.Errorf("reasoningEffort %q is not valid for %s; expected one of: %s",
				level, model, strings.Join(efforts, ", "))
		}
		return nil
	}
	if !IsValidReasoningLevel(level) {
		return fmt.Errorf("reasoningEffort %q is not a valid level", level)
	}
	return nil
}

// SetModelReasoningEffort persists providers.<id>.models.<model>.reasoningEffort.
func SetModelReasoningEffort(settings *config.Settings, providerID, model, level string) error {
	level = strings.TrimSpace(level)
	if level == "" {
		return fmt.Errorf("set model reasoning effort: level is required")
	}
	return SetModelConfig(settings, providerID, model, "reasoningEffort", level)
}

// ClearModelConfig removes a per-model override for the given key. The model
// entry itself is removed when all its fields are empty after the clear.
func ClearModelConfig(settings *config.Settings, providerID, model, key string) error {
	providerID = config.NormalizeProviderID(providerID)
	model = strings.TrimSpace(model)
	key = strings.TrimSpace(key)
	inst := providerInstance(settings, providerID)
	if inst == nil || inst.Models == nil {
		return nil // nothing to clear
	}
	mc, ok := inst.Models[model]
	if !ok {
		return nil
	}
	switch key {
	case "temperature":
		mc.Temperature = nil
	case "contextLimit":
		mc.ContextLimit = nil
	case "reasoningEffort":
		mc.ReasoningEffort = ""
	case "showThinking":
		mc.ShowThinking = nil
	case "reasoningHistory":
		mc.ReasoningHistory = ""
	case "thinkingBudgetTokens":
		mc.ThinkingBudgetTokens = nil
	case "hardThinkingBudget":
		mc.HardThinkingBudget = nil
	}
	cfg, err := ensureProviderInstance(settings, providerID)
	if err != nil {
		return err
	}
	if cfg.Models == nil {
		cfg.Models = make(map[string]config.ProviderModelConfig)
	}
	if mc.IsEmpty() {
		delete(cfg.Models, model)
	} else {
		cfg.Models[model] = mc
	}
	return setProviderInstance(settings, providerID, cfg)
}

// ModelConfigValues returns the current per-model override values for display.
func ModelConfigValues(settings *config.Settings, providerID, model string) map[string]string {
	out := map[string]string{}
	inst := providerInstance(settings, config.NormalizeProviderID(providerID))
	if inst == nil {
		return out
	}
	mc, ok := config.LookupModelConfig(inst, model)
	if !ok {
		return out
	}
	if mc.Temperature != nil {
		out["temperature"] = strconv.FormatFloat(*mc.Temperature, 'g', -1, 64)
	}
	if mc.ContextLimit != nil {
		out["contextLimit"] = strconv.Itoa(*mc.ContextLimit)
	}
	if mc.ReasoningEffort != "" {
		out["reasoningEffort"] = mc.ReasoningEffort
	}
	if mc.ShowThinking != nil {
		out["showThinking"] = strconv.FormatBool(*mc.ShowThinking)
	}
	if mc.ReasoningHistory != "" {
		out["reasoningHistory"] = mc.ReasoningHistory
	}
	if mc.ThinkingBudgetTokens != nil {
		out["thinkingBudgetTokens"] = strconv.Itoa(*mc.ThinkingBudgetTokens)
	}
	if mc.HardThinkingBudget != nil {
		out["hardThinkingBudget"] = strconv.FormatBool(*mc.HardThinkingBudget)
	}
	return out
}

// SetProviderReasoningEffort persists reasoningEffort for providerID.
func SetProviderReasoningEffort(settings *config.Settings, providerID, level string) error {
	level = strings.TrimSpace(level)
	if level == "" {
		return fmt.Errorf("set provider reasoning effort: level is required")
	}
	if !IsValidReasoningLevel(level) {
		return fmt.Errorf("set provider reasoning effort: unknown level %q", level)
	}
	if settings == nil {
		return fmt.Errorf("set provider reasoning effort: settings are required")
	}
	cfg, err := ensureProviderInstance(settings, providerID)
	if err != nil {
		return err
	}
	cfg.ReasoningEffort = level
	return setProviderInstance(settings, providerID, cfg)
}

// SetProviderReasoningHistory persists reasoningHistory for providerID.
func SetProviderReasoningHistory(settings *config.Settings, providerID, policy string) error {
	policy = strings.ToLower(strings.TrimSpace(policy))
	if !config.IsValidReasoningHistoryPolicy(policy) {
		return fmt.Errorf("reasoningHistory %q must be one of: %s",
			policy, strings.Join(config.ValidReasoningHistoryPolicies, ", "))
	}
	if settings == nil {
		return fmt.Errorf("set provider reasoning history: settings are required")
	}
	cfg, err := ensureProviderInstance(settings, providerID)
	if err != nil {
		return err
	}
	cfg.ReasoningHistory = policy
	return setProviderInstance(settings, providerID, cfg)
}

// ClearProviderReasoningHistory removes reasoningHistory for providerID.
func ClearProviderReasoningHistory(settings *config.Settings, providerID string) error {
	if settings == nil {
		return nil
	}
	inst := providerInstance(settings, config.NormalizeProviderID(providerID))
	if inst == nil {
		return nil
	}
	cfg, err := ensureProviderInstance(settings, providerID)
	if err != nil {
		return err
	}
	cfg.ReasoningHistory = ""
	return setProviderInstance(settings, providerID, cfg)
}

// EffectiveProviderSummary describes the active provider for slash commands.
type EffectiveProviderSummary struct {
	ProviderID      string
	DisplayName     string
	WireFormat      config.WireFormat
	ReasoningEffort string
}

// EffectiveProvider returns metadata for the active provider.
func EffectiveProvider(settings *config.Settings) (EffectiveProviderSummary, error) {
	if settings == nil {
		return EffectiveProviderSummary{}, fmt.Errorf("effective provider: settings are required")
	}
	endpoint, err := ResolveEndpointConfig(settings)
	if err != nil {
		return EffectiveProviderSummary{}, err
	}
	summary := EffectiveProviderSummary{
		ProviderID:      endpoint.ProviderID,
		WireFormat:      endpoint.WireFormat,
		ReasoningEffort: endpoint.ReasoningEffort,
	}
	if def, ok := config.LookupBuiltInProvider(endpoint.ProviderID); ok {
		summary.DisplayName = def.DisplayName
	} else if settings.Providers != nil {
		if custom, ok := settings.Providers.Custom[endpoint.ProviderID]; ok {
			summary.DisplayName = custom.DisplayName
			if summary.DisplayName == "" {
				summary.DisplayName = endpoint.ProviderID
			}
		}
	}
	if summary.DisplayName == "" {
		summary.DisplayName = endpoint.ProviderID
	}
	return summary, nil
}
