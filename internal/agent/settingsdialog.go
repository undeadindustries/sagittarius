package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/goal"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/ui/settingsdialog"
)

const braveAPIKeySetting = config.BraveAPIKeySettingKey

// SettingsDialogDeps returns the side-effect adapter the /settings browser uses.
func (a *App) SettingsDialogDeps() settingsdialog.Deps {
	return &settingsDialogDeps{baseDialogDeps{app: a}}
}

type settingsDialogDeps struct{ baseDialogDeps }

func (d *settingsDialogDeps) docs() *config.Documents { return d.app.docs }

// ListSettings returns the curated settings list with values drawn from the
// given scope (not merged). DefinedHere is true when the key exists in that
// scope's file; MergedValue is the other-scope raw value when inherited.
func (d *settingsDialogDeps) ListSettings(scope config.SettingScope) []settingsdialog.SettingEntry {
	return listSettings(d.docs(), scope)
}

// SecretStatus describes a credential row without returning the secret. The
// settings dialog calls this from a background command, because reading the OS
// keychain can block for seconds.
func (d *settingsDialogDeps) SecretStatus(ctx context.Context, key string) (string, error) {
	if key != braveAPIKeySetting {
		return "", fmt.Errorf("unknown secret key %q", key)
	}
	status, err := credentials.BraveAPIKeyStatus(ctx)
	return describeBraveKey(status, err), err
}

// describeBraveKey renders a key's provenance. The environment variable wins at
// resolution, so a stored key it shadows has to say so — otherwise editing the
// row here would appear to do nothing.
//
// A failed store read must not render as "not set": a locked or absent keyring
// is a different problem from an unconfigured key, and reporting absence would
// invite the user to re-enter a key that is already there. An env var is
// authoritative on its own, so it still answers even when the store is unreadable.
func describeBraveKey(status credentials.BraveKeyStatus, err error) string {
	switch {
	case status.EnvSet && err != nil:
		return "set via " + credentials.EnvBraveAPIKey + " (env wins; stored key unreadable)"
	case status.EnvSet && status.Stored:
		return "set via " + credentials.EnvBraveAPIKey + " (env wins; a stored key is ignored)"
	case status.EnvSet:
		return "set via " + credentials.EnvBraveAPIKey
	case err != nil:
		return "unknown (secure storage unreadable)"
	case status.Stored:
		return "stored securely"
	default:
		return "not set"
	}
}

func listSettings(docs *config.Documents, scope config.SettingScope) []settingsdialog.SettingEntry {
	if docs == nil {
		return nil
	}
	global := docs.GlobalSnapshot()
	project := docs.ProjectSnapshot()
	scopeSettings := global
	if scope == config.ScopeProject {
		scopeSettings = project
	}
	if global == nil {
		global = &config.Settings{}
	}

	activeProvID := config.ActiveProviderIDForSettings(docs)
	schema := config.SettingsSchema(docs)
	entries := make([]settingsdialog.SettingEntry, 0, len(schema))
	for _, desc := range schema {
		entry := settingsdialog.SettingEntry{
			Key:          desc.Key,
			Label:        desc.Label,
			Description:  desc.Description,
			DefaultValue: desc.DefaultValue,
			Kind:         desc.Kind,
			Choices:      desc.Choices,
			ReadOnly:     desc.ReadOnly,
			GlobalOnly:   desc.GlobalOnly,
			Surface:      desc.Surface,
		}
		if desc.Kind == settingsdialog.KindHeader {
			entries = append(entries, entry)
			continue
		}
		if desc.Kind == settingsdialog.KindSecret {
			if desc.GlobalOnly && scope == config.ScopeProject {
				entry.ReadOnly = true
			}
			entries = append(entries, entry)
			continue
		}
		if desc.Key == config.ProjectDirSettingKey {
			wsKey := docs.WorkspaceKey()
			globalVal := global.GetPaths().ProjectDir
			overrideVal, hasOverride := global.ProjectDirOverride(wsKey)
			if scope == config.ScopeProject {
				if hasOverride {
					entry.Value = overrideVal
					entry.DefinedHere = true
					entry.Inherited = false
					entry.MergedValue = overrideVal
				} else {
					entry.Value = ""
					entry.DefinedHere = false
					entry.Inherited = true
					entry.MergedValue = config.ResolveProjectDirName(global, wsKey)
				}
			} else {
				if globalVal != "" {
					entry.Value = globalVal
					entry.DefinedHere = true
				}
				switch {
				case hasOverride:
					entry.MergedValue = overrideVal
				case globalVal != "":
					entry.MergedValue = globalVal
				}
				entry.Inherited = entry.Value == "" && entry.MergedValue != ""
			}
			entries = append(entries, entry)
			continue
		}
		if desc.GlobalOnly && scope == config.ScopeProject {
			entry.ReadOnly = true
			if docs.IsDefined(config.ScopeGlobal, desc.Key) {
				entry.MergedValue = readSettingScopeValue(global, activeProvID, desc.Key)
				entry.Inherited = entry.MergedValue != ""
			}
			entries = append(entries, entry)
			continue
		}
		entry.DefinedHere = docs.IsDefined(scope, desc.Key)
		if entry.DefinedHere {
			entry.Value = readSettingScopeValue(scopeSettings, activeProvID, desc.Key)
		}
		switch {
		case !desc.GlobalOnly && docs.IsDefined(config.ScopeProject, desc.Key):
			entry.MergedValue = readSettingScopeValue(project, activeProvID, desc.Key)
		case docs.IsDefined(config.ScopeGlobal, desc.Key):
			entry.MergedValue = readSettingScopeValue(global, activeProvID, desc.Key)
		}
		entry.Inherited = entry.Value == "" && entry.MergedValue != ""
		entries = append(entries, entry)
	}
	return entries
}

func readSettingScopeValue(s *config.Settings, activeProviderID, key string) string {
	if s == nil {
		return ""
	}
	switch key {
	case config.GlobalDirSettingKey:
		if gd := s.GetPaths().GlobalDir; gd != "" {
			return config.FormatGlobalDirDisplay(gd)
		}
		return ""
	case config.ProjectDirSettingKey:
		return s.GetPaths().ProjectDir
	case "sagittarius.maxToolRounds":
		return sagMaxRounds(s)
	case "sagittarius.modelSwitchConfirm":
		if sag := sagOf(s); sag != nil {
			return fmtPtrBool(sag.ModelSwitchConfirm)
		}
		return ""
	case "sagittarius.modelSwitchConfirmTokens":
		if sag := sagOf(s); sag != nil {
			return fmtPtrInt(sag.ModelSwitchConfirmTokens)
		}
		return ""
	case "sagittarius.contextLimitPreferDiscovered":
		return sagPreferDiscovered(s)
	case "sagittarius.compression.model":
		if sag := sagOf(s); sag != nil && sag.Compression != nil {
			return sag.Compression.Model
		}
		return ""
	case "sagittarius.defaultMode":
		return sagDefaultMode(s)
	case "sagittarius.update.autoCheck":
		if sag := sagOf(s); sag != nil && sag.Update != nil {
			return fmtPtrBool(sag.Update.AutoCheck)
		}
		return ""
	case "sagittarius.readOnly":
		if sag := sagOf(s); sag != nil {
			return fmtPtrBool(sag.ReadOnly)
		}
		return ""
	case "ui.launch":
		return uiLaunch(s)
	case config.DaemonTCPEnabledKey:
		return daemonTCPEnabled(s)
	case config.DaemonTCPListenKey:
		return daemonTCPListen(s)
	case "ui.theme":
		return projectUITheme(s)
	case "ui.fontSize":
		return uiFontSize(s, "fontSize")
	case "ui.codeFontSize":
		return uiFontSize(s, "codeFontSize")
	case "ui.screen":
		return uiScreen(s)
	case "ui.mouse":
		return uiMouse(s)
	case "ui.showThinking":
		return uiBool(s, "showThinking")
	case "ui.hideBanner":
		return uiBool(s, "hideBanner")
	case "ui.toolkitChecklistDismissed":
		return uiBool(s, "toolkitChecklistDismissed")
	case "ui.escapeAtOnPaste":
		return uiBool(s, "escapeAtOnPaste")
	case config.FilesUndoStepsKey:
		return fmtPtrInt(s.Files().UndoSteps)
	case config.FilesTrashRetentionDaysKey:
		return fmtPtrInt(s.Files().TrashRetentionDays)
	case config.FilesTrashMaxMBKey:
		return fmtPtrInt(s.Files().TrashMaxMB)
	case config.FilesExcludeKey:
		return filesExcludeValue(s)
	case config.FilesHotExitKey:
		return s.Files().HotExit
	case config.FilesAutoSaveKey:
		return s.Files().AutoSave
	case config.FilesAutoSaveDelayKey:
		return fmtPtrInt(s.Files().AutoSaveDelay)
	case config.EditorMinimapKey:
		return s.Editor().Minimap
	case "security.projectBoundary.enforce":
		return boundaryEnforce(s)
	case "sagittarius.snapshots.enabled":
		return snapEnabled(s)
	case "sagittarius.snapshots.maxFileBytes":
		return snapMaxBytes(s)
	case "sagittarius.verify.allowFix":
		return verifyAllowFix(s)
	case "sagittarius.verify.suggestAfterWrite":
		return verifySuggest(s)
	case "sagittarius.verify.autoCheckAfterWrite":
		return verifyAutoCheck(s)
	case "sagittarius.verify.autoCheckModuleWide":
		return verifyModuleWide(s)
	case "sagittarius.verify.autoCheckTimeoutSeconds":
		return verifyTimeout(s)
	case "sagittarius.verify.repoLocalTools":
		return verifyRepoLocal(s)
	case "sagittarius.verify.editLoopThreshold":
		return verifyEditLoop(s)
	case "sagittarius.goal.maxTurns":
		return goalMaxTurns(s)
	case "sagittarius.goal.evaluatorProvider":
		return goalEvalProvider(s)
	case "sagittarius.goal.evaluatorModel":
		return goalEvalModel(s)
	case "sagittarius.goal.evaluatorTimeout":
		return goalEvalTimeout(s)
	case "sagittarius.goal.evaluatorMaxToolRounds":
		return goalEvalMaxToolRounds(s)
	case "sagittarius.goal.defaultBudget":
		if sag := sagOf(s); sag != nil && sag.Goal != nil {
			return fmtPtrInt(sag.Goal.DefaultBudget)
		}
		return ""
	case "sagittarius.grill.specDir":
		if sag := sagOf(s); sag != nil && sag.Grill != nil {
			return sag.Grill.SpecDir
		}
		return ""
	case "sagittarius.grill.maxQuestions":
		if sag := sagOf(s); sag != nil && sag.Grill != nil {
			return fmtPtrInt(sag.Grill.MaxQuestions)
		}
		return ""
	case "sagittarius.grill.recommend":
		if sag := sagOf(s); sag != nil && sag.Grill != nil {
			return fmtPtrBool(sag.Grill.Recommend)
		}
		return ""
	case "sagittarius.team.requirePlanBeforeEdits":
		if sag := sagOf(s); sag != nil && sag.Team != nil {
			return fmtPtrBool(sag.Team.RequirePlanBeforeEdits)
		}
		return ""
	case "sagittarius.team.allowCreateMembers":
		if sag := sagOf(s); sag != nil && sag.Team != nil {
			return fmtPtrBool(sag.Team.AllowCreateMembers)
		}
		return ""
	case "sagittarius.team.maxMemberTurns":
		if sag := sagOf(s); sag != nil && sag.Team != nil {
			return fmtPtrInt(sag.Team.MaxMemberTurns)
		}
		return ""
	case "sagittarius.web.searchEnabled":
		if sag := sagOf(s); sag != nil && sag.Web != nil {
			return fmtPtrBool(sag.Web.SearchEnabled)
		}
		return ""
	case "sagittarius.web.searchBackend":
		if sag := sagOf(s); sag != nil && sag.Web != nil {
			return sag.Web.SearchBackend
		}
		return ""
	case "sagittarius.web.fetchEnabled":
		if sag := sagOf(s); sag != nil && sag.Web != nil {
			return fmtPtrBool(sag.Web.FetchEnabled)
		}
		return ""
	case "sagittarius.web.directWebFetch":
		if sag := sagOf(s); sag != nil && sag.Web != nil {
			return fmtPtrBool(sag.Web.DirectWebFetch)
		}
		return ""
	case "sagittarius.web.utilityModel":
		if sag := sagOf(s); sag != nil && sag.Web != nil {
			return sag.Web.UtilityModel
		}
		return ""
	case "sagittarius.web.maxFetchBytes":
		if sag := sagOf(s); sag != nil && sag.Web != nil {
			return fmtPtrInt(sag.Web.MaxFetchBytes)
		}
		return ""
	case "sagittarius.orchestrator.enabled":
		if sag := sagOf(s); sag != nil && sag.Orchestrator != nil {
			return fmtPtrBool(sag.Orchestrator.Enabled)
		}
		return ""
	case "sagittarius.subagents.research.enabled":
		return subResearchEnabled(s)
	case "sagittarius.subagents.coding.enabled":
		return subCodingEnabled(s)
	case "sagittarius.subagents.reviewer.enabled":
		return subReviewerEnabled(s)
	case "sagittarius.subagents.reviewer.maxFixRounds":
		return subMaxFixRounds(s)
	case "sagittarius.subagents.default.reasoningEffort":
		if sag := sagOf(s); sag != nil && sag.Subagents != nil {
			return sag.Subagents.Default.ReasoningEffort
		}
		return ""
	case "sagittarius.subagents.research.reasoningEffort":
		return subReasoningEffort(s, config.SubagentResearch)
	case "sagittarius.subagents.coding.reasoningEffort":
		return subReasoningEffort(s, config.SubagentCoding)
	case "sagittarius.subagents.reviewer.reasoningEffort":
		return subReasoningEffort(s, config.SubagentReviewer)
	case "sagittarius.subagents.maxAttempts":
		return subMaxAttempts(s)
	case "sagittarius.subagents.maxConcurrent":
		return subMaxConcurrent(s)
	case "sagittarius.subagents.maxToolRounds":
		return subMaxToolRounds(s)
	case "sagittarius.subagents.enabled":
		return subEnabled(s)
	case "sagittarius.scriptToolEnabled":
		return scriptEnabled(s)
	case "sagittarius.scratchpadEnabled":
		return scratchpadEnabled(s)
	case "sagittarius.skillsEnabled":
		return skillsEnabled(s)
	case "sagittarius.chat.googleChat.enabled":
		return gcEnabled(s)
	case "sagittarius.chat.googleChat.spaceId":
		return gcSpaceID(s)
	case "sagittarius.chat.googleChat.authorizedUsers":
		return gcAuthorizedUsers(s)
	case "sagittarius.chat.googleChat.projectId":
		return gcProjectID(s)
	case "sagittarius.chat.googleChat.subscriptionId":
		return gcSubscriptionID(s)
	case "sagittarius.chat.googleChat.credentialsFile":
		return gcCredentialsFile(s)
	case "sagittarius.chat.googleChat.maxResultRunes":
		return gcMaxResultRunes(s)
	case "sagittarius.chat.googleChat.confirmTimeout":
		return gcConfirmTimeout(s)
	case "sagittarius.sessions.autoTitle":
		return sessAutoTitle(s)
	case "sagittarius.sessions.recordReasoning":
		return sessRecordReasoning(s)
	case "sagittarius.memory.maxRunes":
		return memMaxRunes(s)
	case "sagittarius.edit.enabled":
		return editEnabled(s)
	case "sagittarius.symbols.enabled":
		return symbolsEnabled(s)
	case "sagittarius.symbols.preferGopls":
		return symbolsPreferGopls(s)
	case "sagittarius.editorLsp.enabled":
		return editorLSPEnabled(s)
	case "sagittarius.mcp.pruneToolSchemas":
		return pruneSchemas(s)
	default:
		if _, ok := parseProviderReasoningHistoryKey(key); ok {
			return providerReasoningHistory(s, activeProviderID)
		}
		return ""
	}
}

// SetValue persists a single setting key to the given scope. Credential keys
// bypass the settings document entirely and go to secure storage, which has no
// scope, so the requested scope is deliberately ignored for them.
func (d *settingsDialogDeps) SetValue(ctx context.Context, scope config.SettingScope, key, value string) error {
	if key == braveAPIKeySetting {
		return credentials.SetBraveAPIKey(ctx, value)
	}
	if scope == config.ScopeProject && config.IsGlobalOnlySettingKey(key) {
		return fmt.Errorf("setting %q is global-only and cannot be set in project settings", key)
	}
	if d.app == nil || d.docs() == nil {
		return fmt.Errorf("settings not loaded")
	}
	if key == config.GlobalDirSettingKey || key == config.ProjectDirSettingKey {
		if _, err := ApplyScopedSettingWithResult(ctx, d.docs(), scope, 0, key, value); err != nil {
			return err
		}
		if d.app.deps.Hooks != nil {
			_, _, _ = d.app.deps.Hooks.RebuildRunner(ctx)
		}
		return nil
	}
	if err := d.app.persistScope(scope, func(target *config.Settings) error {
		return applySettingValue(target, key, value)
	}); err != nil {
		return err
	}
	// Rebuild so UI changes (theme, showThinking, orchestrator) take effect immediately.
	if d.app.deps.Hooks != nil {
		_, _, _ = d.app.deps.Hooks.RebuildRunner(ctx)
	}
	return nil
}

// ClearValue removes a setting from the given scope's file, or deletes a
// credential from secure storage.
func (d *settingsDialogDeps) ClearValue(ctx context.Context, scope config.SettingScope, key string) error {
	if key == braveAPIKeySetting {
		return credentials.DeleteBraveAPIKey(ctx)
	}
	if scope == config.ScopeProject && config.IsGlobalOnlySettingKey(key) {
		return fmt.Errorf("setting %q is global-only and cannot be cleared in project settings", key)
	}
	if d.app == nil || d.docs() == nil {
		return fmt.Errorf("settings not loaded")
	}
	if key == config.GlobalDirSettingKey || key == config.ProjectDirSettingKey {
		if _, err := ClearScopedSettingWithResult(ctx, d.docs(), scope, 0, key); err != nil {
			return err
		}
		if d.app.deps.Hooks != nil {
			_, _, _ = d.app.deps.Hooks.RebuildRunner(ctx)
		}
		return nil
	}
	if err := d.app.persistScope(scope, func(target *config.Settings) error {
		return clearSettingValue(target, key)
	}); err != nil {
		return err
	}
	if d.app.deps.Hooks != nil {
		_, _, _ = d.app.deps.Hooks.RebuildRunner(ctx)
	}
	return nil
}

// applySettingValue mutates settings for the given dotted key and string value.
func applySettingValue(s *config.Settings, key, value string) error {
	if s == nil {
		return fmt.Errorf("settings not initialized")
	}
	switch key {
	case config.GlobalDirSettingKey:
		return s.SetGlobalDir(value)
	case config.ProjectDirSettingKey:
		return s.SetProjectDir(value)
	case "sagittarius.maxToolRounds":
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("maxToolRounds must be an integer: %w", err)
		}
		if n < 0 {
			return fmt.Errorf("maxToolRounds must be >= 0 (0 = unlimited)")
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		s.Sagittarius.MaxToolRounds = &n
	case "sagittarius.memory.maxRunes":
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("memory.maxRunes must be an integer: %w", err)
		}
		if n < 0 {
			return fmt.Errorf("memory.maxRunes must be >= 0 (0 = unlimited)")
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		if s.Sagittarius.Memory == nil {
			s.Sagittarius.Memory = &config.SagittariusMemoryConfig{}
		}
		s.Sagittarius.Memory.MaxRunes = &n
	case "sagittarius.modelSwitchConfirm":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("must be true/false: %w", err)
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		s.Sagittarius.ModelSwitchConfirm = &b
	case "sagittarius.contextLimitPreferDiscovered":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("must be true/false: %w", err)
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		s.Sagittarius.ContextLimitPreferDiscovered = &b
	case "sagittarius.defaultMode":
		switch value {
		case "agent", "plan", "ask", "debug":
		default:
			return fmt.Errorf("defaultMode must be 'agent', 'plan', 'ask', or 'debug'")
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		s.Sagittarius.DefaultMode = value
	case "ui.launch":
		return s.SetUILaunch(value)
	case config.DaemonTCPEnabledKey:
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("daemon.tcp.enabled must be true/false: %w", err)
		}
		return s.SetDaemonTCPEnabled(b)
	case config.DaemonTCPListenKey:
		return s.SetDaemonTCPListen(value)
	case "ui.theme":
		if err := s.SetUITheme(value); err != nil {
			return err
		}
	case "ui.fontSize":
		n, err := config.ParseUIFontSize(value)
		if err != nil {
			return err
		}
		return s.SetUIFontSize(n)
	case "ui.codeFontSize":
		n, err := config.ParseUIFontSize(value)
		if err != nil {
			return err
		}
		return s.SetUICodeFontSize(n)
	case "ui.screen":
		if err := s.SetUIScreen(value); err != nil {
			return err
		}
	case "ui.mouse":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("mouse must be true/false: %w", err)
		}
		if err := s.SetUIMouse(b); err != nil {
			return err
		}
	case "ui.showThinking":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("showThinking must be true/false: %w", err)
		}
		if err := s.SetUIShowThinking(b); err != nil {
			return err
		}
	case "ui.hideBanner":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("hideBanner must be true/false: %w", err)
		}
		return setUIBoolField(s, "hideBanner", b)
	case "ui.toolkitChecklistDismissed":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("toolkitChecklistDismissed must be true/false: %w", err)
		}
		return s.SetUIToolkitChecklistDismissed(b)
	case "ui.escapeAtOnPaste":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("escapeAtOnPaste must be true/false: %w", err)
		}
		return s.SetUIEscapeAtOnPaste(b)
	case config.FilesUndoStepsKey:
		n, err := config.ParseFilesUndoSteps(value)
		if err != nil {
			return err
		}
		return s.SetFilesUndoSteps(n)
	case config.FilesTrashRetentionDaysKey:
		n, err := config.ParseFilesTrashRetentionDays(value)
		if err != nil {
			return err
		}
		return s.SetFilesTrashRetentionDays(n)
	case config.FilesTrashMaxMBKey:
		n, err := config.ParseFilesTrashMaxMB(value)
		if err != nil {
			return err
		}
		return s.SetFilesTrashMaxMB(n)
	case config.FilesExcludeKey:
		return s.SetFilesExclude(config.ParseFilesExcludeCSV(value))
	case config.FilesHotExitKey:
		v, err := config.ParseFilesHotExit(value)
		if err != nil {
			return err
		}
		return s.SetFilesHotExit(v)
	case config.FilesAutoSaveKey:
		v, err := config.ParseFilesAutoSave(value)
		if err != nil {
			return err
		}
		return s.SetFilesAutoSave(v)
	case config.FilesAutoSaveDelayKey:
		ms, err := config.ParseFilesAutoSaveDelay(value)
		if err != nil {
			return err
		}
		return s.SetFilesAutoSaveDelay(ms)
	case config.EditorMinimapKey:
		v, err := config.ParseEditorMinimap(value)
		if err != nil {
			return err
		}
		return s.SetEditorMinimap(v)
	case "security.projectBoundary.enforce":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("enforce must be true/false: %w", err)
		}
		if s.Security == nil {
			s.Security = &config.SecuritySettings{}
		}
		if s.Security.ProjectBoundary == nil {
			s.Security.ProjectBoundary = &config.ProjectBoundaryConfig{}
		}
		s.Security.ProjectBoundary.Enforce = &b
	case "sagittarius.snapshots.enabled":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("enabled must be true/false: %w", err)
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		if s.Sagittarius.Snapshots == nil {
			s.Sagittarius.Snapshots = &config.SagittariusSnapshotConfig{}
		}
		s.Sagittarius.Snapshots.Enabled = &b
	case "sagittarius.snapshots.maxFileBytes":
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("maxFileBytes must be an integer: %w", err)
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		if s.Sagittarius.Snapshots == nil {
			s.Sagittarius.Snapshots = &config.SagittariusSnapshotConfig{}
		}
		s.Sagittarius.Snapshots.MaxFileBytes = &n
	case "sagittarius.verify.allowFix":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("allowFix must be true/false: %w", err)
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		if s.Sagittarius.Verify == nil {
			s.Sagittarius.Verify = &config.SagittariusVerifyConfig{}
		}
		s.Sagittarius.Verify.AllowFix = &b
	case "sagittarius.verify.suggestAfterWrite":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("suggestAfterWrite must be true/false: %w", err)
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		if s.Sagittarius.Verify == nil {
			s.Sagittarius.Verify = &config.SagittariusVerifyConfig{}
		}
		s.Sagittarius.Verify.SuggestAfterWrite = &b
	case "sagittarius.verify.autoCheckAfterWrite":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("autoCheckAfterWrite must be true/false: %w", err)
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		if s.Sagittarius.Verify == nil {
			s.Sagittarius.Verify = &config.SagittariusVerifyConfig{}
		}
		s.Sagittarius.Verify.AutoCheckAfterWrite = &b
	case "sagittarius.verify.autoCheckModuleWide":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("autoCheckModuleWide must be true/false: %w", err)
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		if s.Sagittarius.Verify == nil {
			s.Sagittarius.Verify = &config.SagittariusVerifyConfig{}
		}
		s.Sagittarius.Verify.AutoCheckModuleWide = &b
	case "sagittarius.verify.autoCheckTimeoutSeconds":
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("autoCheckTimeoutSeconds must be an integer: %w", err)
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		if s.Sagittarius.Verify == nil {
			s.Sagittarius.Verify = &config.SagittariusVerifyConfig{}
		}
		s.Sagittarius.Verify.AutoCheckTimeoutSeconds = &n
	case "sagittarius.verify.repoLocalTools":
		if value != "prompt" && value != "allow" && value != "deny" {
			return fmt.Errorf("repoLocalTools must be 'prompt', 'allow', or 'deny'")
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		if s.Sagittarius.Verify == nil {
			s.Sagittarius.Verify = &config.SagittariusVerifyConfig{}
		}
		s.Sagittarius.Verify.RepoLocalTools = &value
	case "sagittarius.sessions.autoTitle":
		if value != "prompt" && value != "auto" && value != "off" {
			return fmt.Errorf("autoTitle must be 'prompt', 'auto', or 'off'")
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		if s.Sagittarius.Sessions == nil {
			s.Sagittarius.Sessions = &config.SagittariusSessionsConfig{}
		}
		s.Sagittarius.Sessions.AutoTitle = &value
	case "sagittarius.sessions.recordReasoning":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("recordReasoning must be true/false: %w", err)
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		if s.Sagittarius.Sessions == nil {
			s.Sagittarius.Sessions = &config.SagittariusSessionsConfig{}
		}
		s.Sagittarius.Sessions.RecordReasoning = &b
	case "sagittarius.verify.editLoopThreshold":
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("editLoopThreshold must be an integer: %w", err)
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		if s.Sagittarius.Verify == nil {
			s.Sagittarius.Verify = &config.SagittariusVerifyConfig{}
		}
		s.Sagittarius.Verify.EditLoopThreshold = &n
	case "sagittarius.scriptToolEnabled":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("must be true/false: %w", err)
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		s.Sagittarius.ScriptToolEnabled = &b
	case "sagittarius.scratchpadEnabled":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("must be true/false: %w", err)
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		s.Sagittarius.ScratchpadEnabled = &b
	case "sagittarius.skillsEnabled":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("must be true/false: %w", err)
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		s.Sagittarius.SkillsEnabled = &b
	case "sagittarius.chat.googleChat.enabled":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("must be true/false: %w", err)
		}
		ensureGoogleChat(s).Enabled = &b
	case "sagittarius.chat.googleChat.spaceId":
		ensureGoogleChat(s).SpaceID = value
	case "sagittarius.chat.googleChat.authorizedUsers":
		parts := strings.Split(value, ",")
		var users []string
		for _, p := range parts {
			trimmed := strings.TrimSpace(p)
			if trimmed != "" {
				users = append(users, trimmed)
			}
		}
		ensureGoogleChat(s).AuthorizedUsers = users
	case "sagittarius.chat.googleChat.projectId":
		ensureGoogleChat(s).ProjectID = value
	case "sagittarius.chat.googleChat.subscriptionId":
		ensureGoogleChat(s).SubscriptionID = value
	case "sagittarius.chat.googleChat.credentialsFile":
		ensureGoogleChat(s).CredentialsFile = value
	case "sagittarius.chat.googleChat.maxResultRunes":
		n, err := strconv.Atoi(value)
		if err != nil || n < 0 {
			return fmt.Errorf("must be a positive integer: %w", err)
		}
		ensureGoogleChat(s).MaxResultRunes = &n
	case "sagittarius.chat.googleChat.confirmTimeout":
		n, err := strconv.Atoi(value)
		if err != nil || n < 0 {
			return fmt.Errorf("must be a positive integer: %w", err)
		}
		ensureGoogleChat(s).ConfirmTimeout = &n
	case "sagittarius.orchestrator.enabled":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("enabled must be true/false: %w", err)
		}
		config.SetOrchestratorEnabled(s, b)
	case "sagittarius.subagents.enabled":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("enabled must be true/false: %w", err)
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		if s.Sagittarius.Subagents == nil {
			s.Sagittarius.Subagents = &config.SagittariusSubagents{}
		}
		s.Sagittarius.Subagents.Enabled = &b
	case "sagittarius.subagents.research.enabled", "sagittarius.subagents.coding.enabled", "sagittarius.subagents.reviewer.enabled":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("enabled must be true/false: %w", err)
		}
		cls := subagentClassSlot(s, key)
		cls.Enabled = &b
	case "sagittarius.subagents.reviewer.maxFixRounds":
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("maxFixRounds must be an integer: %w", err)
		}
		if n < config.MinSubagentMaxFixRounds || n > config.MaxSubagentMaxFixRounds {
			return fmt.Errorf("maxFixRounds must be %d-%d", config.MinSubagentMaxFixRounds, config.MaxSubagentMaxFixRounds)
		}
		subagentClassSlot(s, key).MaxFixRounds = &n
	case "sagittarius.subagents.default.reasoningEffort":
		eff := strings.ToLower(strings.TrimSpace(value))
		if eff == "" {
			if s.Sagittarius != nil && s.Sagittarius.Subagents != nil {
				s.Sagittarius.Subagents.Default.ReasoningEffort = ""
			}
			return nil
		}
		if !config.IsValidSubagentReasoningEffort(eff) {
			return fmt.Errorf("reasoningEffort %q: want %s or one of %s",
				eff, config.SubagentReasoningEffortDefault, strings.Join(config.ValidReasoningEffortLevels, ", "))
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		if s.Sagittarius.Subagents == nil {
			s.Sagittarius.Subagents = &config.SagittariusSubagents{}
		}
		s.Sagittarius.Subagents.Default.ReasoningEffort = eff
	case "sagittarius.subagents.research.reasoningEffort", "sagittarius.subagents.coding.reasoningEffort", "sagittarius.subagents.reviewer.reasoningEffort":
		eff := strings.ToLower(strings.TrimSpace(value))
		if eff == "" {
			if cls := existingSubagentClass(s, subagentClassForKey(key)); cls != nil {
				cls.ReasoningEffort = ""
			}
			return nil
		}
		if !config.IsValidSubagentReasoningEffort(eff) {
			return fmt.Errorf("reasoningEffort %q: want %s or one of %s",
				eff, config.SubagentReasoningEffortDefault, strings.Join(config.ValidReasoningEffortLevels, ", "))
		}
		subagentClassSlot(s, key).ReasoningEffort = eff
	case "sagittarius.subagents.maxAttempts":
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("maxAttempts must be an integer: %w", err)
		}
		if n < 0 {
			return fmt.Errorf("maxAttempts must be >= 0 (0 = unlimited)")
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		if s.Sagittarius.Subagents == nil {
			s.Sagittarius.Subagents = &config.SagittariusSubagents{}
		}
		s.Sagittarius.Subagents.MaxAttempts = &n
	case "sagittarius.subagents.maxConcurrent":
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("maxConcurrent must be an integer: %w", err)
		}
		if n < config.MinSubagentMaxConcurrent || n > config.MaxSubagentMaxConcurrent {
			return fmt.Errorf("maxConcurrent must be %d-%d", config.MinSubagentMaxConcurrent, config.MaxSubagentMaxConcurrent)
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		if s.Sagittarius.Subagents == nil {
			s.Sagittarius.Subagents = &config.SagittariusSubagents{}
		}
		s.Sagittarius.Subagents.MaxConcurrent = &n
	case "sagittarius.subagents.maxToolRounds":
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("maxToolRounds must be an integer: %w", err)
		}
		if n < 0 {
			return fmt.Errorf("maxToolRounds must be >= 0 (0 = unlimited)")
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		if s.Sagittarius.Subagents == nil {
			s.Sagittarius.Subagents = &config.SagittariusSubagents{}
		}
		s.Sagittarius.Subagents.MaxToolRounds = &n
	case "sagittarius.edit.enabled":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("enabled must be true/false: %w", err)
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		if s.Sagittarius.Edit == nil {
			s.Sagittarius.Edit = &config.SagittariusEditConfig{}
		}
		s.Sagittarius.Edit.Enabled = &b
	case "sagittarius.symbols.enabled":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("enabled must be true/false: %w", err)
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		if s.Sagittarius.Symbols == nil {
			s.Sagittarius.Symbols = &config.SagittariusSymbolsConfig{}
		}
		s.Sagittarius.Symbols.Enabled = &b
	case "sagittarius.editorLsp.enabled":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("enabled must be true/false: %w", err)
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		if s.Sagittarius.EditorLSP == nil {
			s.Sagittarius.EditorLSP = &config.EditorLSPSettings{}
		}
		s.Sagittarius.EditorLSP.Enabled = &b
	case "sagittarius.symbols.preferGopls":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("preferGopls must be true/false: %w", err)
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		if s.Sagittarius.Symbols == nil {
			s.Sagittarius.Symbols = &config.SagittariusSymbolsConfig{}
		}
		s.Sagittarius.Symbols.PreferGopls = &b
	case "sagittarius.mcp.pruneToolSchemas":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("pruneToolSchemas must be true/false: %w", err)
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		if s.Sagittarius.MCP == nil {
			s.Sagittarius.MCP = &config.SagittariusMCPConfig{}
		}
		s.Sagittarius.MCP.PruneToolSchemas = &b
	case "sagittarius.goal.maxTurns":
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("maxTurns must be an integer: %w", err)
		}
		ensureGoalConfig(s).MaxTurns = &n
	case "sagittarius.goal.evaluatorProvider":
		ensureGoalConfig(s).EvaluatorProvider = value
	case "sagittarius.goal.evaluatorModel":
		ensureGoalConfig(s).EvaluatorModel = value
	case "sagittarius.goal.evaluatorTimeout":
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("evaluatorTimeout must be an integer: %w", err)
		}
		ensureGoalConfig(s).EvaluatorTimeout = &n
	case "sagittarius.goal.evaluatorMaxToolRounds":
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("evaluatorMaxToolRounds must be an integer: %w", err)
		}
		if n < 1 || n > goal.MaxEvaluatorToolRoundsCap {
			return fmt.Errorf("evaluatorMaxToolRounds must be between 1 and %d", goal.MaxEvaluatorToolRoundsCap)
		}
		ensureGoalConfig(s).EvaluatorMaxToolRounds = &n
	case "sagittarius.goal.defaultBudget":
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("defaultBudget must be an integer: %w", err)
		}
		if n < 0 {
			return fmt.Errorf("defaultBudget must be >= 0 (0 = unlimited)")
		}
		ensureGoalConfig(s).DefaultBudget = &n
	case "sagittarius.team.requirePlanBeforeEdits":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("requirePlanBeforeEdits must be true/false: %w", err)
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		if s.Sagittarius.Team == nil {
			s.Sagittarius.Team = &config.SagittariusTeamConfig{}
		}
		s.Sagittarius.Team.RequirePlanBeforeEdits = &b
	case "sagittarius.team.allowCreateMembers":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("allowCreateMembers must be true/false: %w", err)
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		if s.Sagittarius.Team == nil {
			s.Sagittarius.Team = &config.SagittariusTeamConfig{}
		}
		s.Sagittarius.Team.AllowCreateMembers = &b
	case "sagittarius.team.maxMemberTurns":
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("maxMemberTurns must be an integer: %w", err)
		}
		if n < 0 || n > config.MaxTeamMaxMemberTurns {
			return fmt.Errorf("maxMemberTurns must be between 0 and %d", config.MaxTeamMaxMemberTurns)
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		if s.Sagittarius.Team == nil {
			s.Sagittarius.Team = &config.SagittariusTeamConfig{}
		}
		s.Sagittarius.Team.MaxMemberTurns = &n
	case "sagittarius.modelSwitchConfirmTokens":
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("modelSwitchConfirmTokens must be an integer: %w", err)
		}
		if n < 0 {
			return fmt.Errorf("modelSwitchConfirmTokens must be >= 0 (0 = disabled)")
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		s.Sagittarius.ModelSwitchConfirmTokens = &n
	case "sagittarius.compression.model":
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		if s.Sagittarius.Compression == nil {
			s.Sagittarius.Compression = &config.SagittariusUtilityConfig{}
		}
		s.Sagittarius.Compression.Model = strings.TrimSpace(value)
	case "sagittarius.update.autoCheck":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("update.autoCheck must be true/false: %w", err)
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		if s.Sagittarius.Update == nil {
			s.Sagittarius.Update = &config.SagittariusUpdateConfig{}
		}
		s.Sagittarius.Update.AutoCheck = &b
	case "sagittarius.readOnly":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("readOnly must be true/false: %w", err)
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		s.Sagittarius.ReadOnly = &b
	case "sagittarius.grill.specDir":
		ensureGrillConfig(s).SpecDir = strings.TrimSpace(value)
	case "sagittarius.grill.maxQuestions":
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("grill.maxQuestions must be an integer: %w", err)
		}
		if n < 0 {
			return fmt.Errorf("grill.maxQuestions must be >= 0 (0 = no cap)")
		}
		ensureGrillConfig(s).MaxQuestions = &n
	case "sagittarius.grill.recommend":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("grill.recommend must be true/false: %w", err)
		}
		ensureGrillConfig(s).Recommend = &b
	case "sagittarius.web.searchEnabled":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("web.searchEnabled must be true/false: %w", err)
		}
		ensureWebConfig(s).SearchEnabled = &b
	case "sagittarius.web.searchBackend":
		v := strings.ToLower(strings.TrimSpace(value))
		if !config.IsValidWebSearchBackend(v) {
			return fmt.Errorf("web.searchBackend %q: want auto, gemini, brave, or duckduckgo", value)
		}
		ensureWebConfig(s).SearchBackend = v
	case "sagittarius.web.fetchEnabled":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("web.fetchEnabled must be true/false: %w", err)
		}
		ensureWebConfig(s).FetchEnabled = &b
	case "sagittarius.web.directWebFetch":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("web.directWebFetch must be true/false: %w", err)
		}
		ensureWebConfig(s).DirectWebFetch = &b
	case "sagittarius.web.utilityModel":
		ensureWebConfig(s).UtilityModel = strings.TrimSpace(value)
	case "sagittarius.web.maxFetchBytes":
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("web.maxFetchBytes must be an integer: %w", err)
		}
		if n <= 0 {
			return fmt.Errorf("web.maxFetchBytes must be > 0")
		}
		ensureWebConfig(s).MaxFetchBytes = &n
	default:
		if provID, ok := parseProviderReasoningHistoryKey(key); ok {
			return provider.SetProviderReasoningHistory(s, provID, value)
		}
		return fmt.Errorf("unknown setting key %q", key)
	}
	return nil
}

// setUIBoolField mutates a named bool field inside the raw "ui" JSON object.
func setUIBoolField(s *config.Settings, field string, value bool) error {
	if s.Raw == nil {
		s.Raw = make(map[string]json.RawMessage)
	}
	uiMap := make(map[string]json.RawMessage)
	if raw, ok := s.Raw["ui"]; ok {
		_ = json.Unmarshal(raw, &uiMap)
	}
	b, _ := json.Marshal(value)
	uiMap[field] = b
	out, err := json.Marshal(uiMap)
	if err != nil {
		return err
	}
	s.Raw["ui"] = out
	return nil
}

// clearSettingValue removes a single dotted-key from the settings in memory.
func clearSettingValue(s *config.Settings, key string) error {
	if s == nil {
		return nil
	}
	switch key {
	case config.GlobalDirSettingKey:
		return s.ClearGlobalDir()
	case config.ProjectDirSettingKey:
		return s.ClearProjectDir()
	case "sagittarius.maxToolRounds":
		if s.Sagittarius != nil {
			s.Sagittarius.MaxToolRounds = nil
		}
	case "sagittarius.memory.maxRunes":
		if s.Sagittarius != nil && s.Sagittarius.Memory != nil {
			s.Sagittarius.Memory.MaxRunes = nil
		}
	case "sagittarius.modelSwitchConfirm":
		if s.Sagittarius != nil {
			s.Sagittarius.ModelSwitchConfirm = nil
		}
	case "sagittarius.contextLimitPreferDiscovered":
		if s.Sagittarius != nil {
			s.Sagittarius.ContextLimitPreferDiscovered = nil
		}
	case "sagittarius.defaultMode":
		if s.Sagittarius != nil {
			s.Sagittarius.DefaultMode = ""
		}
	case "ui.launch":
		return s.SetUILaunch("")
	case config.DaemonTCPEnabledKey:
		return s.ClearDaemonTCPEnabled()
	case config.DaemonTCPListenKey:
		return s.ClearDaemonTCPListen()
	case "ui.theme":
		if err := s.SetUITheme(""); err != nil {
			return err
		}
	case "ui.fontSize":
		return s.ClearUIField("fontSize")
	case "ui.codeFontSize":
		return s.ClearUIField("codeFontSize")
	case "ui.screen":
		return s.SetUIScreen("")
	case "ui.mouse":
		return s.SetUIMouse(true)
	case "ui.showThinking":
		return s.ClearUIField("showThinking")
	case "ui.hideBanner":
		return s.ClearUIField("hideBanner")
	case "ui.toolkitChecklistDismissed":
		return s.ClearUIField("toolkitChecklistDismissed")
	case "ui.escapeAtOnPaste":
		return s.ClearUIField("escapeAtOnPaste")
	case config.FilesUndoStepsKey:
		return s.ClearFilesField("undoSteps")
	case config.FilesTrashRetentionDaysKey:
		return s.ClearFilesField("trashRetentionDays")
	case config.FilesTrashMaxMBKey:
		return s.ClearFilesField("trashMaxMB")
	case config.FilesExcludeKey:
		return s.ClearFilesField("exclude")
	case config.FilesHotExitKey:
		return s.ClearFilesField("hotExit")
	case config.FilesAutoSaveKey:
		return s.ClearFilesField("autoSave")
	case config.FilesAutoSaveDelayKey:
		return s.ClearFilesField("autoSaveDelay")
	case config.EditorMinimapKey:
		return s.ClearEditorField("minimap")
	case "security.projectBoundary.enforce":
		if s.Security != nil && s.Security.ProjectBoundary != nil {
			s.Security.ProjectBoundary.Enforce = nil
		}
	case "sagittarius.snapshots.enabled":
		if s.Sagittarius != nil && s.Sagittarius.Snapshots != nil {
			s.Sagittarius.Snapshots.Enabled = nil
		}
	case "sagittarius.snapshots.maxFileBytes":
		if s.Sagittarius != nil && s.Sagittarius.Snapshots != nil {
			s.Sagittarius.Snapshots.MaxFileBytes = nil
		}
	case "sagittarius.verify.allowFix":
		if s.Sagittarius != nil && s.Sagittarius.Verify != nil {
			s.Sagittarius.Verify.AllowFix = nil
		}
	case "sagittarius.verify.suggestAfterWrite":
		if s.Sagittarius != nil && s.Sagittarius.Verify != nil {
			s.Sagittarius.Verify.SuggestAfterWrite = nil
		}
	case "sagittarius.verify.autoCheckAfterWrite":
		if s.Sagittarius != nil && s.Sagittarius.Verify != nil {
			s.Sagittarius.Verify.AutoCheckAfterWrite = nil
		}
	case "sagittarius.verify.autoCheckModuleWide":
		if s.Sagittarius != nil && s.Sagittarius.Verify != nil {
			s.Sagittarius.Verify.AutoCheckModuleWide = nil
		}
	case "sagittarius.verify.autoCheckTimeoutSeconds":
		if s.Sagittarius != nil && s.Sagittarius.Verify != nil {
			s.Sagittarius.Verify.AutoCheckTimeoutSeconds = nil
		}
	case "sagittarius.verify.repoLocalTools":
		if s.Sagittarius != nil && s.Sagittarius.Verify != nil {
			s.Sagittarius.Verify.RepoLocalTools = nil
		}
	case "sagittarius.scriptToolEnabled":
		if s.Sagittarius != nil {
			s.Sagittarius.ScriptToolEnabled = nil
		}
	case "sagittarius.scratchpadEnabled":
		if s.Sagittarius != nil {
			s.Sagittarius.ScratchpadEnabled = nil
		}
	case "sagittarius.skillsEnabled":
		if s.Sagittarius != nil {
			s.Sagittarius.SkillsEnabled = nil
		}
	case "sagittarius.chat.googleChat.enabled":
		if gc := gcOf(s); gc != nil {
			gc.Enabled = nil
		}
	case "sagittarius.chat.googleChat.spaceId":
		if gc := gcOf(s); gc != nil {
			gc.SpaceID = ""
		}
	case "sagittarius.chat.googleChat.authorizedUsers":
		if gc := gcOf(s); gc != nil {
			gc.AuthorizedUsers = nil
		}
	case "sagittarius.chat.googleChat.projectId":
		if gc := gcOf(s); gc != nil {
			gc.ProjectID = ""
		}
	case "sagittarius.chat.googleChat.subscriptionId":
		if gc := gcOf(s); gc != nil {
			gc.SubscriptionID = ""
		}
	case "sagittarius.chat.googleChat.credentialsFile":
		if gc := gcOf(s); gc != nil {
			gc.CredentialsFile = ""
		}
	case "sagittarius.chat.googleChat.maxResultRunes":
		if gc := gcOf(s); gc != nil {
			gc.MaxResultRunes = nil
		}
	case "sagittarius.chat.googleChat.confirmTimeout":
		if gc := gcOf(s); gc != nil {
			gc.ConfirmTimeout = nil
		}
	case "sagittarius.orchestrator.enabled":
		config.ClearOrchestratorEnabled(s)
	case "sagittarius.subagents.enabled":
		if s.Sagittarius != nil && s.Sagittarius.Subagents != nil {
			s.Sagittarius.Subagents.Enabled = nil
		}
	case "sagittarius.subagents.research.enabled":
		if cls := existingSubagentClass(s, config.SubagentResearch); cls != nil {
			cls.Enabled = nil
		}
	case "sagittarius.subagents.coding.enabled":
		if cls := existingSubagentClass(s, config.SubagentCoding); cls != nil {
			cls.Enabled = nil
		}
	case "sagittarius.subagents.reviewer.enabled":
		if cls := existingSubagentClass(s, config.SubagentReviewer); cls != nil {
			cls.Enabled = nil
		}
	case "sagittarius.subagents.reviewer.maxFixRounds":
		if cls := existingSubagentClass(s, config.SubagentReviewer); cls != nil {
			cls.MaxFixRounds = nil
		}
	case "sagittarius.subagents.default.reasoningEffort":
		if s.Sagittarius != nil && s.Sagittarius.Subagents != nil {
			s.Sagittarius.Subagents.Default.ReasoningEffort = ""
		}
	case "sagittarius.subagents.research.reasoningEffort":
		if cls := existingSubagentClass(s, config.SubagentResearch); cls != nil {
			cls.ReasoningEffort = ""
		}
	case "sagittarius.subagents.coding.reasoningEffort":
		if cls := existingSubagentClass(s, config.SubagentCoding); cls != nil {
			cls.ReasoningEffort = ""
		}
	case "sagittarius.subagents.reviewer.reasoningEffort":
		if cls := existingSubagentClass(s, config.SubagentReviewer); cls != nil {
			cls.ReasoningEffort = ""
		}
	case "sagittarius.subagents.maxAttempts":
		if s.Sagittarius != nil && s.Sagittarius.Subagents != nil {
			s.Sagittarius.Subagents.MaxAttempts = nil
		}
	case "sagittarius.subagents.maxConcurrent":
		if s.Sagittarius != nil && s.Sagittarius.Subagents != nil {
			s.Sagittarius.Subagents.MaxConcurrent = nil
		}
	case "sagittarius.subagents.maxToolRounds":
		if s.Sagittarius != nil && s.Sagittarius.Subagents != nil {
			s.Sagittarius.Subagents.MaxToolRounds = nil
		}
	case "sagittarius.edit.enabled":
		if s.Sagittarius != nil && s.Sagittarius.Edit != nil {
			s.Sagittarius.Edit.Enabled = nil
		}
	case "sagittarius.sessions.autoTitle":
		if s.Sagittarius != nil && s.Sagittarius.Sessions != nil {
			s.Sagittarius.Sessions.AutoTitle = nil
		}
	case "sagittarius.sessions.recordReasoning":
		if s.Sagittarius != nil && s.Sagittarius.Sessions != nil {
			s.Sagittarius.Sessions.RecordReasoning = nil
		}
	case "sagittarius.verify.editLoopThreshold":
		if s.Sagittarius != nil && s.Sagittarius.Verify != nil {
			s.Sagittarius.Verify.EditLoopThreshold = nil
		}
	case "sagittarius.symbols.enabled":
		if s.Sagittarius != nil && s.Sagittarius.Symbols != nil {
			s.Sagittarius.Symbols.Enabled = nil
		}
	case "sagittarius.symbols.preferGopls":
		if s.Sagittarius != nil && s.Sagittarius.Symbols != nil {
			s.Sagittarius.Symbols.PreferGopls = nil
		}
	case "sagittarius.editorLsp.enabled":
		if s.Sagittarius != nil && s.Sagittarius.EditorLSP != nil {
			s.Sagittarius.EditorLSP.Enabled = nil
		}
	case "sagittarius.mcp.pruneToolSchemas":
		if s.Sagittarius != nil && s.Sagittarius.MCP != nil {
			s.Sagittarius.MCP.PruneToolSchemas = nil
		}
	case "sagittarius.goal.maxTurns":
		if s.Sagittarius != nil && s.Sagittarius.Goal != nil {
			s.Sagittarius.Goal.MaxTurns = nil
		}
	case "sagittarius.goal.evaluatorProvider":
		if s.Sagittarius != nil && s.Sagittarius.Goal != nil {
			s.Sagittarius.Goal.EvaluatorProvider = ""
		}
	case "sagittarius.goal.evaluatorModel":
		if s.Sagittarius != nil && s.Sagittarius.Goal != nil {
			s.Sagittarius.Goal.EvaluatorModel = ""
		}
	case "sagittarius.goal.evaluatorTimeout":
		if s.Sagittarius != nil && s.Sagittarius.Goal != nil {
			s.Sagittarius.Goal.EvaluatorTimeout = nil
		}
	case "sagittarius.goal.evaluatorMaxToolRounds":
		if s.Sagittarius != nil && s.Sagittarius.Goal != nil {
			s.Sagittarius.Goal.EvaluatorMaxToolRounds = nil
		}
	case "sagittarius.goal.defaultBudget":
		if s.Sagittarius != nil && s.Sagittarius.Goal != nil {
			s.Sagittarius.Goal.DefaultBudget = nil
		}
	case "sagittarius.team.requirePlanBeforeEdits":
		if s.Sagittarius != nil && s.Sagittarius.Team != nil {
			s.Sagittarius.Team.RequirePlanBeforeEdits = nil
		}
	case "sagittarius.team.allowCreateMembers":
		if s.Sagittarius != nil && s.Sagittarius.Team != nil {
			s.Sagittarius.Team.AllowCreateMembers = nil
		}
	case "sagittarius.team.maxMemberTurns":
		if s.Sagittarius != nil && s.Sagittarius.Team != nil {
			s.Sagittarius.Team.MaxMemberTurns = nil
		}
	case "sagittarius.modelSwitchConfirmTokens":
		if s.Sagittarius != nil {
			s.Sagittarius.ModelSwitchConfirmTokens = nil
		}
	case "sagittarius.compression.model":
		if s.Sagittarius != nil && s.Sagittarius.Compression != nil {
			s.Sagittarius.Compression.Model = ""
		}
	case "sagittarius.update.autoCheck":
		if s.Sagittarius != nil && s.Sagittarius.Update != nil {
			s.Sagittarius.Update.AutoCheck = nil
		}
	case "sagittarius.readOnly":
		if s.Sagittarius != nil {
			s.Sagittarius.ReadOnly = nil
		}
	case "sagittarius.grill.specDir":
		if s.Sagittarius != nil && s.Sagittarius.Grill != nil {
			s.Sagittarius.Grill.SpecDir = ""
		}
	case "sagittarius.grill.maxQuestions":
		if s.Sagittarius != nil && s.Sagittarius.Grill != nil {
			s.Sagittarius.Grill.MaxQuestions = nil
		}
	case "sagittarius.grill.recommend":
		if s.Sagittarius != nil && s.Sagittarius.Grill != nil {
			s.Sagittarius.Grill.Recommend = nil
		}
	case "sagittarius.web.searchEnabled":
		if s.Sagittarius != nil && s.Sagittarius.Web != nil {
			s.Sagittarius.Web.SearchEnabled = nil
		}
	case "sagittarius.web.searchBackend":
		if s.Sagittarius != nil && s.Sagittarius.Web != nil {
			s.Sagittarius.Web.SearchBackend = ""
		}
	case "sagittarius.web.fetchEnabled":
		if s.Sagittarius != nil && s.Sagittarius.Web != nil {
			s.Sagittarius.Web.FetchEnabled = nil
		}
	case "sagittarius.web.directWebFetch":
		if s.Sagittarius != nil && s.Sagittarius.Web != nil {
			s.Sagittarius.Web.DirectWebFetch = nil
		}
	case "sagittarius.web.utilityModel":
		if s.Sagittarius != nil && s.Sagittarius.Web != nil {
			s.Sagittarius.Web.UtilityModel = ""
		}
	case "sagittarius.web.maxFetchBytes":
		if s.Sagittarius != nil && s.Sagittarius.Web != nil {
			s.Sagittarius.Web.MaxFetchBytes = nil
		}
	default:
		if provID, ok := parseProviderReasoningHistoryKey(key); ok {
			return provider.ClearProviderReasoningHistory(s, provID)
		}
		return fmt.Errorf("unknown setting key %q", key)
	}
	return nil
}

func parseProviderReasoningHistoryKey(key string) (string, bool) {
	const prefix = "providers."
	const suffix = ".reasoningHistory"
	if !strings.HasPrefix(key, prefix) || !strings.HasSuffix(key, suffix) {
		return "", false
	}
	id := strings.TrimSuffix(strings.TrimPrefix(key, prefix), suffix)
	if id == "" || strings.Contains(id, ".") {
		return "", false
	}
	return id, true
}

func providerReasoningHistory(s *config.Settings, providerID string) string {
	if s == nil {
		return ""
	}
	if inst := s.ProviderInstance(providerID); inst != nil {
		return inst.ReasoningHistory
	}
	return ""
}

func ensureGoalConfig(s *config.Settings) *config.SagittariusGoalConfig {
	if s.Sagittarius == nil {
		s.Sagittarius = &config.SagittariusSettings{}
	}
	if s.Sagittarius.Goal == nil {
		s.Sagittarius.Goal = &config.SagittariusGoalConfig{}
	}
	return s.Sagittarius.Goal
}

func ensureGrillConfig(s *config.Settings) *config.SagittariusGrillConfig {
	if s.Sagittarius == nil {
		s.Sagittarius = &config.SagittariusSettings{}
	}
	if s.Sagittarius.Grill == nil {
		s.Sagittarius.Grill = &config.SagittariusGrillConfig{}
	}
	return s.Sagittarius.Grill
}

func ensureWebConfig(s *config.Settings) *config.SagittariusWebConfig {
	if s.Sagittarius == nil {
		s.Sagittarius = &config.SagittariusSettings{}
	}
	if s.Sagittarius.Web == nil {
		s.Sagittarius.Web = &config.SagittariusWebConfig{}
	}
	return s.Sagittarius.Web
}

func fmtBool(b bool) string { return strconv.FormatBool(b) }

func fmtPtrBool(p *bool) string {
	if p == nil {
		return ""
	}
	return strconv.FormatBool(*p)
}

func fmtPtrInt(p *int) string {
	if p == nil {
		return ""
	}
	return strconv.Itoa(*p)
}

func fmtPtrStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func sagOf(s *config.Settings) *config.SagittariusSettings {
	if s == nil {
		return nil
	}
	return s.Sagittarius
}

func sagMaxRounds(s *config.Settings) string {
	if sag := sagOf(s); sag != nil {
		return fmtPtrInt(sag.MaxToolRounds)
	}
	return ""
}

func memMaxRunes(s *config.Settings) string {
	if sag := sagOf(s); sag != nil && sag.Memory != nil {
		return fmtPtrInt(sag.Memory.MaxRunes)
	}
	return ""
}

func sagPreferDiscovered(s *config.Settings) string {
	if sag := sagOf(s); sag != nil {
		return fmtPtrBool(sag.ContextLimitPreferDiscovered)
	}
	return ""
}

func sagDefaultMode(s *config.Settings) string {
	if sag := sagOf(s); sag != nil {
		return sag.DefaultMode
	}
	return ""
}

func uiScreen(s *config.Settings) string {
	if s == nil {
		return ""
	}
	return s.UI().Screen
}

func uiLaunch(s *config.Settings) string {
	if s == nil {
		return ""
	}
	return s.UI().Launch
}

func uiMouse(s *config.Settings) string {
	if s == nil || s.UI().Mouse == nil {
		return ""
	}
	return fmtBool(*s.UI().Mouse)
}

func projectUITheme(s *config.Settings) string {
	if s == nil {
		return ""
	}
	return s.UI().Theme
}

func uiBool(s *config.Settings, field string) string {
	if s == nil {
		return ""
	}
	ui := s.UI()
	switch field {
	case "showThinking":
		return fmtBool(ui.ShowThinking)
	case "hideBanner":
		return fmtBool(ui.HideBanner)
	case "toolkitChecklistDismissed":
		return fmtBool(ui.ToolkitChecklistDismissed)
	case "escapeAtOnPaste":
		return fmtBool(ui.EscapeAtOnPaste)
	default:
		return ""
	}
}

func uiFontSize(s *config.Settings, field string) string {
	if s == nil {
		return ""
	}
	ui := s.UI()
	switch field {
	case "fontSize":
		if ui.FontSize > 0 {
			return strconv.Itoa(ui.FontSize)
		}
	case "codeFontSize":
		if ui.CodeFontSize > 0 {
			return strconv.Itoa(ui.CodeFontSize)
		}
	}
	return ""
}

func filesExcludeValue(s *config.Settings) string {
	if s == nil {
		return ""
	}
	fs := s.Files()
	if fs.Exclude == nil {
		return ""
	}
	return strings.Join(fs.Exclude, ", ")
}

func boundaryEnforce(s *config.Settings) string {
	if s == nil || s.Security == nil || s.Security.ProjectBoundary == nil {
		return ""
	}
	return fmtPtrBool(s.Security.ProjectBoundary.Enforce)
}

func snapCfg(s *config.Settings) *config.SagittariusSnapshotConfig {
	if sag := sagOf(s); sag != nil {
		return sag.Snapshots
	}
	return nil
}

func snapEnabled(s *config.Settings) string {
	if c := snapCfg(s); c != nil {
		return fmtPtrBool(c.Enabled)
	}
	return ""
}

func snapMaxBytes(s *config.Settings) string {
	if c := snapCfg(s); c != nil {
		return fmtPtrInt(c.MaxFileBytes)
	}
	return ""
}

func verifyCfg(s *config.Settings) *config.SagittariusVerifyConfig {
	if sag := sagOf(s); sag != nil {
		return sag.Verify
	}
	return nil
}

func verifyAllowFix(s *config.Settings) string {
	if c := verifyCfg(s); c != nil {
		return fmtPtrBool(c.AllowFix)
	}
	return ""
}

func verifySuggest(s *config.Settings) string {
	if c := verifyCfg(s); c != nil {
		return fmtPtrBool(c.SuggestAfterWrite)
	}
	return ""
}

func verifyAutoCheck(s *config.Settings) string {
	if c := verifyCfg(s); c != nil {
		return fmtPtrBool(c.AutoCheckAfterWrite)
	}
	return ""
}

func verifyModuleWide(s *config.Settings) string {
	if c := verifyCfg(s); c != nil {
		return fmtPtrBool(c.AutoCheckModuleWide)
	}
	return ""
}

func verifyTimeout(s *config.Settings) string {
	if c := verifyCfg(s); c != nil {
		return fmtPtrInt(c.AutoCheckTimeoutSeconds)
	}
	return ""
}

func verifyRepoLocal(s *config.Settings) string {
	if c := verifyCfg(s); c != nil {
		return fmtPtrStr(c.RepoLocalTools)
	}
	return ""
}

func verifyEditLoop(s *config.Settings) string {
	if c := verifyCfg(s); c != nil {
		return fmtPtrInt(c.EditLoopThreshold)
	}
	return ""
}

func goalCfg(s *config.Settings) *config.SagittariusGoalConfig {
	if sag := sagOf(s); sag != nil {
		return sag.Goal
	}
	return nil
}

func goalMaxTurns(s *config.Settings) string {
	if c := goalCfg(s); c != nil {
		return fmtPtrInt(c.MaxTurns)
	}
	return ""
}

func goalEvalProvider(s *config.Settings) string {
	if c := goalCfg(s); c != nil {
		return c.EvaluatorProvider
	}
	return ""
}

func goalEvalModel(s *config.Settings) string {
	if c := goalCfg(s); c != nil {
		return c.EvaluatorModel
	}
	return ""
}

func goalEvalTimeout(s *config.Settings) string {
	if c := goalCfg(s); c != nil {
		return fmtPtrInt(c.EvaluatorTimeout)
	}
	return ""
}

func goalEvalMaxToolRounds(s *config.Settings) string {
	if c := goalCfg(s); c != nil {
		return fmtPtrInt(c.EvaluatorMaxToolRounds)
	}
	return ""
}

func subEnabled(s *config.Settings) string {
	if sag := sagOf(s); sag != nil && sag.Subagents != nil {
		return fmtPtrBool(sag.Subagents.Enabled)
	}
	return ""
}

func subResearchEnabled(s *config.Settings) string {
	if cls := existingSubagentClass(s, config.SubagentResearch); cls != nil {
		return fmtPtrBool(cls.Enabled)
	}
	return ""
}

func subCodingEnabled(s *config.Settings) string {
	if cls := existingSubagentClass(s, config.SubagentCoding); cls != nil {
		return fmtPtrBool(cls.Enabled)
	}
	return ""
}

func subReviewerEnabled(s *config.Settings) string {
	if cls := existingSubagentClass(s, config.SubagentReviewer); cls != nil {
		return fmtPtrBool(cls.Enabled)
	}
	return ""
}

func subMaxFixRounds(s *config.Settings) string {
	if cls := existingSubagentClass(s, config.SubagentReviewer); cls != nil {
		return fmtPtrInt(cls.MaxFixRounds)
	}
	return ""
}

func subReasoningEffort(s *config.Settings, class config.SubagentClass) string {
	if cls := existingSubagentClass(s, class); cls != nil {
		return cls.ReasoningEffort
	}
	return ""
}

func subagentClassForKey(key string) config.SubagentClass {
	switch {
	case strings.HasPrefix(key, "sagittarius.subagents.coding."):
		return config.SubagentCoding
	case strings.HasPrefix(key, "sagittarius.subagents.reviewer."):
		return config.SubagentReviewer
	default:
		return config.SubagentResearch
	}
}

func subMaxAttempts(s *config.Settings) string {
	if sag := sagOf(s); sag != nil && sag.Subagents != nil {
		return fmtPtrInt(sag.Subagents.MaxAttempts)
	}
	return ""
}

func subMaxConcurrent(s *config.Settings) string {
	if sag := sagOf(s); sag != nil && sag.Subagents != nil {
		return fmtPtrInt(sag.Subagents.MaxConcurrent)
	}
	return ""
}

func subMaxToolRounds(s *config.Settings) string {
	if sag := sagOf(s); sag != nil && sag.Subagents != nil {
		return fmtPtrInt(sag.Subagents.MaxToolRounds)
	}
	return ""
}

// existingSubagentClass reads a class block without creating one, so a read
// never marks the key as defined in this scope.
func existingSubagentClass(s *config.Settings, class config.SubagentClass) *config.SagittariusSubagentClass {
	sag := sagOf(s)
	if sag == nil || sag.Subagents == nil {
		return nil
	}
	switch class {
	case config.SubagentCoding:
		return sag.Subagents.Coding
	case config.SubagentReviewer:
		return sag.Subagents.Reviewer
	default:
		return sag.Subagents.Research
	}
}

// subagentClassSlot returns the class block for a settings key, creating the
// intermediate structs so a write to an untouched document works.
func subagentClassSlot(s *config.Settings, key string) *config.SagittariusSubagentClass {
	if s.Sagittarius == nil {
		s.Sagittarius = &config.SagittariusSettings{}
	}
	if s.Sagittarius.Subagents == nil {
		s.Sagittarius.Subagents = &config.SagittariusSubagents{}
	}
	subs := s.Sagittarius.Subagents
	switch subagentClassForKey(key) {
	case config.SubagentCoding:
		if subs.Coding == nil {
			subs.Coding = &config.SagittariusSubagentClass{}
		}
		return subs.Coding
	case config.SubagentReviewer:
		if subs.Reviewer == nil {
			subs.Reviewer = &config.SagittariusSubagentClass{}
		}
		return subs.Reviewer
	default:
		if subs.Research == nil {
			subs.Research = &config.SagittariusSubagentClass{}
		}
		return subs.Research
	}
}

func scriptEnabled(s *config.Settings) string {
	if sag := sagOf(s); sag != nil {
		return fmtPtrBool(sag.ScriptToolEnabled)
	}
	return ""
}

func scratchpadEnabled(s *config.Settings) string {
	if sag := sagOf(s); sag != nil {
		return fmtPtrBool(sag.ScratchpadEnabled)
	}
	return ""
}

func skillsEnabled(s *config.Settings) string {
	if sag := sagOf(s); sag != nil {
		return fmtPtrBool(sag.SkillsEnabled)
	}
	return ""
}

func gcOf(s *config.Settings) *config.SagittariusGoogleChatConfig {
	if sag := sagOf(s); sag != nil && sag.Chat != nil {
		return sag.Chat.GoogleChat
	}
	return nil
}

func ensureGoogleChat(s *config.Settings) *config.SagittariusGoogleChatConfig {
	if s.Sagittarius == nil {
		s.Sagittarius = &config.SagittariusSettings{}
	}
	if s.Sagittarius.Chat == nil {
		s.Sagittarius.Chat = &config.SagittariusChatConfig{}
	}
	if s.Sagittarius.Chat.GoogleChat == nil {
		s.Sagittarius.Chat.GoogleChat = &config.SagittariusGoogleChatConfig{}
	}
	return s.Sagittarius.Chat.GoogleChat
}

func gcEnabled(s *config.Settings) string {
	if gc := gcOf(s); gc != nil {
		return fmtPtrBool(gc.Enabled)
	}
	return ""
}

func gcSpaceID(s *config.Settings) string {
	if gc := gcOf(s); gc != nil {
		return gc.SpaceID
	}
	return ""
}

func gcAuthorizedUsers(s *config.Settings) string {
	if gc := gcOf(s); gc != nil && len(gc.AuthorizedUsers) > 0 {
		return strings.Join(gc.AuthorizedUsers, ", ")
	}
	return ""
}

func gcProjectID(s *config.Settings) string {
	if gc := gcOf(s); gc != nil {
		return gc.ProjectID
	}
	return ""
}

func gcSubscriptionID(s *config.Settings) string {
	if gc := gcOf(s); gc != nil {
		return gc.SubscriptionID
	}
	return ""
}

func gcCredentialsFile(s *config.Settings) string {
	if gc := gcOf(s); gc != nil {
		return gc.CredentialsFile
	}
	return ""
}

func gcMaxResultRunes(s *config.Settings) string {
	if gc := gcOf(s); gc != nil && gc.MaxResultRunes != nil {
		return strconv.Itoa(*gc.MaxResultRunes)
	}
	return ""
}

func gcConfirmTimeout(s *config.Settings) string {
	if gc := gcOf(s); gc != nil && gc.ConfirmTimeout != nil {
		return strconv.Itoa(*gc.ConfirmTimeout)
	}
	return ""
}

func sessAutoTitle(s *config.Settings) string {
	if sag := sagOf(s); sag != nil && sag.Sessions != nil {
		return fmtPtrStr(sag.Sessions.AutoTitle)
	}
	return ""
}

func sessRecordReasoning(s *config.Settings) string {
	if sag := sagOf(s); sag != nil && sag.Sessions != nil {
		return fmtPtrBool(sag.Sessions.RecordReasoning)
	}
	return ""
}

func editEnabled(s *config.Settings) string {
	if sag := sagOf(s); sag != nil && sag.Edit != nil {
		return fmtPtrBool(sag.Edit.Enabled)
	}
	return ""
}

func symbolsEnabled(s *config.Settings) string {
	if sag := sagOf(s); sag != nil && sag.Symbols != nil {
		return fmtPtrBool(sag.Symbols.Enabled)
	}
	return ""
}

func symbolsPreferGopls(s *config.Settings) string {
	if sag := sagOf(s); sag != nil && sag.Symbols != nil {
		return fmtPtrBool(sag.Symbols.PreferGopls)
	}
	return ""
}

func editorLSPEnabled(s *config.Settings) string {
	if sag := sagOf(s); sag != nil && sag.EditorLSP != nil {
		return fmtPtrBool(sag.EditorLSP.Enabled)
	}
	return ""
}

func pruneSchemas(s *config.Settings) string {
	if sag := sagOf(s); sag != nil && sag.MCP != nil {
		return fmtPtrBool(sag.MCP.PruneToolSchemas)
	}
	return ""
}

func rawDaemonTCP(s *config.Settings) *config.DaemonTCPSettings {
	if s == nil || len(s.Raw) == 0 {
		return nil
	}
	raw, ok := s.Raw["daemon"]
	if !ok || len(raw) == 0 {
		return nil
	}
	var ds config.DaemonSettings
	if err := json.Unmarshal(raw, &ds); err != nil {
		return nil
	}
	return ds.TCP
}

func daemonTCPEnabled(s *config.Settings) string {
	if tcp := rawDaemonTCP(s); tcp != nil {
		return strconv.FormatBool(tcp.Enabled)
	}
	return ""
}

func daemonTCPListen(s *config.Settings) string {
	if tcp := rawDaemonTCP(s); tcp != nil {
		return strings.TrimSpace(tcp.Listen)
	}
	return ""
}
