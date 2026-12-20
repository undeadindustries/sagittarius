package config

import (
	"encoding/json"
	"reflect"
	"testing"
)

// TestMergeSagittarius_ProjectScopedSections covers the sections the Settings
// modal exposes with a Project scope (readOnly, compression, tools, goal,
// grill, web). Before they were merged, a saved project override was silently
// dropped from the merged snapshot every consumer reads.
func TestMergeSagittarius_ProjectScopedSections(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		global  *SagittariusSettings
		project *SagittariusSettings
		want    *SagittariusSettings
	}{
		{
			name:    "readOnly project wins",
			global:  &SagittariusSettings{ReadOnly: new(false)},
			project: &SagittariusSettings{ReadOnly: new(true)},
			want:    &SagittariusSettings{ReadOnly: new(true)},
		},
		{
			name:    "readOnly inherits global when project unset",
			global:  &SagittariusSettings{ReadOnly: new(true)},
			project: &SagittariusSettings{},
			want:    &SagittariusSettings{ReadOnly: new(true)},
		},
		{
			name:    "compression model project wins",
			global:  &SagittariusSettings{Compression: &SagittariusUtilityConfig{Model: "g"}},
			project: &SagittariusSettings{Compression: &SagittariusUtilityConfig{Model: "p"}},
			want:    &SagittariusSettings{Compression: &SagittariusUtilityConfig{Model: "p"}},
		},
		{
			name:    "compression empty project model keeps global",
			global:  &SagittariusSettings{Compression: &SagittariusUtilityConfig{Model: "g"}},
			project: &SagittariusSettings{Compression: &SagittariusUtilityConfig{}},
			want:    &SagittariusSettings{Compression: &SagittariusUtilityConfig{Model: "g"}},
		},
		{
			name:    "compression only in project",
			global:  &SagittariusSettings{},
			project: &SagittariusSettings{Compression: &SagittariusUtilityConfig{Model: "p"}},
			want:    &SagittariusSettings{Compression: &SagittariusUtilityConfig{Model: "p"}},
		},
		{
			name:    "tools model project wins",
			global:  &SagittariusSettings{Tools: &SagittariusUtilityConfig{Model: "g"}},
			project: &SagittariusSettings{Tools: &SagittariusUtilityConfig{Model: "p"}},
			want:    &SagittariusSettings{Tools: &SagittariusUtilityConfig{Model: "p"}},
		},
		{
			name: "goal field-level overlay",
			global: &SagittariusSettings{Goal: &SagittariusGoalConfig{
				MaxTurns: new(25), EvaluatorTimeout: new(120), DefaultBudget: new(1000),
			}},
			project: &SagittariusSettings{Goal: &SagittariusGoalConfig{DefaultBudget: new(5000)}},
			want: &SagittariusSettings{Goal: &SagittariusGoalConfig{
				MaxTurns: new(25), EvaluatorTimeout: new(120), DefaultBudget: new(5000),
			}},
		},
		{
			name: "goal evaluator pair replaced together",
			global: &SagittariusSettings{Goal: &SagittariusGoalConfig{
				EvaluatorProvider: "openrouter", EvaluatorModel: "g-model",
			}},
			project: &SagittariusSettings{Goal: &SagittariusGoalConfig{EvaluatorModel: "p-model"}},
			want:    &SagittariusSettings{Goal: &SagittariusGoalConfig{EvaluatorModel: "p-model"}},
		},
		{
			name: "goal evaluator inherited when project model empty",
			global: &SagittariusSettings{Goal: &SagittariusGoalConfig{
				EvaluatorProvider: "openrouter", EvaluatorModel: "g-model",
			}},
			project: &SagittariusSettings{Goal: &SagittariusGoalConfig{MaxTurns: new(5)}},
			want: &SagittariusSettings{Goal: &SagittariusGoalConfig{
				EvaluatorProvider: "openrouter", EvaluatorModel: "g-model", MaxTurns: new(5),
			}},
		},
		{
			name: "grill field-level overlay",
			global: &SagittariusSettings{Grill: &SagittariusGrillConfig{
				SpecDir: "docs/specs", MaxQuestions: new(20), Recommend: new(true),
			}},
			project: &SagittariusSettings{Grill: &SagittariusGrillConfig{
				SpecDir: "docs/custom", Recommend: new(false),
			}},
			want: &SagittariusSettings{Grill: &SagittariusGrillConfig{
				SpecDir: "docs/custom", MaxQuestions: new(20), Recommend: new(false),
			}},
		},
		{
			name: "web field-level overlay",
			global: &SagittariusSettings{Web: &SagittariusWebConfig{
				SearchEnabled: new(true), FetchEnabled: new(true),
				UtilityModel: "g-util", MaxFetchBytes: new(1024),
			}},
			project: &SagittariusSettings{Web: &SagittariusWebConfig{
				FetchEnabled: new(false), DirectWebFetch: new(true),
			}},
			want: &SagittariusSettings{Web: &SagittariusWebConfig{
				SearchEnabled: new(true), FetchEnabled: new(false), DirectWebFetch: new(true),
				UtilityModel: "g-util", MaxFetchBytes: new(1024),
			}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := mergeSagittarius(tc.global, tc.project)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("mergeSagittarius() =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}

// TestMergeSagittarius_ProjectWebReachesResolvers proves the merged snapshot
// (the only view the agent runtime reads) honors a project web toggle when the
// resolvers are called without a separate project document.
func TestMergeSagittarius_ProjectWebReachesResolvers(t *testing.T) {
	t.Parallel()

	global := &Settings{Sagittarius: &SagittariusSettings{
		Web:      &SagittariusWebConfig{FetchEnabled: new(true), SearchBackend: "gemini"},
		ReadOnly: new(false),
	}}
	project := &Settings{Sagittarius: &SagittariusSettings{
		Web:      &SagittariusWebConfig{FetchEnabled: new(false), SearchBackend: "duckduckgo"},
		ReadOnly: new(true),
	}}
	merged := mergeSettings(global, project)
	if WebFetchEnabled(merged, nil) {
		t.Fatal("WebFetchEnabled(merged) = true, want project override false")
	}
	if got := WebSearchBackendSetting(merged, nil); got != WebSearchBackendDuckDuckGo {
		t.Fatalf("WebSearchBackendSetting(merged) = %q, want duckduckgo", got)
	}
	if !ResolveReadOnly(merged, false) {
		t.Fatal("ResolveReadOnly(merged) = false, want project override true")
	}
}

// TestMergeSagittarius_DoesNotMutateInputs guards the immutable-snapshot rule:
// merging must never write through into the global or project documents.
func TestMergeSagittarius_DoesNotMutateInputs(t *testing.T) {
	t.Parallel()

	global := &SagittariusSettings{Web: &SagittariusWebConfig{FetchEnabled: new(true)}}
	project := &SagittariusSettings{Web: &SagittariusWebConfig{SearchEnabled: new(false)}}
	_ = mergeSagittarius(global, project)
	if global.Web.SearchEnabled != nil {
		t.Fatal("global.Web.SearchEnabled mutated by merge")
	}
	if project.Web.FetchEnabled != nil {
		t.Fatal("project.Web.FetchEnabled mutated by merge")
	}
}

func TestMergeSubagentsAndExtraNonAliasing(t *testing.T) {
	t.Parallel()

	global := &SagittariusSettings{
		Subagents: &SagittariusSubagents{
			MaxAttempts:   new(2),
			MaxConcurrent: new(8),
			Default:       SagittariusSubagentConfig{Provider: "openrouter", Model: "g-default"},
			Research:      &SagittariusSubagentClass{Enabled: new(true), Provider: "openrouter", Model: "qwen"},
			Reviewer:      &SagittariusSubagentClass{Enabled: new(true), MaxFixRounds: new(1)},
			Named:         map[string]SagittariusSubagentConfig{"alpha": {Model: "g-alpha"}},
		},
		Extra: map[string]json.RawMessage{"gOnly": json.RawMessage(`1`), "shared": json.RawMessage(`"g"`)},
	}
	project := &SagittariusSettings{
		Subagents: &SagittariusSubagents{
			MaxAttempts:   new(4),
			MaxConcurrent: new(3),
			Default:       SagittariusSubagentConfig{Model: "p-default"},
			Research:      &SagittariusSubagentClass{Model: "claude-sonnet-4"},
			Reviewer:      &SagittariusSubagentClass{Enabled: new(false), MaxFixRounds: new(3)},
			Named:         map[string]SagittariusSubagentConfig{"beta": {Model: "p-beta"}},
		},
		Extra: map[string]json.RawMessage{"pOnly": json.RawMessage(`2`), "shared": json.RawMessage(`"p"`)},
	}

	got := mergeSagittarius(global, project)
	if got.Subagents == nil {
		t.Fatal("Subagents is nil")
	}
	if got.Subagents.MaxAttempts == nil || *got.Subagents.MaxAttempts != 4 {
		t.Errorf("MaxAttempts = %v, want 4", got.Subagents.MaxAttempts)
	}
	if got.Subagents.MaxConcurrent == nil || *got.Subagents.MaxConcurrent != 3 {
		t.Errorf("MaxConcurrent = %v, want 3", got.Subagents.MaxConcurrent)
	}
	if got.Subagents.Default.Provider != "" || got.Subagents.Default.Model != "p-default" {
		t.Errorf("Default = %+v, want provider cleared with project model", got.Subagents.Default)
	}
	if got.Subagents.Research.Provider != "" || got.Subagents.Research.Model != "claude-sonnet-4" {
		t.Errorf("Research = %+v, want (provider, model) pair replaced atomically", got.Subagents.Research)
	}
	if got.Subagents.Reviewer == nil || got.Subagents.Reviewer.Enabled == nil || *got.Subagents.Reviewer.Enabled {
		t.Errorf("Reviewer.Enabled = %+v, want false", got.Subagents.Reviewer)
	}
	if got.Subagents.Reviewer.MaxFixRounds == nil || *got.Subagents.Reviewer.MaxFixRounds != 3 {
		t.Errorf("Reviewer.MaxFixRounds = %+v, want 3", got.Subagents.Reviewer)
	}
	if got.Subagents.Named["alpha"].Model != "g-alpha" || got.Subagents.Named["beta"].Model != "p-beta" {
		t.Errorf("Named = %+v, want both alpha and beta merged", got.Subagents.Named)
	}
	if string(got.Extra["gOnly"]) != `1` || string(got.Extra["pOnly"]) != `2` || string(got.Extra["shared"]) != `"p"` {
		t.Errorf("Extra = %v, want merged global+project", got.Extra)
	}
	// Mutating merged maps must not alias global inputs.
	got.Extra["mutated"] = json.RawMessage(`true`)
	got.Subagents.Named["mutated"] = SagittariusSubagentConfig{Model: "x"}
	if _, leaked := global.Extra["mutated"]; leaked {
		t.Error("merged.Extra aliased global.Extra")
	}
	if _, leaked := global.Subagents.Named["mutated"]; leaked {
		t.Error("merged.Subagents.Named aliased global.Subagents.Named")
	}
}
