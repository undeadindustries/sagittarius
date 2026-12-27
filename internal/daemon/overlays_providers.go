package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/ui/providersdialog"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

func (s *Server) handleProvidersList(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SessionIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}

	// Pre-warm offline keychain probes outside opMu so slow keychain lookups
	// never block concurrent session operations.
	ms.app.WarmCredentialCache()

	ms.opMu.Lock()
	defer ms.opMu.Unlock()

	return buildProvidersListResult(ms, ms.app.ProviderDialogDeps()), nil
}

func buildProvidersListResult(ms *managedSession, deps providersdialog.Deps) protocol.ProvidersListResult {
	projAvail := deps.ProjectAvailable()
	entries := deps.ListProviders()
	items := make([]protocol.ProviderItem, 0, len(entries))
	for _, e := range entries {
		var projSettings map[string]string
		var projActiveModels []string
		if projAvail {
			projSettings = deps.ProviderSettings(e.ID, config.ScopeProject)
			projActiveModels = deps.ProjectActiveModels(e.ID)
		}
		var customDef *protocol.CustomProviderFields
		if e.IsCustom && ms != nil && ms.eng != nil && ms.eng.Docs != nil && ms.eng.Docs.Merged() != nil {
			if merged := ms.eng.Docs.Merged(); merged.Providers != nil {
				if def, ok := merged.Providers.Custom[e.ID]; ok {
					customDef = &protocol.CustomProviderFields{
						DisplayName:  def.DisplayName,
						BaseURL:      def.BaseURL,
						APIKeyEnvVar: def.APIKeyEnvVar,
						WireFormat:   string(def.WireFormat),
						WorkspaceID:  def.WorkspaceID,
					}
				}
			}
		}
		items = append(items, protocol.ProviderItem{
			ID:                   e.ID,
			DisplayID:            e.DisplayID,
			DisplayName:          e.DisplayName,
			WireFormat:           string(e.WireFormat),
			IsCustom:             e.IsCustom,
			IsActive:             e.IsActive,
			Configured:           e.Configured,
			Model:                e.Model,
			CurrentModel:         deps.CurrentModel(e.ID),
			CredentialStatus:     e.CredentialStatus,
			ValidSettingKeys:     deps.ValidSettingKeys(e.ID),
			EffectiveSettings:    deps.EffectiveProviderSettings(e.ID),
			GlobalSettings:       deps.ProviderSettings(e.ID, config.ScopeGlobal),
			ProjectSettings:      projSettings,
			ActiveModels:         deps.ActiveModels(e.ID),
			GlobalActiveModels:   deps.GlobalActiveModels(e.ID),
			ProjectActiveModels:  projActiveModels,
			SystemPromptPresetID: deps.SystemPromptPresetID(e.ID),
			CustomDef:            customDef,
		})
	}

	presets := make([]protocol.ProviderPresetItem, 0, len(config.ProviderPresets))
	for _, p := range config.ProviderPresets {
		presets = append(presets, protocol.ProviderPresetItem{
			ID:                  p.ID,
			DisplayName:         p.DisplayName,
			BaseURL:             p.BaseURL,
			APIKeyEnvVar:        p.APIKeyEnvVar,
			WireFormat:          string(p.WireFormat),
			DefaultModel:        p.DefaultModel,
			DefaultContextLimit: p.DefaultContextLimit,
			Note:                p.Note,
		})
	}

	return protocol.ProvidersListResult{
		ActiveProviderID: deps.ActiveProviderID(),
		ProjectAvailable: projAvail,
		Providers:        items,
		Presets:          presets,
	}
}

func (s *Server) handleProvidersSwitch(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ProvidersSwitchParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := s.team.CheckHumanMutationAllowed(ms); err != nil {
		return nil, err
	}
	deps := ms.app.ProviderDialogDeps()
	scope, err := resolveEffectiveScope(in.Scope, deps.ProjectAvailable())
	if err != nil {
		return nil, err
	}
	if err := ms.withIdleOp(func() error {
		return deps.SwitchProvider(ctx, in.ProviderID, scope)
	}); err != nil {
		return nil, err
	}
	return ms.statusSnapshot(), nil
}

func (s *Server) handleProvidersSaveCustom(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ProvidersSaveCustomParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := s.team.CheckHumanMutationAllowed(ms); err != nil {
		return nil, err
	}
	deps := ms.app.ProviderDialogDeps()
	scope := config.ScopeGlobal
	if strings.TrimSpace(in.Scope) != "" {
		var sErr error
		scope, sErr = resolveEffectiveScope(in.Scope, deps.ProjectAvailable())
		if sErr != nil {
			return nil, sErr
		}
	}
	id := strings.TrimSpace(in.ProviderID)

	var docs *config.Documents
	if ms.eng != nil {
		docs = ms.eng.Docs
	}
	var activated bool
	if err := ms.withIdleOp(func() error {
		prevActive := strings.TrimSpace(deps.ActiveProviderID())
		if in.IsNew {
			if id == "" {
				id = deps.GenerateProviderID(in.BaseURL)
			}
			wf := config.WireFormat(strings.TrimSpace(in.WireFormat))
			if wf == "" {
				wf = config.WireFormatOpenAIChat
			}
			var ctxLimPtr *int
			if in.DefaultContextLimit > 0 {
				lim := in.DefaultContextLimit
				ctxLimPtr = &lim
			}
			def := config.CustomProviderDefinition{
				DisplayName:         strings.TrimSpace(in.DisplayName),
				BaseURL:             strings.TrimSpace(in.BaseURL),
				APIKeyEnvVar:        strings.TrimSpace(derefString(in.APIKeyEnvVar)),
				WireFormat:          wf,
				DefaultModel:        strings.TrimSpace(in.DefaultModel),
				DefaultContextLimit: ctxLimPtr,
				WorkspaceID:         strings.TrimSpace(derefString(in.WorkspaceID)),
			}
			if err := deps.AddCustomProvider(ctx, id, def, in.APIKey); err != nil {
				return err
			}
			if in.Activate {
				var aErr error
				activated, aErr = activateSavedProvider(ctx, docs, deps, id, prevActive, scope)
				return aErr
			}
			// Auto-activate only when configuring the very first provider.
			if prevActive == "" && def.DefaultModel != "" {
				_, _ = activateSavedProvider(ctx, docs, deps, id, prevActive, config.ScopeGlobal)
			}
			return nil
		}
		if id == "" {
			return &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "providerId is required"}
		}
		for _, u := range customDefinitionUpdates(in) {
			if uErr := deps.UpdateCustomDefinition(ctx, id, u.field, u.value); uErr != nil {
				return fmt.Errorf("update custom provider %q %s: %w", id, u.field, uErr)
			}
		}
		if strings.TrimSpace(in.APIKey) != "" {
			if kErr := deps.SetAPIKey(ctx, id, in.APIKey); kErr != nil {
				return kErr
			}
		}
		if in.Activate {
			var aErr error
			activated, aErr = activateSavedProvider(ctx, docs, deps, id, prevActive, scope)
			return aErr
		}
		return nil
	}); err != nil {
		return nil, err
	}
	res := protocol.ProvidersSaveCustomResult{ProviderID: id}
	if activated {
		st := ms.statusSnapshot()
		res.Status = &st
	}
	return res, nil
}

// activateSavedProvider switches the active provider to id in scope and reports
// whether id became active. SwitchProvider persists providers.active before
// RebuildRunner validates credentials and constructs the generator, so any
// failure rolls back providers.active to prevActive rather than leaving
// settings.json pointed at an unbuildable provider. When activation fails only
// because no API key is configured yet (credentials.ErrAPIKeyMissing), the
// rollback succeeds without failing providers/save_custom so newly added
// preset/custom definitions open cleanly in Configure ready for key entry.
func activateSavedProvider(
	ctx context.Context,
	docs *config.Documents,
	deps providersdialog.Deps,
	id, prevActive string,
	scope config.SettingScope,
) (bool, error) {
	prevGlobalActive := settingsActiveRaw(docs, config.ScopeGlobal)
	prevProjectActive := settingsActiveRaw(docs, config.ScopeProject)

	err := deps.SwitchProvider(ctx, id, scope)
	if err == nil {
		return true, nil
	}

	restoreSavedActiveProvider(ctx, docs, deps, id, prevActive, prevGlobalActive, prevProjectActive, scope)
	if errors.Is(err, credentials.ErrAPIKeyMissing) {
		return false, nil
	}
	return false, fmt.Errorf("activate provider %q: %w", id, err)
}

func restoreSavedActiveProvider(
	ctx context.Context,
	docs *config.Documents,
	deps providersdialog.Deps,
	failedID, prevActive, prevGlobalActive, prevProjectActive string,
	scope config.SettingScope,
) {
	if docs != nil {
		if docs.ProjectAvailable() && settingsActiveRaw(docs, config.ScopeProject) != prevProjectActive {
			// Best-effort rollback of project providers.active written before RebuildRunner failed.
			_ = docs.MutateProject(func(project, _ *config.Settings) error {
				restoreSettingsActiveField(project, prevProjectActive)
				return nil
			})
		}
		if settingsActiveRaw(docs, config.ScopeGlobal) != prevGlobalActive {
			// Best-effort rollback of global providers.active written before RebuildRunner failed.
			_ = docs.MutateGlobal(func(global *config.Settings) error {
				restoreSettingsActiveField(global, prevGlobalActive)
				return nil
			})
		}
	}

	normPrev := config.NormalizeProviderID(prevActive)
	if normPrev != "" && normPrev != config.NormalizeProviderID(failedID) {
		restoreScope := scope
		if docs != nil {
			if strings.TrimSpace(prevProjectActive) != "" {
				restoreScope = config.ScopeProject
			} else {
				restoreScope = config.ScopeGlobal
			}
		}
		// Best-effort switch back so App.baseProviderID and the live runner match prevActive.
		_ = deps.SwitchProvider(ctx, prevActive, restoreScope)
	}
}

func settingsActiveRaw(docs *config.Documents, scope config.SettingScope) string {
	if docs == nil {
		return ""
	}
	var s *config.Settings
	if scope == config.ScopeProject {
		s = docs.ProjectSnapshot()
	} else {
		s = docs.GlobalSnapshot()
	}
	if s == nil || s.Providers == nil {
		return ""
	}
	return s.Providers.Active
}

func restoreSettingsActiveField(s *config.Settings, active string) {
	if s == nil {
		return
	}
	if active == "" {
		if s.Providers == nil {
			return
		}
		s.Providers.Active = ""
		if s.Providers.OpenAI == nil &&
			s.Providers.GeminiAPIKey == nil &&
			s.Providers.OpenAIResponses == nil &&
			len(s.Providers.Extra) == 0 &&
			len(s.Providers.Custom) == 0 {
			s.Providers = nil
		}
		return
	}
	if s.Providers == nil {
		s.Providers = &config.ProvidersSettings{}
	}
	s.Providers.Active = active
}

// customDefinitionUpdate is one field write against a custom provider definition.
type customDefinitionUpdate struct {
	field string
	value string
}

// customDefinitionUpdates turns a providers/save_custom update request into the
// ordered field writes to apply. Required or self-defaulting fields
// (displayName, baseUrl, wireFormat, defaultModel) are skipped when blank so a
// partial request cannot wipe them. The clearable pointer fields (apiKeyEnvVar,
// workspaceId) are skipped only when absent; an explicit "" is forwarded so
// provider.UpdateCustomProviderDefinition clears the stored value.
func customDefinitionUpdates(in protocol.ProvidersSaveCustomParams) []customDefinitionUpdate {
	var out []customDefinitionUpdate
	skipBlank := func(field, value string) {
		if strings.TrimSpace(value) != "" {
			out = append(out, customDefinitionUpdate{field: field, value: value})
		}
	}
	skipAbsent := func(field string, value *string) {
		if value != nil {
			out = append(out, customDefinitionUpdate{field: field, value: *value})
		}
	}
	skipBlank("displayName", in.DisplayName)
	skipBlank("baseUrl", in.BaseURL)
	skipAbsent("apiKeyEnvVar", in.APIKeyEnvVar)
	skipBlank("wireFormat", in.WireFormat)
	skipBlank("defaultModel", in.DefaultModel)
	skipAbsent("workspaceId", in.WorkspaceID)
	return out
}

// derefString reads a clearable protocol pointer field where nil and "" mean
// the same thing (a brand-new definition has nothing to preserve).
func derefString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func (s *Server) handleProvidersRemoveCustom(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ProvidersRemoveCustomParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := ms.withIdleOp(func() error {
		return ms.app.ProviderDialogDeps().RemoveCustomProvider(ctx, in.ProviderID)
	}); err != nil {
		return nil, err
	}
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleProvidersSecret(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ProvidersSecretParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := s.team.CheckHumanMutationAllowed(ms); err != nil {
		return nil, err
	}
	deps := ms.app.ProviderDialogDeps()
	var info string
	if err := ms.withIdleOp(func() error {
		switch strings.ToLower(strings.TrimSpace(in.Kind)) {
		case "", "apikey", "api_key":
			if in.Clear {
				// SetAPIKey deletes the stored key when given "".
				return deps.SetAPIKey(ctx, in.ProviderID, "")
			}
			// Reject blank values instead of letting them clear the key: an
			// empty field submitted by accident must not erase a credential.
			if strings.TrimSpace(in.Value) == "" {
				return &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "API key cannot be empty; use clear to remove the stored key"}
			}
			return deps.SetAPIKey(ctx, in.ProviderID, in.Value)
		case "serviceaccount", "service_account":
			if in.Clear {
				return deps.ClearServiceAccountKey(ctx, in.ProviderID)
			}
			var sErr error
			info, sErr = deps.SetServiceAccountKey(ctx, in.ProviderID, in.Value)
			return sErr
		default:
			return &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: fmt.Sprintf("unknown secret kind %q", in.Kind)}
		}
	}); err != nil {
		return nil, err
	}
	return protocol.OKResult{OK: true, Info: info}, nil
}

func (s *Server) handleProvidersSetting(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ProvidersSettingParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := s.team.CheckHumanMutationAllowed(ms); err != nil {
		return nil, err
	}
	deps := ms.app.ProviderDialogDeps()
	defaultScope := config.ScopeGlobal
	if strings.TrimSpace(in.Scope) != "" {
		var sErr error
		defaultScope, sErr = resolveEffectiveScope(in.Scope, deps.ProjectAvailable())
		if sErr != nil {
			return nil, sErr
		}
	}
	var info string
	if err := ms.withIdleOp(func() error {
		switch {
		case in.ResetAll:
			return deps.ResetSettings(ctx, in.ProviderID, defaultScope)
		case strings.TrimSpace(in.SystemPromptPreset) != "":
			var pErr error
			info, pErr = deps.ApplySystemPromptPreset(ctx, in.ProviderID, in.SystemPromptPreset, defaultScope)
			return pErr
		case in.Clear:
			return deps.ClearSetting(ctx, in.ProviderID, in.Key, defaultScope)
		case in.Key == "model":
			return deps.SetModel(ctx, in.ProviderID, in.Value, defaultScope)
		default:
			return deps.ApplySetting(ctx, in.ProviderID, in.Key, in.Value, defaultScope)
		}
	}); err != nil {
		return nil, err
	}
	return protocol.OKResult{OK: true, Info: info}, nil
}

func (s *Server) handleProvidersDiscover(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ProvidersIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	deps := ms.app.ProviderDialogDeps()
	models, err := deps.DiscoverModels(ctx, in.ProviderID)
	if err != nil {
		return nil, err
	}
	ms.opMu.Lock()
	active := deps.ActiveModels(in.ProviderID)
	cur := deps.CurrentModel(in.ProviderID)
	ms.opMu.Unlock()
	return protocol.ProvidersDiscoverResult{
		Models:       models,
		ActiveModels: active,
		CurrentModel: cur,
	}, nil
}

func (s *Server) handleProvidersCurate(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ProvidersCurateParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := s.team.CheckHumanMutationAllowed(ms); err != nil {
		return nil, err
	}
	deps := ms.app.ProviderDialogDeps()
	scope := config.ScopeGlobal
	if strings.TrimSpace(in.Scope) != "" {
		var sErr error
		scope, sErr = resolveEffectiveScope(in.Scope, deps.ProjectAvailable())
		if sErr != nil {
			return nil, sErr
		}
	}
	cleaned := cleanCuratedModels(in.Models)
	if scope == config.ScopeGlobal && len(cleaned) == 0 {
		return nil, &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInvalidParams,
			Message: "select at least one model before saving",
		}
	}
	var docs *config.Documents
	if ms.eng != nil {
		docs = ms.eng.Docs
	}
	var coercedModel string
	if err := ms.withIdleOp(func() error {
		if err := deps.SetActiveModels(ctx, in.ProviderID, cleaned, scope); err != nil {
			return err
		}
		eff := deps.ActiveModels(in.ProviderID)
		if len(eff) == 0 {
			return nil
		}
		activeID := strings.TrimSpace(deps.ActiveProviderID())
		if activeID == "" {
			if err := deps.SetModel(ctx, in.ProviderID, eff[0], scope); err != nil {
				return err
			}
			activated, aErr := activateSavedProvider(ctx, docs, deps, in.ProviderID, "", scope)
			if aErr != nil {
				return aErr
			}
			if activated {
				coercedModel = eff[0]
			}
			return nil
		}
		if config.NormalizeProviderID(in.ProviderID) == config.NormalizeProviderID(activeID) &&
			!slices.Contains(eff, deps.CurrentModel(in.ProviderID)) {
			if err := deps.SetModel(ctx, in.ProviderID, eff[0], scope); err != nil {
				return err
			}
			coercedModel = eff[0]
		}
		return nil
	}); err != nil {
		return nil, err
	}
	res := protocol.ProvidersCurateResult{
		OK:           true,
		CoercedModel: coercedModel,
	}
	if coercedModel != "" {
		st := ms.emitCurrentStatus()
		res.Status = &st
	}
	return res, nil
}

func cleanCuratedModels(models []string) []string {
	if len(models) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(models))
	out := make([]string, 0, len(models))
	for _, raw := range models {
		m := strings.TrimSpace(raw)
		if m == "" {
			continue
		}
		if _, dup := seen[m]; dup {
			continue
		}
		seen[m] = struct{}{}
		out = append(out, m)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (s *Server) handleProvidersTest(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ProvidersIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	summary, err := ms.app.ProviderDialogDeps().TestConnection(ctx, in.ProviderID)
	if err != nil {
		return nil, err
	}
	return protocol.ProvidersTestResult{Summary: summary}, nil
}

func (s *Server) handleOnboardingPrepare(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.OnboardingPrepareParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	deps := ms.app.OnboardingDialogDeps()
	var providerID string
	if err := ms.withIdleOp(func() error {
		var pErr error
		switch strings.ToLower(strings.TrimSpace(in.Kind)) {
		case "gemini", "gemini-apikey":
			providerID, pErr = deps.PrepareGemini(ctx, in.APIKey)
		case "vertex", "gemini-vertex":
			providerID, pErr = deps.PrepareVertex(ctx, in.ServiceAccountJSON, in.Project)
		case "enterprise", "gemini-enterprise", "agentspace":
			providerID, pErr = deps.PrepareGeminiEnterprise(ctx, in.Project, in.Location, in.Engine)
		case "preset":
			providerID, pErr = deps.PreparePreset(ctx, in.PresetID, in.APIKey)
		case "custom":
			providerID, pErr = deps.PrepareCustom(ctx, in.BaseURL, in.APIKey)
		default:
			return &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: fmt.Sprintf("unknown onboarding kind %q", in.Kind)}
		}
		return pErr
	}); err != nil {
		return nil, err
	}
	return protocol.OnboardingPrepareResult{ProviderID: providerID}, nil
}

func (s *Server) handleOnboardingComplete(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.OnboardingCompleteParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := s.team.CheckHumanMutationAllowed(ms); err != nil {
		return nil, err
	}
	if err := ms.withIdleOp(func() error {
		return ms.app.OnboardingDialogDeps().CompleteSetup(ctx, in.ProviderID, in.Model)
	}); err != nil {
		return nil, err
	}
	return ms.Handle(), nil
}
