package prompt

import (
	"strings"
	"testing"
)

// unportedFeatures are fork prompt tokens for tools/features Sagittarius does
// not have. None must leak into the adapted prompts.
var unportedFeatures = []string{
	"write_todos",
	"enter_plan_mode",
	"Gemini CLI",
	"ask_user",
	"sub-agent",
	"subagent",
}

func TestProgrammerFullAnchors(t *testing.T) {
	t.Parallel()

	out := Build(Options{
		Personality: PersonalityProgrammer,
		Variant:     VariantFull,
		Identity:    Identity{Model: "gpt-4o", ProviderName: "OpenRouter"},
		ToolNames:   []string{"read_file", "run_shell_command"},
		Interactive: true,
		IsGitRepo:   true,
	})

	wantAnchors := []string{
		"# Core Mandates",
		"# Primary Workflow",
		"# Operational Guidelines",
		"## Git",
		"read_file",
		"write_file",
		"run_shell_command",
		"grep_search",
		"No Post-Change Summaries",
		"Execute, don't narrate",
		"git rebase -i",
		"Built-in Inspection Over Shell",
		"Batch validation at cohesive milestones",
	}
	for _, a := range wantAnchors {
		if !strings.Contains(out, a) {
			t.Errorf("full prompt missing anchor %q", a)
		}
	}
	assertNoUnported(t, out)
}

func TestFindSymbolGuidanceGatedBySymbolsEnabled(t *testing.T) {
	t.Parallel()

	for _, variant := range []Variant{VariantFull, VariantLite} {
		on := Build(Options{
			Personality:    PersonalityProgrammer,
			Variant:        variant,
			SymbolsEnabled: true,
		})
		if !strings.Contains(on, "find_symbol") {
			t.Errorf("%s prompt should mention find_symbol when SymbolsEnabled", variant)
		}
		off := Build(Options{
			Personality:    PersonalityProgrammer,
			Variant:        variant,
			SymbolsEnabled: false,
		})
		if strings.Contains(off, "find_symbol") {
			t.Errorf("%s prompt should not mention find_symbol when SymbolsEnabled is false", variant)
		}
	}

	// Stub personalities share liteToolUsage, while sysadmin provides its own implementation.
	// Both should still get the gating for find_symbol.
	sysadmin := Build(Options{
		Personality:    PersonalitySysadmin,
		Variant:        VariantLite,
		SymbolsEnabled: true,
	})
	if !strings.Contains(sysadmin, "find_symbol") {
		t.Error("sysadmin persona should mention find_symbol when SymbolsEnabled")
	}
}

func TestSubagentDelegationGuidanceGated(t *testing.T) {
	t.Parallel()

	for _, variant := range []Variant{VariantFull, VariantLite} {
		off := Build(Options{
			Personality: PersonalityProgrammer,
			Variant:     variant,
		})
		if strings.Contains(off, "## Delegation") || strings.Contains(off, "code_task") {
			t.Errorf("%s prompt should not include delegation guidance when subagents are disabled", variant)
		}

		researchOnly := Build(Options{
			Personality:    PersonalityProgrammer,
			Variant:        variant,
			TaskEnabled:    true,
			SymbolsEnabled: false,
		})
		if !strings.Contains(researchOnly, "## Delegation") || !strings.Contains(researchOnly, "`task`") {
			t.Errorf("%s prompt missing task delegation guidance when TaskEnabled", variant)
		}
		if strings.Contains(researchOnly, "code_task") {
			t.Errorf("%s prompt should not mention code_task when CodeTaskEnabled is false", variant)
		}
		if strings.Contains(researchOnly, "find_symbol") {
			t.Errorf("%s prompt should not mention find_symbol when SymbolsEnabled is false", variant)
		}

		codingOnly := Build(Options{
			Personality:     PersonalityProgrammer,
			Variant:         variant,
			CodeTaskEnabled: true,
		})
		if !strings.Contains(codingOnly, "## Delegation") || !strings.Contains(codingOnly, "`code_task`") || !strings.Contains(codingOnly, "`contract`") {
			t.Errorf("%s prompt missing code_task delegation guidance when CodeTaskEnabled", variant)
		}
		if !strings.Contains(codingOnly, "minimal shared foundation/types") {
			t.Errorf("%s prompt missing two-phase greenfield/multi-module guidance when CodeTaskEnabled", variant)
		}
	}
}

func TestProgrammerLiteAnchors(t *testing.T) {
	t.Parallel()

	out := Build(Options{
		Personality: PersonalityProgrammer,
		Variant:     VariantLite,
		Identity:    Identity{Model: "qwen3", ProviderName: "vLLM"},
		Interactive: true,
		IsGitRepo:   false,
	})

	for _, a := range []string{"## Tool Usage", "## Workflow", "## Editing Rules", "grep_search", "git rebase -i", "npm init -y", "Execute, don't narrate", "start_line", "cohesive set of changes"} {
		if !strings.Contains(out, a) {
			t.Errorf("lite prompt missing anchor %q", a)
		}
	}
	// Lite is the low-context variant: it must be materially shorter than full.
	full := Build(Options{Personality: PersonalityProgrammer, Variant: VariantFull})
	if len(out) >= len(full) {
		t.Errorf("lite prompt (%d) should be shorter than full (%d)", len(out), len(full))
	}
	// Git section omitted when not a repo.
	if strings.Contains(out, "## Git") {
		t.Error("lite prompt should omit Git section when not a git repo")
	}
	assertNoUnported(t, out)
}

// TestProgrammerLiteQualityMandates guards the testing, typing, and planning
// rules that small models skipped when only the full prompt stated them, and
// keeps them out of the non-coding personas that share the lite helpers.
func TestProgrammerLiteQualityMandates(t *testing.T) {
	t.Parallel()

	mandates := []string{
		"Creating test files is expected",
		"creating a test file when none exists",
		"Never suppress linter or type-checker warnings",
		"Pick types that represent the domain exactly",
		"3. **Plan**",
	}
	codingOnly := mandates[1:]

	lite := Build(Options{Personality: PersonalityProgrammer, Variant: VariantLite})
	for _, m := range mandates {
		if got := strings.Count(lite, m); got != 1 {
			t.Errorf("programmer lite: %q appears %d times, want exactly 1", m, got)
		}
	}

	for _, p := range []Personality{PersonalityPersonalAssistant, PersonalityCreativeAssistant} {
		for _, v := range []Variant{VariantLite, VariantFull} {
			out := Build(Options{Personality: p, Variant: v})
			for _, m := range codingOnly {
				if strings.Contains(out, m) {
					t.Errorf("%s/%s: coding-only mandate %q leaked into persona prompt", p, v, m)
				}
			}
		}
	}
}

func TestIdentityFormatAndAbsenceOfBannedPhrases(t *testing.T) {
	t.Parallel()

	personalities := []Personality{
		PersonalityProgrammer,
		PersonalitySysadmin,
		PersonalityPersonalAssistant,
		PersonalityCreativeAssistant,
	}

	for _, p := range personalities {
		for _, v := range []Variant{VariantFull, VariantLite} {
			out := Build(Options{
				Personality: p,
				Variant:     v,
				Identity:    Identity{Model: "gpt-4o", ProviderName: "OpenRouter"},
			})

			if !strings.HasPrefix(strings.TrimSpace(out), "You are Sagittarius,") {
				t.Errorf("%s %s: prompt must start with 'You are Sagittarius,', got:\n%s", p, v, out[:min(len(out), 50)])
			}

			if !strings.Contains(out, "decades of deep experience") {
				t.Errorf("%s %s: prompt must contain 'decades of deep experience', got:\n%s", p, v, out)
			}

			banned := []string{
				"You are running as",
				"You are operating as",
				"- **Role:**",
			}
			for _, b := range banned {
				if strings.Contains(out, b) {
					t.Errorf("%s %s: prompt must not contain banned string %q", p, v, b)
				}
			}
		}
	}
}

// TestScopeLimitClausePresentInEveryPersona asserts the toolInvocationMandate
// precedence clause reaches every personality and variant through the shared
// helper, so a user-stated scope limit ("just discuss this") is licensed to
// override the act-now mandate everywhere, not just in the persona that
// prompted the fix.
func TestScopeLimitClausePresentInEveryPersona(t *testing.T) {
	t.Parallel()

	personalities := []Personality{
		PersonalityProgrammer,
		PersonalitySysadmin,
		PersonalityPersonalAssistant,
		PersonalityCreativeAssistant,
	}

	for _, p := range personalities {
		for _, v := range []Variant{VariantFull, VariantLite} {
			out := Build(Options{
				Personality: p,
				Variant:     v,
				Identity:    Identity{Model: "gpt-4o", ProviderName: "OpenRouter"},
			})

			if !strings.Contains(out, "Scope limits outrank this mandate") {
				t.Errorf("%s %s: missing scope-limit precedence clause, got:\n%s", p, v, out)
			}
			if !strings.Contains(out, "a text-only answer with no mutating tool calls is the correct and complete turn") {
				t.Errorf("%s %s: missing scope-limit clause body", p, v)
			}
			if !strings.Contains(out, "Questions are not tasks") {
				t.Errorf("%s %s: missing questions-are-not-tasks clause, got:\n%s", p, v, out)
			}
			if !strings.Contains(out, "Then answer and stop. Do not edit files, write files, or run state-changing commands") {
				t.Errorf("%s %s: missing answer-and-stop clause body", p, v)
			}
			if !strings.Contains(out, "end with one line that offers it") {
				t.Errorf("%s %s: missing end-with-offer clause", p, v)
			}
			if !strings.Contains(out, "answer from it directly without searching") {
				t.Errorf("%s %s: missing answer-from-context clause (AD-145)", p, v)
			}
			scopeIdx := strings.Index(out, "Scope limits outrank this mandate")
			questionIdx := strings.Index(out, "Questions are not tasks")
			if scopeIdx >= 0 && questionIdx >= 0 && questionIdx < scopeIdx {
				t.Errorf("%s %s: Questions clause (idx %d) must appear after Scope limits clause (idx %d) for highest recency", p, v, questionIdx, scopeIdx)
			}
			if p == PersonalitySysadmin && !strings.Contains(out, sysadminHostQuestionRule) {
				t.Errorf("%s %s: missing sysadmin host-question rule", p, v)
			}
		}
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func TestIdentityKnownModelNamesProviderAndModel(t *testing.T) {
	t.Parallel()

	out := Build(Options{Identity: Identity{Model: "gpt-4o", ProviderName: "OpenRouter"}})
	if strings.Contains(out, "gpt-4o, served via OpenRouter") {
		t.Error("known identity should not interpolate model in who-line anymore")
	}
	if !strings.Contains(out, "identify yourself accurately as gpt-4o") {
		t.Errorf("known identity should pin self-identification, got:\n%s", out)
	}
}

func TestIdentityUnknownForbidsFalseGeminiClaim(t *testing.T) {
	t.Parallel()

	for _, model := range []string{"", "local-model"} {
		out := Build(Options{Identity: Identity{Model: model}})
		if !strings.Contains(out, "Do not claim to be Google Gemini") {
			t.Errorf("model %q: unknown identity must forbid false Gemini claim, got:\n%s", model, out)
		}
	}
}

func TestStubPersonalitiesAreDistinct(t *testing.T) {
	t.Parallel()

	opts := Options{Variant: VariantFull, Identity: Identity{Model: "m"}}
	programmer := Build(withPersonality(opts, PersonalityProgrammer))

	// Each stub personality produces distinct, role-specific output.
	stubAnchors := map[Personality]string{
		PersonalitySysadmin:          "systems administrator",
		PersonalityPersonalAssistant: "personal assistant",
		PersonalityCreativeAssistant: "creative assistant",
	}
	for p, anchor := range stubAnchors {
		out := Build(withPersonality(opts, p))
		if out == programmer {
			t.Errorf("personality %q should not reuse programmer output verbatim", p)
		}
		if !strings.Contains(out, anchor) {
			t.Errorf("personality %q missing role anchor %q", p, anchor)
		}
		assertNoUnported(t, out)
	}

	// Legacy "assistant" aliases to personal-assistant.
	if Build(withPersonality(opts, PersonalityAssistant)) != Build(withPersonality(opts, PersonalityPersonalAssistant)) {
		t.Error("legacy assistant should alias to personal-assistant output")
	}

	// Truly unknown personalities fall back to programmer.
	if got := Build(withPersonality(opts, Personality("unknown"))); got != programmer {
		t.Error("unknown personality should fall back to programmer output")
	}
}

func TestStubLiteShorterThanFull(t *testing.T) {
	t.Parallel()
	opts := Options{Identity: Identity{Model: "m"}, IsGitRepo: true}
	for _, p := range []Personality{PersonalitySysadmin, PersonalityPersonalAssistant, PersonalityCreativeAssistant} {
		full := Build(withPersonality(withVariant(opts, VariantFull), p))
		lite := Build(withPersonality(withVariant(opts, VariantLite), p))
		if len(lite) >= len(full) {
			t.Errorf("personality %q: lite (%d) should be shorter than full (%d)", p, len(lite), len(full))
		}
	}
}

func TestKnownPersonalityAndVariant(t *testing.T) {
	t.Parallel()

	for _, p := range []Personality{PersonalityProgrammer, PersonalitySysadmin, PersonalityAssistant, "PROGRAMMER", " sysadmin "} {
		if !KnownPersonality(p) {
			t.Errorf("KnownPersonality(%q) = false, want true", p)
		}
	}
	if KnownPersonality("nope") {
		t.Error("KnownPersonality(nope) = true, want false")
	}
	if !KnownVariant(VariantFull) || !KnownVariant(VariantLite) || !KnownVariant("FULL") {
		t.Error("full/lite should be known variants")
	}
	if KnownVariant("medium") {
		t.Error("medium should not be a known variant")
	}
}

func TestCommandPresentationRulesPresentExactlyOnce(t *testing.T) {
	t.Parallel()

	personalities := []Personality{
		PersonalityProgrammer,
		PersonalitySysadmin,
		PersonalityPersonalAssistant,
		PersonalityCreativeAssistant,
	}

	for _, p := range personalities {
		for _, v := range []Variant{VariantFull, VariantLite} {
			out := Build(Options{
				Personality: p,
				Variant:     v,
				Identity:    Identity{Model: "gpt-4o", ProviderName: "OpenRouter"},
			})

			count := strings.Count(out, "## Presenting Commands to the User")
			if count != 1 {
				t.Errorf("%s %s: expected '## Presenting Commands to the User' exactly once, got %d", p, v, count)
			}
			if !strings.Contains(out, "Sagittarius hard-wraps terminal output") {
				t.Errorf("%s %s: expected wrap caveat in prompt", p, v)
			}
		}
	}
}

func withPersonality(o Options, p Personality) Options {
	o.Personality = p
	return o
}

func withVariant(o Options, v Variant) Options {
	o.Variant = v
	return o
}

func assertNoUnported(t *testing.T, out string) {
	t.Helper()
	for _, tok := range unportedFeatures {
		if strings.Contains(out, tok) {
			t.Errorf("prompt leaked unported feature token %q", tok)
		}
	}
}
