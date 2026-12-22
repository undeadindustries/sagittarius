package agent

import (
	"reflect"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/goal"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/tools"
)

func TestSettingsSchemaConstantsMatchSiblingPackages(t *testing.T) {
	t.Parallel()

	if config.DefaultMaxToolRounds != tools.MaxToolRounds {
		t.Fatalf("DefaultMaxToolRounds = %d, want tools.MaxToolRounds %d", config.DefaultMaxToolRounds, tools.MaxToolRounds)
	}
	if config.DefaultInteractionMode != modes.DefaultFromSettings(nil).String() {
		t.Fatalf("DefaultInteractionMode = %q, want %q", config.DefaultInteractionMode, modes.DefaultFromSettings(nil).String())
	}
	if config.DefaultGoalEvaluatorTimeoutSeconds != goal.DefaultEvaluatorTimeoutSeconds {
		t.Fatalf("DefaultGoalEvaluatorTimeoutSeconds = %d, want %d", config.DefaultGoalEvaluatorTimeoutSeconds, goal.DefaultEvaluatorTimeoutSeconds)
	}
	if config.DefaultGoalEvaluatorMaxToolRounds != goal.EvaluatorMaxToolRounds {
		t.Fatalf("DefaultGoalEvaluatorMaxToolRounds = %d, want %d", config.DefaultGoalEvaluatorMaxToolRounds, goal.EvaluatorMaxToolRounds)
	}
	if config.EnvBraveAPIKey != credentials.EnvBraveAPIKey {
		t.Fatalf("EnvBraveAPIKey = %q, want %q", config.EnvBraveAPIKey, credentials.EnvBraveAPIKey)
	}
}

func TestListSettingsMatchesSettingsSchemaParity(t *testing.T) {
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	docs, err := config.LoadDocuments(t.TempDir())
	if err != nil {
		t.Fatalf("LoadDocuments: %v", err)
	}

	schema := config.SettingsSchema(docs)
	for _, scope := range []config.SettingScope{config.ScopeGlobal, config.ScopeProject} {
		entries := listSettings(docs, scope)
		if len(entries) != len(schema) {
			t.Fatalf("scope %s: len(listSettings) = %d, want %d", scope, len(entries), len(schema))
		}
		for i := range schema {
			got := entries[i]
			want := schema[i]
			wantReadOnly := want.ReadOnly || (want.GlobalOnly && scope == config.ScopeProject)
			if got.Key != want.Key ||
				got.Label != want.Label ||
				got.Description != want.Description ||
				got.DefaultValue != want.DefaultValue ||
				got.Kind != want.Kind ||
				got.ReadOnly != wantReadOnly ||
				got.Surface != want.Surface ||
				!reflect.DeepEqual(got.Choices, want.Choices) {
				t.Fatalf("scope %s row[%d] mismatch:\ngot  %+v\nwant %+v", scope, i, got, want)
			}
		}
	}
}
