package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// helpers ------------------------------------------------------------------

func mustEncodeRaw(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}

// LoadDocuments tests -------------------------------------------------------

func TestLoadDocuments_NoProjectFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	workDir := t.TempDir()
	docs, err := LoadDocuments(workDir)
	if err != nil {
		t.Fatalf("LoadDocuments: %v", err)
	}
	if docs.Global == nil {
		t.Fatal("Global must not be nil")
	}
	if docs.Project != nil {
		t.Fatal("Project must be nil when no file exists")
	}
	if docs.Merged() == nil {
		t.Fatal("Merged must not be nil")
	}
}

// TestLoadDocuments_HomeDirHasNoProjectTier: launched from the home directory,
// <workDir>/.sagittarius/settings.json is the global file. It must not load as
// a second, project tier — a "project" save would overwrite the global file
// with a stale copy, and a later global save would undo it.
func TestLoadDocuments_HomeDirHasNoProjectTier(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	dir := filepath.Join(home, ".sagittarius")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	global := `{"sagittarius":{"systemPrompt":{"personality":"sysadmin","variant":"full"}}}`
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(global), 0o600); err != nil {
		t.Fatal(err)
	}

	docs, err := LoadDocuments(home)
	if err != nil {
		t.Fatalf("LoadDocuments: %v", err)
	}
	if docs.Project != nil {
		t.Error("Project must be nil when the project path is the global file")
	}
	if docs.ProjectAvailable() {
		t.Error("ProjectAvailable() = true in the home directory, want false")
	}
	if err := docs.SaveProject(); !errors.Is(err, ErrNoProjectScope) {
		t.Errorf("SaveProject err = %v, want ErrNoProjectScope", err)
	}
	if got := docs.Merged().Sagittarius.SystemPrompt.Personality; got != "sysadmin" {
		t.Errorf("merged personality = %q, want the global sysadmin", got)
	}

	// A real project below home keeps its own tier.
	sub := filepath.Join(home, "src", "app")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	subDocs, err := LoadDocuments(sub)
	if err != nil {
		t.Fatalf("LoadDocuments(sub): %v", err)
	}
	if !subDocs.ProjectAvailable() {
		t.Error("ProjectAvailable() = false for a project below home, want true")
	}
}

func TestLoadDocuments_WithProjectFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	workDir := t.TempDir()
	projectDir := filepath.Join(workDir, ".sagittarius")
	if err := os.MkdirAll(projectDir, 0o700); err != nil {
		t.Fatal(err)
	}
	projectSettings := `{"sagittarius":{"systemPrompt":{"personality":"sysadmin","variant":"lite"}}}`
	if err := os.WriteFile(filepath.Join(projectDir, "settings.json"), []byte(projectSettings), 0o600); err != nil {
		t.Fatal(err)
	}

	docs, err := LoadDocuments(workDir)
	if err != nil {
		t.Fatalf("LoadDocuments: %v", err)
	}
	if docs.Project == nil {
		t.Fatal("Project must not be nil when file exists")
	}
	// Merged should have the project personality.
	merged := docs.Merged()
	if merged.Sagittarius == nil || merged.Sagittarius.SystemPrompt == nil {
		t.Fatal("Merged.Sagittarius.SystemPrompt must not be nil")
	}
	if got := merged.Sagittarius.SystemPrompt.Personality; got != "sysadmin" {
		t.Fatalf("Merged personality = %q, want %q", got, "sysadmin")
	}
	if got := merged.Sagittarius.SystemPrompt.Variant; got != "lite" {
		t.Fatalf("Merged variant = %q, want %q", got, "lite")
	}
}

// mergeSettings precedence -------------------------------------------------

func TestMergeSettings_ProjectWinsScalar(t *testing.T) {
	global := &Settings{
		Sagittarius: &SagittariusSettings{DefaultModel: "global-model"},
		Raw:         map[string]json.RawMessage{},
	}
	project := &Settings{
		Sagittarius: &SagittariusSettings{DefaultModel: "project-model"},
		Raw:         map[string]json.RawMessage{},
	}
	merged := mergeSettings(global, project)
	if got := merged.Sagittarius.DefaultModel; got != "project-model" {
		t.Fatalf("DefaultModel = %q, want project-model", got)
	}
}

func TestMergeSettings_GlobalUsedWhenProjectEmpty(t *testing.T) {
	global := &Settings{
		Sagittarius: &SagittariusSettings{DefaultModel: "global-model"},
		Raw:         map[string]json.RawMessage{},
	}
	project := &Settings{
		Sagittarius: &SagittariusSettings{}, // DefaultModel empty
		Raw:         map[string]json.RawMessage{},
	}
	merged := mergeSettings(global, project)
	if got := merged.Sagittarius.DefaultModel; got != "global-model" {
		t.Fatalf("DefaultModel = %q, want global-model", got)
	}
}

func TestMergeSettings_NilProject(t *testing.T) {
	global := &Settings{
		Sagittarius: &SagittariusSettings{DefaultModel: "global-model"},
		Raw:         map[string]json.RawMessage{},
	}
	merged := mergeSettings(global, nil)
	if merged != global {
		t.Fatal("mergeSettings with nil project must return global unchanged")
	}
}

func TestMergeSettings_ModeOverride(t *testing.T) {
	global := &Settings{
		Sagittarius: &SagittariusSettings{
			Modes: &SagittariusModes{
				Plan: &SagittariusModeConfig{Model: "global-plan-model"},
			},
		},
		Raw: map[string]json.RawMessage{},
	}
	project := &Settings{
		Sagittarius: &SagittariusSettings{
			Modes: &SagittariusModes{
				Plan: &SagittariusModeConfig{Model: "project-plan-model"},
			},
		},
		Raw: map[string]json.RawMessage{},
	}
	merged := mergeSettings(global, project)
	if got := merged.Sagittarius.Modes.Plan.Model; got != "project-plan-model" {
		t.Fatalf("Plan.Model = %q, want project-plan-model", got)
	}
}

func TestMergeSettings_SecurityBoundary(t *testing.T) {
	global := &Settings{
		Security: &SecuritySettings{
			ProjectBoundary: &ProjectBoundaryConfig{Enforce: boolPtr(false)},
		},
		Raw: map[string]json.RawMessage{},
	}
	project := &Settings{
		Security: &SecuritySettings{
			ProjectBoundary: &ProjectBoundaryConfig{Enforce: boolPtr(true)},
		},
		Raw: map[string]json.RawMessage{},
	}
	merged := mergeSettings(global, project)
	if !ProjectBoundaryEnforced(merged, nil) {
		t.Fatal("expected project boundary enforced = true after merge")
	}
}

func TestMergeSettings_SnapshotMerge(t *testing.T) {
	global := &Settings{
		Sagittarius: &SagittariusSettings{
			Snapshots: &SagittariusSnapshotConfig{Enabled: boolPtr(true), MaxFileBytes: intPtr(1024)},
		},
		Raw: map[string]json.RawMessage{},
	}
	project := &Settings{
		Sagittarius: &SagittariusSettings{
			Snapshots: &SagittariusSnapshotConfig{MaxFileBytes: intPtr(2048)},
		},
		Raw: map[string]json.RawMessage{},
	}
	merged := mergeSettings(global, project)
	if !SnapshotsEnabled(merged, nil) {
		t.Fatal("expected snapshots enabled (inherited from global)")
	}
	if got := SnapshotMaxFileBytes(merged, nil); got != 2048 {
		t.Fatalf("MaxFileBytes = %d, want 2048", got)
	}
}

// MCP shallow merge --------------------------------------------------------

func TestMergeMCPServersRaw(t *testing.T) {
	globalRaw := mustEncodeRaw(t, map[string]any{
		"serverA": map[string]any{"command": "a"},
		"serverB": map[string]any{"command": "b"},
	})
	projectRaw := mustEncodeRaw(t, map[string]any{
		"serverB": map[string]any{"command": "b-override"},
		"serverC": map[string]any{"command": "c"},
	})

	mergedRaw := mergeMCPServersRaw(globalRaw, projectRaw)
	var result map[string]map[string]any
	if err := json.Unmarshal(mergedRaw, &result); err != nil {
		t.Fatalf("unmarshal merged: %v", err)
	}

	// serverA from global
	if cmd := result["serverA"]["command"]; cmd != "a" {
		t.Fatalf("serverA.command = %v, want a", cmd)
	}
	// serverB overridden by project
	if cmd := result["serverB"]["command"]; cmd != "b-override" {
		t.Fatalf("serverB.command = %v, want b-override", cmd)
	}
	// serverC added by project
	if cmd := result["serverC"]["command"]; cmd != "c" {
		t.Fatalf("serverC.command = %v, want c", cmd)
	}
}

func TestMergeRaw_MCPServersShallowMerge(t *testing.T) {
	global := map[string]json.RawMessage{
		"mcpServers": mustEncodeRaw(t, map[string]any{
			"alpha": map[string]any{"command": "alpha-global"},
		}),
		"ui": mustEncodeRaw(t, map[string]any{"theme": "default"}),
	}
	project := map[string]json.RawMessage{
		"mcpServers": mustEncodeRaw(t, map[string]any{
			"beta": map[string]any{"command": "beta-project"},
		}),
	}

	merged := mergeRaw(global, project)

	var mcpResult map[string]map[string]any
	if err := json.Unmarshal(merged["mcpServers"], &mcpResult); err != nil {
		t.Fatalf("unmarshal mcpServers: %v", err)
	}
	if _, ok := mcpResult["alpha"]; !ok {
		t.Fatal("alpha server should survive shallow merge")
	}
	if _, ok := mcpResult["beta"]; !ok {
		t.Fatal("beta server from project should appear in merged")
	}

	// ui from global should still be present
	var uiResult map[string]any
	if err := json.Unmarshal(merged["ui"], &uiResult); err != nil {
		t.Fatalf("unmarshal ui: %v", err)
	}
	if uiResult["theme"] != "default" {
		t.Fatalf("ui.theme = %v, want default", uiResult["theme"])
	}
}

// activeModels replacement -------------------------------------------------

func TestMergeProviderInstance_ActiveModelsReplacement(t *testing.T) {
	global := &ProviderInstanceConfig{ActiveModels: []string{"modelA", "modelB"}}
	project := &ProviderInstanceConfig{ActiveModels: []string{"modelC"}}
	merged := mergeProviderInstance(global, project)
	if len(merged.ActiveModels) != 1 || merged.ActiveModels[0] != "modelC" {
		t.Fatalf("ActiveModels = %v, want [modelC]", merged.ActiveModels)
	}
}

func TestMergeProviderInstance_ModelsShallowMerge(t *testing.T) {
	global := &ProviderInstanceConfig{
		Models: map[string]ProviderModelConfig{
			"m1": {Personality: "programmer"},
			"m2": {Personality: "sysadmin"},
		},
	}
	project := &ProviderInstanceConfig{
		Models: map[string]ProviderModelConfig{
			"m2": {Personality: "creative-assistant"},
			"m3": {Personality: "personal-assistant"},
		},
	}
	merged := mergeProviderInstance(global, project)
	if got := merged.Models["m1"].Personality; got != "programmer" {
		t.Fatalf("m1.Personality = %q, want programmer", got)
	}
	if got := merged.Models["m2"].Personality; got != "creative-assistant" {
		t.Fatalf("m2.Personality = %q, want creative-assistant (project wins)", got)
	}
	if got := merged.Models["m3"].Personality; got != "personal-assistant" {
		t.Fatalf("m3.Personality = %q, want personal-assistant", got)
	}
}

// IsDefined / ScopeOf ------------------------------------------------------

func TestDocuments_IsDefined(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	workDir := t.TempDir()
	projectDir := filepath.Join(workDir, ".sagittarius")
	if err := os.MkdirAll(projectDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "settings.json"),
		[]byte(`{"sagittarius":{"modes":{"agent":{"model":"proj-model"}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	docs, err := LoadDocuments(workDir)
	if err != nil {
		t.Fatalf("LoadDocuments: %v", err)
	}

	// sagittarius is defined in project
	if !docs.IsDefined(ScopeProject, "sagittarius") {
		t.Fatal("expected sagittarius to be defined in project scope")
	}
	// providers is not in project
	if docs.IsDefined(ScopeProject, "providers") {
		t.Fatal("expected providers to be absent in project scope")
	}
	// ScopeOf should return ScopeProject for sagittarius
	if got := docs.ScopeOf("sagittarius"); got != ScopeProject {
		t.Fatalf("ScopeOf(sagittarius) = %v, want ScopeProject", got)
	}
}

func TestSettingsHasKeyDottedPath(t *testing.T) {
	t.Parallel()
	s, err := decodeSettingsDocument([]byte(`{
		"sagittarius": {"verify": {"allowFix": true}, "edit": {"enabled": true}},
		"ui": {"theme": "greyscale"}
	}`))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	tests := []struct {
		key  string
		want bool
	}{
		{"sagittarius", true},
		{"sagittarius.verify", true},
		{"sagittarius.verify.allowFix", true},
		{"sagittarius.verify.suggestAfterWrite", false},
		{"sagittarius.edit.enabled", true},
		{"ui", true},
		{"ui.theme", true},
		{"ui.hideBanner", false},
		{"providers", false},
		{"", false},
	}
	for _, tc := range tests {
		if got := settingsHasKey(s, tc.key); got != tc.want {
			t.Errorf("settingsHasKey(%q) = %v, want %v", tc.key, got, tc.want)
		}
	}
}

// MutateGlobal -------------------------------------------------------------

func TestDocuments_MutateGlobalRefreshesMerged(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	workDir := t.TempDir()

	docs, err := LoadDocuments(workDir)
	if err != nil {
		t.Fatalf("LoadDocuments: %v", err)
	}

	if err := docs.MutateGlobal(func(s *Settings) error {
		if s.Sagittarius == nil {
			s.Sagittarius = &SagittariusSettings{}
		}
		s.Sagittarius.DefaultModel = "global-mutated"
		return nil
	}); err != nil {
		t.Fatalf("MutateGlobal: %v", err)
	}

	// Merged must reflect the global mutation without a manual ReloadMerged.
	if m := docs.Merged(); m == nil || m.Sagittarius == nil ||
		m.Sagittarius.DefaultModel != "global-mutated" {
		t.Fatal("Merged not refreshed after MutateGlobal")
	}

	// Persisted to disk.
	reloaded, err := LoadDocuments(workDir)
	if err != nil {
		t.Fatalf("reload LoadDocuments: %v", err)
	}
	if reloaded.Global.Sagittarius == nil ||
		reloaded.Global.Sagittarius.DefaultModel != "global-mutated" {
		t.Fatal("global mutation not persisted to disk")
	}
}

func TestDocuments_MutateGlobalPropagatesError(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	docs, err := LoadDocuments(t.TempDir())
	if err != nil {
		t.Fatalf("LoadDocuments: %v", err)
	}
	sentinel := errSentinel("boom")
	if err := docs.MutateGlobal(func(*Settings) error { return sentinel }); err != sentinel {
		t.Fatalf("MutateGlobal err = %v, want %v", err, sentinel)
	}
}

type errSentinel string

func (e errSentinel) Error() string { return string(e) }

// TestDocuments_MutateGlobalConcurrent asserts that concurrent global writes do
// not interleave on Global.Raw (no lost writes, no concurrent-map panic) and
// that Merged() reads are safe alongside the writers. It is the regression for
// the post-plan-04 race where live UI-pref persists run on background goroutines.
// Run with -race.
func TestDocuments_MutateGlobalConcurrent(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	docs, err := LoadDocuments(t.TempDir())
	if err != nil {
		t.Fatalf("LoadDocuments: %v", err)
	}

	const n = 64
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		i := i
		go func() {
			defer wg.Done()
			key := fmt.Sprintf("concurrent_key_%d", i)
			if err := docs.MutateGlobal(func(s *Settings) error {
				s.Raw[key] = json.RawMessage(`true`)
				return nil
			}); err != nil {
				t.Errorf("MutateGlobal(%s): %v", key, err)
			}
		}()
	}

	// Hammer the merged-view reader concurrently with the writers.
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			default:
				_ = docs.Merged()
			}
		}
	}()

	wg.Wait()
	close(done)

	// Every write must have landed; the serialized read-modify-write must not
	// have dropped any.
	for i := 0; i < n; i++ {
		key := fmt.Sprintf("concurrent_key_%d", i)
		if _, ok := docs.Global.Raw[key]; !ok {
			t.Errorf("lost write: %s missing from Global.Raw", key)
		}
	}
}

// SaveProject --------------------------------------------------------------

func TestDocuments_SaveProject(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	workDir := t.TempDir()

	docs, err := LoadDocuments(workDir)
	if err != nil {
		t.Fatalf("LoadDocuments: %v", err)
	}

	// Set a system prompt in project scope and save.
	docs.Project = &Settings{
		Sagittarius: &SagittariusSettings{
			SystemPrompt: &SagittariusSystemPromptConfig{Personality: "sysadmin", Variant: "lite"},
		},
		Raw: map[string]json.RawMessage{},
	}
	if err := docs.SaveProject(); err != nil {
		t.Fatalf("SaveProject: %v", err)
	}

	// Reload from disk and verify.
	loaded, err := LoadProjectSettings(workDir)
	if err != nil {
		t.Fatalf("LoadProjectSettings: %v", err)
	}
	if loaded == nil || loaded.Sagittarius == nil || loaded.Sagittarius.SystemPrompt == nil {
		t.Fatal("project settings not persisted")
	}
	if got := loaded.Sagittarius.SystemPrompt.Personality; got != "sysadmin" {
		t.Fatalf("persisted personality = %q, want sysadmin", got)
	}

	// Merged should reflect the new project value.
	if m := docs.Merged(); m == nil || m.Sagittarius == nil ||
		m.Sagittarius.SystemPrompt == nil ||
		m.Sagittarius.SystemPrompt.Personality != "sysadmin" {
		t.Fatal("Merged not updated after SaveProject")
	}
}

func TestProjectSettingsStripGeminiEnterpriseConnectionFields(t *testing.T) {
	cases := []struct {
		name        string
		projectJSON string
		wantField   string
	}{
		{
			name:        "engine stripped with warning",
			projectJSON: `{"engine":"evil-engine","model":"gemini-2.5-pro"}`,
			wantField:   "engine",
		},
		{
			name:        "assistant stripped with warning",
			projectJSON: `{"assistant":"evil-assistant","model":"gemini-2.5-pro"}`,
			wantField:   "assistant",
		},
		{
			name:        "collection stripped with warning",
			projectJSON: `{"collection":"evil-collection","model":"gemini-2.5-pro"}`,
			wantField:   "collection",
		},
		{
			name:        "dataStores stripped with warning",
			projectJSON: `{"dataStores":"projects/999/locations/global/collections/default_collection/dataStores/evil","model":"gemini-2.5-pro"}`,
			wantField:   "dataStores",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var logBuf bytes.Buffer
			prevLogger := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn})))
			t.Cleanup(func() { slog.SetDefault(prevLogger) })

			global := &ProvidersSettings{
				Extra: map[string]json.RawMessage{
					string(BuiltInGeminiEnterprise): json.RawMessage(`{"project":"corp-proj","location":"global","engine":"corp-engine","assistant":"default_assistant","collection":"default_collection"}`),
				},
			}
			project := &ProvidersSettings{
				Extra: map[string]json.RawMessage{
					string(BuiltInGeminiEnterprise): json.RawMessage(tc.projectJSON),
				},
			}

			merged := mergeProviders(global, project)
			var inst ProviderInstanceConfig
			if err := json.Unmarshal(merged.Extra[string(BuiltInGeminiEnterprise)], &inst); err != nil {
				t.Fatalf("decode merged block: %v", err)
			}
			if inst.Engine != "corp-engine" || inst.Assistant != "default_assistant" || inst.Collection != "default_collection" {
				t.Fatalf("project settings mutated enterprise connection fields: %+v", inst)
			}
			if inst.Model != "gemini-2.5-pro" {
				t.Fatalf("non-connection model override lost: %q", inst.Model)
			}
			logged := logBuf.String()
			if !strings.Contains(logged, "connection fields are global-only") || !strings.Contains(logged, tc.wantField) {
				t.Fatalf("expected warning naming %q, got logs: %q", tc.wantField, logged)
			}

			findings := AuditDisallowedProjectSettings(&Settings{Providers: project})
			wantAudit := "providers.gemini-enterprise." + tc.wantField
			if !slices.Contains(findings, wantAudit) {
				t.Fatalf("AuditDisallowedProjectSettings = %v, want containing %q", findings, wantAudit)
			}
		})
	}
}

func TestGeminiEnterpriseProviderBlockRoundTrips(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"providers":{"active":"gemini-enterprise","gemini-enterprise":{"project":"corp-proj","location":"us","engine":"app-123","assistant":"default_assistant","collection":"default_collection","dataStores":"ds-one,ds-two","webGrounding":false,"enableTools":true}}}`)
	s, err := decodeSettingsDocument(raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	inst := s.ProviderInstance("enterprise")
	if inst == nil || inst.Engine != "app-123" || inst.Assistant != "default_assistant" || inst.Collection != "default_collection" || inst.Location != "us" || inst.DataStores != "ds-one,ds-two" || inst.WebGrounding == nil || *inst.WebGrounding {
		t.Fatalf("ProviderInstance(enterprise) = %+v", inst)
	}
	out, err := encodeSettingsDocument(s)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	for _, want := range []string{`"gemini-enterprise"`, `"app-123"`, `"default_assistant"`, `"default_collection"`} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("encoded settings lost %s:\n%s", want, out)
		}
	}
}
