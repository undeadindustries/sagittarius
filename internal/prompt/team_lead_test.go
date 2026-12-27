package prompt

import (
	"strings"
	"testing"
)

func TestBuildTeamLeadPromptFullAndLite(t *testing.T) {
	t.Parallel()

	for _, variant := range []Variant{VariantFull, VariantLite} {
		out := Build(Options{
			Personality: PersonalityTeamLead,
			Variant:     variant,
			Identity: Identity{
				Model:        "claude-opus-4-6",
				ProviderName: "Anthropic",
			},
			ToolNames: []string{"team_status", "team_create_member", "team_send", "read_file"},
			Environment: &Environment{
				Date:   "2026-12-26",
				Branch: "master",
			},
		})
		if !strings.Contains(out, "senior project and engineering manager") {
			t.Fatalf("variant %s missing senior PM identity:\n%s", variant, out)
		}
		if !strings.Contains(out, "daemon_verified") {
			t.Fatalf("variant %s missing daemon_verified anti-hallucination rule:\n%s", variant, out)
		}
		if !strings.Contains(out, "Never edit source code") {
			t.Fatalf("variant %s missing direct-edit prohibition:\n%s", variant, out)
		}
		if strings.Contains(out, "run_shell_command") || strings.Contains(out, "run `git status`") {
			t.Fatalf("variant %s leaked shell execution preference:\n%s", variant, out)
		}
	}
}
