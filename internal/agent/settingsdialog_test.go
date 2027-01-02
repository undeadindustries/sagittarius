package agent

import (
	"encoding/json"
	"strconv"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/ui/settingsdialog"
)

func TestApplySettingValueEditAndSubagents(t *testing.T) {
	s := &config.Settings{}

	// Test Edit toggle
	if err := applySettingValue(s, "sagittarius.edit.enabled", "true"); err != nil {
		t.Fatalf("apply edit.enabled: %v", err)
	}
	if s.Sagittarius == nil || s.Sagittarius.Edit == nil || s.Sagittarius.Edit.Enabled == nil || *s.Sagittarius.Edit.Enabled != true {
		t.Errorf("edit.enabled was not set to true")
	}

	// Clear Edit toggle
	if err := clearSettingValue(s, "sagittarius.edit.enabled"); err != nil {
		t.Fatalf("clear edit.enabled: %v", err)
	}
	if s.Sagittarius.Edit.Enabled != nil {
		t.Errorf("edit.enabled was not cleared")
	}

	// Test Subagents toggle
	if err := applySettingValue(s, "sagittarius.subagents.enabled", "true"); err != nil {
		t.Fatalf("apply subagents.enabled: %v", err)
	}
	if s.Sagittarius == nil || s.Sagittarius.Subagents == nil || s.Sagittarius.Subagents.Enabled == nil || *s.Sagittarius.Subagents.Enabled != true {
		t.Errorf("subagents.enabled was not set to true")
	}

	// Clear Subagents toggle
	if err := clearSettingValue(s, "sagittarius.subagents.enabled"); err != nil {
		t.Fatalf("clear subagents.enabled: %v", err)
	}
	if s.Sagittarius.Subagents.Enabled != nil {
		t.Errorf("subagents.enabled was not cleared")
	}
}

// The two classes are separate switches on purpose: enabling research must
// never hand the model a write-capable child, so each key has to land in its
// own block and clear independently.
func TestApplySettingValueSubagentClasses(t *testing.T) {
	s := &config.Settings{}

	if err := applySettingValue(s, "sagittarius.subagents.research.enabled", "true"); err != nil {
		t.Fatalf("apply research.enabled: %v", err)
	}
	subs := s.Sagittarius.Subagents
	if subs.Research == nil || subs.Research.Enabled == nil || !*subs.Research.Enabled {
		t.Fatalf("research.enabled not set: %+v", subs.Research)
	}
	if subs.Coding != nil {
		t.Error("enabling research must not create a coding block")
	}
	if subs.Enabled != nil {
		t.Error("enabling research must not touch the legacy switch")
	}

	if err := applySettingValue(s, "sagittarius.subagents.coding.enabled", "true"); err != nil {
		t.Fatalf("apply coding.enabled: %v", err)
	}
	if subs.Coding == nil || subs.Coding.Enabled == nil || !*subs.Coding.Enabled {
		t.Fatalf("coding.enabled not set: %+v", subs.Coding)
	}

	if err := clearSettingValue(s, "sagittarius.subagents.coding.enabled"); err != nil {
		t.Fatalf("clear coding.enabled: %v", err)
	}
	if subs.Coding.Enabled != nil {
		t.Error("coding.enabled was not cleared")
	}
	if subs.Research.Enabled == nil || !*subs.Research.Enabled {
		t.Error("clearing coding cleared research too")
	}
}

// Clearing a class that was never set must not fabricate the block, or the row
// would report itself as defined in this scope afterwards (AD-129).
func TestClearSubagentClassOnEmptyDocument(t *testing.T) {
	s := &config.Settings{}
	if err := clearSettingValue(s, "sagittarius.subagents.coding.enabled"); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if s.Sagittarius != nil && s.Sagittarius.Subagents != nil {
		t.Errorf("clear created a subagents block: %+v", s.Sagittarius.Subagents)
	}
}

func TestApplySettingValueDefaultMode(t *testing.T) {
	s := &config.Settings{}

	if err := applySettingValue(s, "sagittarius.defaultMode", "plan"); err != nil {
		t.Fatalf("apply defaultMode: %v", err)
	}
	if s.Sagittarius == nil || s.Sagittarius.DefaultMode != "plan" {
		t.Errorf("defaultMode = %q, want plan", s.Sagittarius.DefaultMode)
	}

	if err := clearSettingValue(s, "sagittarius.defaultMode"); err != nil {
		t.Fatalf("clear defaultMode: %v", err)
	}
	if s.Sagittarius.DefaultMode != "" {
		t.Errorf("defaultMode was not cleared, got %q", s.Sagittarius.DefaultMode)
	}
}

func TestApplySettingValueGoal(t *testing.T) {
	s := &config.Settings{}

	if err := applySettingValue(s, "sagittarius.goal.evaluatorModel", "qwen/qwen3.5-122b"); err != nil {
		t.Fatalf("apply evaluatorModel: %v", err)
	}
	if s.Sagittarius.Goal.EvaluatorModel != "qwen/qwen3.5-122b" {
		t.Fatalf("evaluatorModel = %q", s.Sagittarius.Goal.EvaluatorModel)
	}

	if err := applySettingValue(s, "sagittarius.goal.evaluatorProvider", "openrouter"); err != nil {
		t.Fatalf("apply evaluatorProvider: %v", err)
	}
	if s.Sagittarius.Goal.EvaluatorProvider != "openrouter" {
		t.Fatalf("evaluatorProvider = %q", s.Sagittarius.Goal.EvaluatorProvider)
	}

	if err := applySettingValue(s, "sagittarius.goal.evaluatorTimeout", "180"); err != nil {
		t.Fatalf("apply evaluatorTimeout: %v", err)
	}
	if s.Sagittarius.Goal.EvaluatorTimeout == nil || *s.Sagittarius.Goal.EvaluatorTimeout != 180 {
		t.Fatalf("evaluatorTimeout = %v", s.Sagittarius.Goal.EvaluatorTimeout)
	}

	if err := applySettingValue(s, "sagittarius.goal.maxTurns", "10"); err != nil {
		t.Fatalf("apply maxTurns: %v", err)
	}
	if s.Sagittarius.Goal.MaxTurns == nil || *s.Sagittarius.Goal.MaxTurns != 10 {
		t.Fatalf("maxTurns = %v", s.Sagittarius.Goal.MaxTurns)
	}

	if err := clearSettingValue(s, "sagittarius.goal.evaluatorModel"); err != nil {
		t.Fatalf("clear evaluatorModel: %v", err)
	}
	if s.Sagittarius.Goal.EvaluatorModel != "" {
		t.Fatalf("evaluatorModel not cleared: %q", s.Sagittarius.Goal.EvaluatorModel)
	}
	if err := clearSettingValue(s, "sagittarius.goal.evaluatorTimeout"); err != nil {
		t.Fatalf("clear evaluatorTimeout: %v", err)
	}
	if s.Sagittarius.Goal.EvaluatorTimeout != nil {
		t.Fatal("evaluatorTimeout not cleared")
	}
}

func TestApplySettingValueMaxToolRounds(t *testing.T) {
	s := &config.Settings{}

	if err := applySettingValue(s, "sagittarius.maxToolRounds", "0"); err != nil {
		t.Fatalf("apply 0: %v", err)
	}
	if s.Sagittarius.MaxToolRounds == nil || *s.Sagittarius.MaxToolRounds != 0 {
		t.Fatalf("MaxToolRounds = %v, want 0", s.Sagittarius.MaxToolRounds)
	}

	if err := applySettingValue(s, "sagittarius.maxToolRounds", "250"); err != nil {
		t.Fatalf("apply 250: %v", err)
	}
	if s.Sagittarius.MaxToolRounds == nil || *s.Sagittarius.MaxToolRounds != 250 {
		t.Fatalf("MaxToolRounds = %v, want 250", s.Sagittarius.MaxToolRounds)
	}

	if err := applySettingValue(s, "sagittarius.maxToolRounds", "-1"); err == nil {
		t.Fatal("expected error for negative maxToolRounds")
	}
	if s.Sagittarius.MaxToolRounds == nil || *s.Sagittarius.MaxToolRounds != 250 {
		t.Fatalf("rejected value mutated MaxToolRounds to %v", s.Sagittarius.MaxToolRounds)
	}
}

func TestApplySettingValueMemoryMaxRunes(t *testing.T) {
	s := &config.Settings{}

	if err := applySettingValue(s, "sagittarius.memory.maxRunes", "4096"); err != nil {
		t.Fatalf("apply 4096: %v", err)
	}
	if s.Sagittarius.Memory == nil || s.Sagittarius.Memory.MaxRunes == nil || *s.Sagittarius.Memory.MaxRunes != 4096 {
		t.Fatalf("Memory.MaxRunes = %v, want 4096", s.Sagittarius.Memory)
	}

	// 0 is unlimited, not invalid (the AD-122 maxToolRounds convention).
	if err := applySettingValue(s, "sagittarius.memory.maxRunes", "0"); err != nil {
		t.Fatalf("apply 0: %v", err)
	}
	if *s.Sagittarius.Memory.MaxRunes != 0 {
		t.Fatalf("Memory.MaxRunes = %v, want 0", *s.Sagittarius.Memory.MaxRunes)
	}

	if err := applySettingValue(s, "sagittarius.memory.maxRunes", "-1"); err == nil {
		t.Fatal("expected error for a negative cap")
	}
	if *s.Sagittarius.Memory.MaxRunes != 0 {
		t.Fatalf("rejected value mutated Memory.MaxRunes to %v", *s.Sagittarius.Memory.MaxRunes)
	}

	if err := clearSettingValue(s, "sagittarius.memory.maxRunes"); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if s.Sagittarius.Memory.MaxRunes != nil {
		t.Fatalf("clear should unset the key, got %v", *s.Sagittarius.Memory.MaxRunes)
	}
	if got := config.ResolveMemoryMaxRunes(s.Sagittarius); got != config.DefaultMemoryMaxRunes {
		t.Fatalf("after clear, resolver = %d, want the compiled-in default %d", got, config.DefaultMemoryMaxRunes)
	}
}

func TestApplySettingValueDefaultModeRejectsUnknownValue(t *testing.T) {
	s := &config.Settings{}

	if err := applySettingValue(s, "sagittarius.defaultMode", "yolo"); err == nil {
		t.Fatal("expected an error for an unrecognized mode name")
	}
	if s.Sagittarius != nil && s.Sagittarius.DefaultMode != "" {
		t.Errorf("expected no mutation on a rejected value, got %q", s.Sagittarius.DefaultMode)
	}
}

func TestListSettingsEmptyDocumentDefaults(t *testing.T) {
	docs := loadEmptyDocs(t)
	entries := listSettings(docs, config.ScopeGlobal)

	boolRow := mustEntry(t, entries, "sagittarius.edit.enabled")
	if boolRow.Value != "" {
		t.Errorf("edit.enabled Value = %q, want empty", boolRow.Value)
	}
	if boolRow.DefaultValue != "true" {
		t.Errorf("edit.enabled DefaultValue = %q, want true", boolRow.DefaultValue)
	}
	if boolRow.DefinedHere || boolRow.Inherited {
		t.Errorf("edit.enabled DefinedHere=%v Inherited=%v, want both false", boolRow.DefinedHere, boolRow.Inherited)
	}

	intRow := mustEntry(t, entries, "sagittarius.maxToolRounds")
	wantRounds := strconv.Itoa(config.ResolveMaxToolRounds(nil, tools.MaxToolRounds))
	if intRow.DefaultValue != wantRounds {
		t.Errorf("maxToolRounds DefaultValue = %q, want %q", intRow.DefaultValue, wantRounds)
	}
	if intRow.Value != "" {
		t.Errorf("maxToolRounds Value = %q, want empty", intRow.Value)
	}

	enumRow := mustEntry(t, entries, "sagittarius.defaultMode")
	if enumRow.DefaultValue != "agent" {
		t.Errorf("defaultMode DefaultValue = %q, want agent", enumRow.DefaultValue)
	}
	if enumRow.Value != "" {
		t.Errorf("defaultMode Value = %q, want empty", enumRow.Value)
	}
}

func TestListSettingsInheritsFromGlobal(t *testing.T) {
	docs := loadEmptyDocs(t)
	if err := applySettingValue(docs.Global, "sagittarius.edit.enabled", "true"); err != nil {
		t.Fatalf("apply: %v", err)
	}
	docs.ReloadMerged()

	entries := listSettings(docs, config.ScopeProject)
	e := mustEntry(t, entries, "sagittarius.edit.enabled")
	if e.DefinedHere {
		t.Fatal("project scope should not mark edit.enabled DefinedHere")
	}
	if !e.Inherited || e.MergedValue != "true" {
		t.Fatalf("Inherited=%v MergedValue=%q, want true/true", e.Inherited, e.MergedValue)
	}
	if e.Value != "" {
		t.Fatalf("Value = %q, want empty", e.Value)
	}
}

func TestListSettingsDefinedHereIsPerKey(t *testing.T) {
	docs := loadEmptyDocs(t)
	if err := docs.Global.SetUITheme("greyscale"); err != nil {
		t.Fatalf("SetUITheme: %v", err)
	}
	docs.ReloadMerged()

	entries := listSettings(docs, config.ScopeGlobal)
	theme := mustEntry(t, entries, "ui.theme")
	if !theme.DefinedHere || theme.Value != "greyscale" {
		t.Errorf("ui.theme DefinedHere=%v Value=%q, want true/greyscale", theme.DefinedHere, theme.Value)
	}
	hide := mustEntry(t, entries, "ui.hideBanner")
	if hide.DefinedHere {
		t.Error("ui.hideBanner DefinedHere=true when only ui.theme is set")
	}
	if hide.Value != "" {
		t.Errorf("ui.hideBanner Value = %q, want empty", hide.Value)
	}
}

func TestClearSettingValueUIEscapeAtOnPasteRemovesKey(t *testing.T) {
	s := &config.Settings{}
	if err := s.SetUIEscapeAtOnPaste(true); err != nil {
		t.Fatalf("set: %v", err)
	}
	if err := clearSettingValue(s, "ui.escapeAtOnPaste"); err != nil {
		t.Fatalf("clear: %v", err)
	}
	raw, ok := s.Raw["ui"]
	if !ok {
		return
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("decode ui: %v", err)
	}
	if _, exists := obj["escapeAtOnPaste"]; exists {
		t.Fatalf("escapeAtOnPaste still present: %s", raw)
	}
}

func TestApplyAndClearSettingValueUIFontSizes(t *testing.T) {
	s := &config.Settings{}
	if err := applySettingValue(s, "ui.fontSize", "15"); err != nil {
		t.Fatalf("apply ui.fontSize=15: %v", err)
	}
	if err := applySettingValue(s, "ui.codeFontSize", "14"); err != nil {
		t.Fatalf("apply ui.codeFontSize=14: %v", err)
	}
	if got := readSettingScopeValue(s, "", "ui.fontSize"); got != "15" {
		t.Fatalf("read ui.fontSize = %q, want 15", got)
	}
	if got := readSettingScopeValue(s, "", "ui.codeFontSize"); got != "14" {
		t.Fatalf("read ui.codeFontSize = %q, want 14", got)
	}
	if err := applySettingValue(s, "ui.fontSize", "9"); err == nil {
		t.Fatal("expected error for ui.fontSize=9 (below min 10)")
	}
	if err := applySettingValue(s, "ui.codeFontSize", "25"); err == nil {
		t.Fatal("expected error for ui.codeFontSize=25 (above max 22)")
	}
	if err := clearSettingValue(s, "ui.fontSize"); err != nil {
		t.Fatalf("clear ui.fontSize: %v", err)
	}
	if got := readSettingScopeValue(s, "", "ui.fontSize"); got != "" {
		t.Fatalf("read cleared ui.fontSize = %q, want empty", got)
	}
}

func TestApplySettingValueGoogleChat(t *testing.T) {
	s := &config.Settings{}

	if err := applySettingValue(s, "sagittarius.chat.googleChat.enabled", "true"); err != nil {
		t.Fatalf("apply enabled: %v", err)
	}
	if err := applySettingValue(s, "sagittarius.chat.googleChat.spaceId", "spaces/DM123"); err != nil {
		t.Fatalf("apply spaceId: %v", err)
	}
	if err := applySettingValue(s, "sagittarius.chat.googleChat.authorizedUsers", "users/1, rob@undeadindustries.com"); err != nil {
		t.Fatalf("apply authorizedUsers: %v", err)
	}
	if err := applySettingValue(s, "sagittarius.chat.googleChat.maxResultRunes", "1500"); err != nil {
		t.Fatalf("apply maxResultRunes: %v", err)
	}

	gc := s.Sagittarius.Chat.GoogleChat
	if gc == nil || gc.Enabled == nil || !*gc.Enabled {
		t.Errorf("enabled was not set")
	}
	if gc.SpaceID != "spaces/DM123" {
		t.Errorf("spaceId = %q, want spaces/DM123", gc.SpaceID)
	}
	if len(gc.AuthorizedUsers) != 2 || gc.AuthorizedUsers[0] != "users/1" || gc.AuthorizedUsers[1] != "rob@undeadindustries.com" {
		t.Errorf("authorizedUsers = %v", gc.AuthorizedUsers)
	}
	if gc.MaxResultRunes == nil || *gc.MaxResultRunes != 1500 {
		t.Errorf("maxResultRunes = %v", gc.MaxResultRunes)
	}

	// Test clear
	if err := clearSettingValue(s, "sagittarius.chat.googleChat.enabled"); err != nil {
		t.Fatalf("clear enabled: %v", err)
	}
	if gc.Enabled != nil {
		t.Errorf("enabled was not cleared")
	}
	if err := clearSettingValue(s, "sagittarius.chat.googleChat.spaceId"); err != nil {
		t.Fatalf("clear spaceId: %v", err)
	}
	if gc.SpaceID != "" {
		t.Errorf("spaceId was not cleared")
	}
}

func TestApplyAndClearExpandedSettingsSchemaKeys(t *testing.T) {
	cases := []struct {
		key string
		val string
	}{
		{"sagittarius.modelSwitchConfirm", "false"},
		{"sagittarius.modelSwitchConfirmTokens", "50000"},
		{"sagittarius.compression.model", "gemini-2.5-flash"},
		{"sagittarius.update.autoCheck", "false"},
		{"sagittarius.readOnly", "true"},
		{"sagittarius.goal.defaultBudget", "250000"},
		{"sagittarius.grill.specDir", "docs/custom-specs"},
		{"sagittarius.grill.maxQuestions", "12"},
		{"sagittarius.grill.recommend", "false"},
		{"sagittarius.web.searchEnabled", "false"},
		{"sagittarius.web.searchBackend", "duckduckgo"},
		{"sagittarius.web.fetchEnabled", "false"},
		{"sagittarius.web.directWebFetch", "true"},
		{"sagittarius.web.utilityModel", "gemini-2.5-flash"},
		{"sagittarius.web.maxFetchBytes", "524288"},
		{config.FilesHotExitKey, config.FilesHotExitOff},
		{config.FilesAutoSaveKey, config.FilesAutoSaveAfterDelay},
		{config.FilesAutoSaveDelayKey, "2500"},
		{config.EditorMinimapKey, config.EditorMinimapAlways},
	}
	for _, tc := range cases {
		t.Run(tc.key, func(t *testing.T) {
			s := &config.Settings{}
			if err := applySettingValue(s, tc.key, tc.val); err != nil {
				t.Fatalf("apply(%s=%s): %v", tc.key, tc.val, err)
			}
			if got := readSettingScopeValue(s, "", tc.key); got != tc.val {
				t.Fatalf("read(%s) = %q, want %q", tc.key, got, tc.val)
			}
			if err := clearSettingValue(s, tc.key); err != nil {
				t.Fatalf("clear(%s): %v", tc.key, err)
			}
			if got := readSettingScopeValue(s, "", tc.key); got != "" {
				t.Fatalf("read after clear(%s) = %q, want empty", tc.key, got)
			}
		})
	}
}

func TestSettingsDialogSkillsEnabled(t *testing.T) {
	docs := loadEmptyDocs(t)
	entry := mustEntry(t, listSettings(docs, config.ScopeGlobal), "sagittarius.skillsEnabled")
	if entry.DefaultValue != "true" {
		t.Errorf("DefaultValue = %q, want \"true\"", entry.DefaultValue)
	}
	if entry.Value != "" {
		t.Errorf("Value = %q, want empty", entry.Value)
	}

	s := &config.Settings{}
	if err := applySettingValue(s, "sagittarius.skillsEnabled", "false"); err != nil {
		t.Fatalf("apply skillsEnabled: %v", err)
	}
	if s.Sagittarius == nil || s.Sagittarius.SkillsEnabled == nil || *s.Sagittarius.SkillsEnabled {
		t.Fatalf("skillsEnabled not set to false: %+v", s.Sagittarius)
	}
	if got := skillsEnabled(s); got != "false" {
		t.Errorf("skillsEnabled(s) = %q, want \"false\"", got)
	}
	if err := clearSettingValue(s, "sagittarius.skillsEnabled"); err != nil {
		t.Fatalf("clear skillsEnabled: %v", err)
	}
	if s.Sagittarius.SkillsEnabled != nil {
		t.Errorf("skillsEnabled was not cleared")
	}
}

func TestScopedSettingsFilesHotExitGlobalOnly(t *testing.T) {
	docs := loadEmptyDocs(t)

	if _, err := ApplyScopedSetting(t.Context(), docs, config.ScopeProject, 0, config.FilesHotExitKey, config.FilesHotExitOff); err == nil {
		t.Fatal("expected error writing global-only files.hotExit to project scope")
	}
	if _, err := ClearScopedSetting(t.Context(), docs, config.ScopeProject, 0, config.FilesHotExitKey); err == nil {
		t.Fatal("expected error clearing global-only files.hotExit in project scope")
	}
	if _, err := ApplyScopedSetting(t.Context(), docs, config.ScopeGlobal, 0, config.FilesHotExitKey, config.FilesHotExitOff); err != nil {
		t.Fatalf("apply files.hotExit to global scope: %v", err)
	}
	if _, err := ApplyScopedSetting(t.Context(), docs, config.ScopeProject, 0, config.FilesAutoSaveKey, config.FilesAutoSaveAfterDelay); err != nil {
		t.Fatalf("apply files.autoSave to project scope: %v", err)
	}
	if _, err := ApplyScopedSetting(t.Context(), docs, config.ScopeProject, 0, config.FilesAutoSaveDelayKey, "3000"); err != nil {
		t.Fatalf("apply files.autoSaveDelay to project scope: %v", err)
	}

	projEntries := listSettings(docs, config.ScopeProject)
	hotExitEntry := mustEntry(t, projEntries, config.FilesHotExitKey)
	if !hotExitEntry.ReadOnly {
		t.Fatal("expected files.hotExit to be ReadOnly in project scope")
	}
	if hotExitEntry.MergedValue != config.FilesHotExitOff || !hotExitEntry.Inherited {
		t.Fatalf("project hotExit = %+v, want inherited %q", hotExitEntry, config.FilesHotExitOff)
	}
	autoSaveEntry := mustEntry(t, projEntries, config.FilesAutoSaveKey)
	if autoSaveEntry.ReadOnly || autoSaveEntry.Value != config.FilesAutoSaveAfterDelay {
		t.Fatalf("project autoSave = %+v, want editable %q", autoSaveEntry, config.FilesAutoSaveAfterDelay)
	}
}

func TestScopedSettingsEditorMinimapGlobalOnly(t *testing.T) {
	docs := loadEmptyDocs(t)

	if _, err := ApplyScopedSetting(t.Context(), docs, config.ScopeProject, 0, config.EditorMinimapKey, config.EditorMinimapNever); err == nil {
		t.Fatal("expected error writing global-only editor.minimap to project scope")
	}
	if _, err := ClearScopedSetting(t.Context(), docs, config.ScopeProject, 0, config.EditorMinimapKey); err == nil {
		t.Fatal("expected error clearing global-only editor.minimap in project scope")
	}
	if _, err := ApplyScopedSetting(t.Context(), docs, config.ScopeGlobal, 0, config.EditorMinimapKey, config.EditorMinimapNever); err != nil {
		t.Fatalf("apply editor.minimap to global scope: %v", err)
	}

	projEntries := listSettings(docs, config.ScopeProject)
	minimapEntry := mustEntry(t, projEntries, config.EditorMinimapKey)
	if !minimapEntry.ReadOnly {
		t.Fatal("expected editor.minimap to be ReadOnly in project scope")
	}
	if minimapEntry.MergedValue != config.EditorMinimapNever || !minimapEntry.Inherited {
		t.Fatalf("project minimap = %+v, want inherited %q", minimapEntry, config.EditorMinimapNever)
	}
}

func TestSubagentReasoningEffortSettingsRoundTrip(t *testing.T) {
	keys := []string{
		"sagittarius.subagents.default.reasoningEffort",
		"sagittarius.subagents.research.reasoningEffort",
		"sagittarius.subagents.coding.reasoningEffort",
		"sagittarius.subagents.reviewer.reasoningEffort",
	}
	for _, key := range keys {
		t.Run(key, func(t *testing.T) {
			s := &config.Settings{}
			// Clearing on an empty document must not fabricate a class block.
			if err := clearSettingValue(s, key); err != nil {
				t.Fatalf("clear(%s) on empty: %v", key, err)
			}
			if s.Sagittarius != nil && s.Sagittarius.Subagents != nil &&
				(s.Sagittarius.Subagents.Research != nil || s.Sagittarius.Subagents.Coding != nil || s.Sagittarius.Subagents.Reviewer != nil) {
				t.Fatalf("clear(%s) fabricated empty class block: %+v", key, s.Sagittarius.Subagents)
			}
			if err := applySettingValue(s, key, "HIGH"); err != nil {
				t.Fatalf("apply(%s=HIGH): %v", key, err)
			}
			if got := readSettingScopeValue(s, "", key); got != "high" {
				t.Fatalf("read(%s) = %q, want high", key, got)
			}
			if err := applySettingValue(s, key, "bogus"); err == nil {
				t.Fatalf("expected error for invalid reasoningEffort on %s", key)
			}
			// Explicit "default" persists so Project scope can override Global pins
			// and TUI enum cycling can step past "default" to none..medium.
			if err := applySettingValue(s, key, "default"); err != nil {
				t.Fatalf("apply(%s=default): %v", key, err)
			}
			if got := readSettingScopeValue(s, "", key); got != "default" {
				t.Fatalf("read(%s=default) = %q, want default", key, got)
			}
			if err := clearSettingValue(s, key); err != nil {
				t.Fatalf("clear(%s): %v", key, err)
			}
			if got := readSettingScopeValue(s, "", key); got != "" {
				t.Fatalf("read after clear = %q, want empty", got)
			}
		})
	}

	t.Run("project default overrides global high in scoped settings", func(t *testing.T) {
		docs := loadEmptyDocs(t)
		key := "sagittarius.subagents.reviewer.reasoningEffort"
		if _, err := ApplyScopedSetting(t.Context(), docs, config.ScopeGlobal, 0, key, "high"); err != nil {
			t.Fatalf("global apply: %v", err)
		}
		if _, err := ApplyScopedSetting(t.Context(), docs, config.ScopeProject, 0, key, "default"); err != nil {
			t.Fatalf("project apply(default): %v", err)
		}
		entry := mustEntry(t, listSettings(docs, config.ScopeProject), key)
		if !entry.DefinedHere || entry.Value != "default" || entry.EffectiveValue() != "default" {
			t.Fatalf("project entry = %+v, want DefinedHere=true Value=default", entry)
		}
		if got := config.ResolveSubagentReasoningEffort(config.SubagentReviewer, docs.Merged().Sagittarius); got != "" {
			t.Fatalf("resolved reviewer effort = %q, want empty (model default)", got)
		}
	})
}

func TestCatalogRefreshDetectsWebSearchBackendChange(t *testing.T) {
	ws, err := tools.NewWorkspace(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("NewWorkspace: %v", err)
	}
	cat, err := NewCatalog(CatalogConfig{
		Workspace:        ws,
		WebSearchEnabled: true,
		Settings: &config.Settings{
			Sagittarius: &config.SagittariusSettings{
				Web: &config.SagittariusWebConfig{
					SearchBackend: "gemini",
					FetchEnabled:  new(false),
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("NewCatalog: %v", err)
	}
	if cat.webSearchBackend != config.WebSearchBackendGemini {
		t.Fatalf("initial webSearchBackend = %q, want gemini", cat.webSearchBackend)
	}
	if !cat.needsWebUtilityClient() {
		t.Fatal("needsWebUtilityClient should be true when searchBackend=gemini")
	}
	changed := cat.RefreshBuiltinToggles(&config.Settings{
		Sagittarius: &config.SagittariusSettings{
			Web: &config.SagittariusWebConfig{
				SearchBackend: "brave",
				FetchEnabled:  new(false),
			},
		},
	})
	if !changed {
		t.Fatal("RefreshBuiltinToggles did not detect searchBackend change")
	}
	if cat.webSearchBackend != config.WebSearchBackendBrave {
		t.Fatalf("updated webSearchBackend = %q, want brave", cat.webSearchBackend)
	}
	if cat.needsWebUtilityClient() {
		t.Fatal("needsWebUtilityClient should be false when searchBackend=brave and webFetch=false")
	}

	// Updating sagittarius.web.utilityModel mid-session must report a change
	// and invalidate any cached utility client so no restart is needed.
	cat.webUtilityBuilt = true
	changed = cat.RefreshBuiltinToggles(&config.Settings{
		Sagittarius: &config.SagittariusSettings{
			Web: &config.SagittariusWebConfig{
				SearchBackend: "brave",
				FetchEnabled:  new(false),
				UtilityModel:  "gemini-3.5-flash-lite",
			},
		},
	})
	if !changed {
		t.Fatal("RefreshBuiltinToggles did not detect utilityModel change")
	}
	if cat.webUtilityModel != "gemini-3.5-flash-lite" {
		t.Fatalf("webUtilityModel = %q, want gemini-3.5-flash-lite", cat.webUtilityModel)
	}
	if cat.webUtilityBuilt {
		t.Fatal("webUtilityBuilt should be invalidated when utilityModel changes")
	}
}

func TestBraveSecretIsReadOnlyInProjectScope(t *testing.T) {
	docs := loadEmptyDocs(t)
	globalEntry := mustEntry(t, listSettings(docs, config.ScopeGlobal), config.BraveAPIKeySettingKey)
	if !globalEntry.GlobalOnly {
		t.Fatal("secrets.braveApiKey GlobalOnly = false, want true")
	}
	if globalEntry.ReadOnly {
		t.Fatal("secrets.braveApiKey should remain editable in Global scope")
	}
	projectEntry := mustEntry(t, listSettings(docs, config.ScopeProject), config.BraveAPIKeySettingKey)
	if !projectEntry.ReadOnly {
		t.Fatal("secrets.braveApiKey should be ReadOnly in Project scope")
	}
}

func loadEmptyDocs(t *testing.T) *config.Documents {
	t.Helper()
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	docs, err := config.LoadDocuments(t.TempDir())
	if err != nil {
		t.Fatalf("LoadDocuments: %v", err)
	}
	return docs
}

func mustEntry(t *testing.T, entries []settingsdialog.SettingEntry, key string) settingsdialog.SettingEntry {
	t.Helper()
	for _, e := range entries {
		if e.Key == key {
			return e
		}
	}
	t.Fatalf("missing setting %q", key)
	return settingsdialog.SettingEntry{}
}
