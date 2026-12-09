package config

import (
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
			global:  &SagittariusSettings{ReadOnly: boolPtr(false)},
			project: &SagittariusSettings{ReadOnly: boolPtr(true)},
			want:    &SagittariusSettings{ReadOnly: boolPtr(true)},
		},
		{
			name:    "readOnly inherits global when project unset",
			global:  &SagittariusSettings{ReadOnly: boolPtr(true)},
			project: &SagittariusSettings{},
			want:    &SagittariusSettings{ReadOnly: boolPtr(true)},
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
				MaxTurns: intPtr(25), EvaluatorTimeout: intPtr(120), DefaultBudget: intPtr(1000),
			}},
			project: &SagittariusSettings{Goal: &SagittariusGoalConfig{DefaultBudget: intPtr(5000)}},
			want: &SagittariusSettings{Goal: &SagittariusGoalConfig{
				MaxTurns: intPtr(25), EvaluatorTimeout: intPtr(120), DefaultBudget: intPtr(5000),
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
			project: &SagittariusSettings{Goal: &SagittariusGoalConfig{MaxTurns: intPtr(5)}},
			want: &SagittariusSettings{Goal: &SagittariusGoalConfig{
				EvaluatorProvider: "openrouter", EvaluatorModel: "g-model", MaxTurns: intPtr(5),
			}},
		},
		{
			name: "grill field-level overlay",
			global: &SagittariusSettings{Grill: &SagittariusGrillConfig{
				SpecDir: "docs/specs", MaxQuestions: intPtr(20), Recommend: boolPtr(true),
			}},
			project: &SagittariusSettings{Grill: &SagittariusGrillConfig{
				SpecDir: "docs/custom", Recommend: boolPtr(false),
			}},
			want: &SagittariusSettings{Grill: &SagittariusGrillConfig{
				SpecDir: "docs/custom", MaxQuestions: intPtr(20), Recommend: boolPtr(false),
			}},
		},
		{
			name: "web field-level overlay",
			global: &SagittariusSettings{Web: &SagittariusWebConfig{
				SearchEnabled: boolPtr(true), FetchEnabled: boolPtr(true),
				UtilityModel: "g-util", MaxFetchBytes: intPtr(1024),
			}},
			project: &SagittariusSettings{Web: &SagittariusWebConfig{
				FetchEnabled: boolPtr(false), DirectWebFetch: boolPtr(true),
			}},
			want: &SagittariusSettings{Web: &SagittariusWebConfig{
				SearchEnabled: boolPtr(true), FetchEnabled: boolPtr(false), DirectWebFetch: boolPtr(true),
				UtilityModel: "g-util", MaxFetchBytes: intPtr(1024),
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
		Web:      &SagittariusWebConfig{FetchEnabled: boolPtr(true)},
		ReadOnly: boolPtr(false),
	}}
	project := &Settings{Sagittarius: &SagittariusSettings{
		Web:      &SagittariusWebConfig{FetchEnabled: boolPtr(false)},
		ReadOnly: boolPtr(true),
	}}
	merged := mergeSettings(global, project)
	if WebFetchEnabled(merged, nil) {
		t.Fatal("WebFetchEnabled(merged) = true, want project override false")
	}
	if !ResolveReadOnly(merged, false) {
		t.Fatal("ResolveReadOnly(merged) = false, want project override true")
	}
}

// TestMergeSagittarius_DoesNotMutateInputs guards the immutable-snapshot rule:
// merging must never write through into the global or project documents.
func TestMergeSagittarius_DoesNotMutateInputs(t *testing.T) {
	t.Parallel()

	global := &SagittariusSettings{Web: &SagittariusWebConfig{FetchEnabled: boolPtr(true)}}
	project := &SagittariusSettings{Web: &SagittariusWebConfig{SearchEnabled: boolPtr(false)}}
	_ = mergeSagittarius(global, project)
	if global.Web.SearchEnabled != nil {
		t.Fatal("global.Web.SearchEnabled mutated by merge")
	}
	if project.Web.FetchEnabled != nil {
		t.Fatal("project.Web.FetchEnabled mutated by merge")
	}
}
