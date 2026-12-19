package config

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestScriptToolEnabled(t *testing.T) {
	enabled := true
	disabled := false
	tests := []struct {
		name    string
		global  *Settings
		project *Settings
		want    bool
	}{
		{name: "nil settings", want: false},
		{
			name:   "global enabled",
			global: &Settings{Sagittarius: &SagittariusSettings{ScriptToolEnabled: &enabled}},
			want:   true,
		},
		{
			name:    "project wins",
			global:  &Settings{Sagittarius: &SagittariusSettings{ScriptToolEnabled: &enabled}},
			project: &Settings{Sagittarius: &SagittariusSettings{ScriptToolEnabled: &disabled}},
			want:    false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ScriptToolEnabled(tt.global, tt.project); got != tt.want {
				t.Errorf("ScriptToolEnabled() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestScriptToolEnabledRoundTrip(t *testing.T) {
	on := true
	raw, err := encodeConfigFragment(&SagittariusSettings{ScriptToolEnabled: &on})
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeConfigFragment[SagittariusSettings](raw)
	if err != nil {
		t.Fatal(err)
	}
	if got.ScriptToolEnabled == nil || !*got.ScriptToolEnabled {
		t.Fatalf("round-trip lost scriptToolEnabled: %+v", got)
	}
}

// TestHarborBuildSettingsSchemaParity verifies that integrations/harbor/route.py
// emits exact Go config field names with zero unknown Extra keys.
func TestHarborBuildSettingsSchemaParity(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not on PATH")
	}
	repoRoot := filepath.Clean(filepath.Join("..", ".."))
	script := `import json
from integrations.harbor.route import ANTHROPIC, build_settings
print(json.dumps(build_settings(
    ANTHROPIC,
    "claude-opus-5-5",
    temperature=0.0,
    context_limit=200000,
    reasoning_effort="high",
    research_subagents=True,
    coding_subagents=True,
    review_subagents=False,
    max_fix_rounds=2,
    subagent_max_concurrent=4,
    subagent_max_attempts=3,
    subagent_max_tool_rounds=25,
    subagent_model="gemini/gemini-2.5-flash",
    research_model="openrouter/qwen/qwen3-coder",
    coding_model="claude-sonnet-4-6",
    reviewer_model="openai/gpt-5-codex",
    script_tool=True,
)))`
	cmd := exec.Command(py, "-c", script)
	cmd.Dir = repoRoot
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("python3 build_settings failed: %v\n%s", err, out)
	}

	var s Settings
	if err := json.Unmarshal(out, &s); err != nil {
		t.Fatalf("json.Unmarshal Harbor settings: %v\nJSON:\n%s", err, out)
	}
	if s.Sagittarius == nil {
		t.Fatal("Sagittarius section is nil")
	}
	if len(s.Sagittarius.Extra) != 0 {
		t.Fatalf("unknown keys landed in Sagittarius.Extra (schema drift): %v", s.Sagittarius.Extra)
	}
	if !ScriptToolEnabled(&s, nil) {
		t.Fatal("ScriptToolEnabled = false, want true")
	}
	if !ResearchSubagentsEnabled(&s, nil) || !CodingSubagentsEnabled(&s, nil) || ReviewSubagentsEnabled(&s, nil) {
		t.Fatalf("unexpected subagent toggles: research=%v coding=%v review=%v",
			ResearchSubagentsEnabled(&s, nil), CodingSubagentsEnabled(&s, nil), ReviewSubagentsEnabled(&s, nil))
	}
	if s.Sagittarius.Subagents == nil || len(s.Sagittarius.Subagents.Named) != 0 {
		t.Fatalf("unknown keys landed in Subagents.Named: %+v", s.Sagittarius.Subagents)
	}
	if got := ResolveSubagentMaxToolRounds(SubagentResearch, s.Sagittarius); got != 25 {
		t.Fatalf("ResolveSubagentMaxToolRounds = %d, want 25", got)
	}
	if SessionsAutoTitle(&s, nil) != AutoTitleOff || UpdateAutoCheckEnabled(&s, nil) {
		t.Fatalf("unexpected benchmark defaults: autoTitle=%q autoCheck=%v",
			SessionsAutoTitle(&s, nil), UpdateAutoCheckEnabled(&s, nil))
	}
}
