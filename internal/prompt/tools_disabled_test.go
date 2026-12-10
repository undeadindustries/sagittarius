package prompt

import (
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/tools"
)

func TestBuildToolsDisabledOmitsAllToolReferences(t *testing.T) {
	t.Parallel()

	forbidden := []string{
		tools.ReadFileToolName,
		tools.WriteFileToolName,
		tools.ListDirectoryToolName,
		tools.ShellToolName,
		tools.GrepToolName,
		tools.FindSymbolToolName,
		tools.ProjectChecksToolName,
		tools.GoogleWebSearchToolName,
		tools.WebFetchToolName,
		tools.CodeTaskToolName,
		tools.SaveMemoryToolName,
		tools.ScriptToolName,
		tools.UpdateScratchpadToolName,
		tools.SearchSessionToolName,
		tools.WaitUntilToolName,
		tools.AskUserToolName,
		tools.PresentPlanToolName,
		tools.ActivateSkillToolName,
		"`" + tools.EditToolName + "`",
		"`" + tools.TaskToolName + "`",
		"# Available Tools",
		"emit no tool calls, the turn failed",
		"Execute, don't narrate",
		"using the tools available to you",
		"You have direct shell access to this machine",
	}

	personalities := []Personality{
		PersonalityProgrammer,
		PersonalitySysadmin,
		PersonalityPersonalAssistant,
		PersonalityCreativeAssistant,
	}

	for _, p := range personalities {
		for _, v := range []Variant{VariantFull, VariantLite} {
			for _, goos := range []string{"linux", windowsOS} {
				name := string(p) + "/" + string(v) + "/" + goos
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					out := Build(Options{
						Personality:       p,
						Variant:           v,
						Identity:          Identity{Model: "gemini-2.5-pro", ProviderName: "Gemini Enterprise"},
						ToolNames:         []string{tools.ReadFileToolName, tools.WriteFileToolName, tools.ShellToolName},
						Interactive:       true,
						IsGitRepo:         true,
						OS:                goos,
						EditEnabled:       true,
						SymbolsEnabled:    true,
						MemoryEnabled:     true,
						ScratchpadEnabled: true,
						WaitUntilEnabled:  true,
						SkillsAvailable:   true,
						Environment:       &Environment{Date: "2026-12-10", WorkDir: "/work/app", Branch: "main"},
						ToolsDisabled:     true,
					})

					if !strings.Contains(out, toolsDisabledDirective) {
						t.Errorf("missing tools-disabled directive:\n%s", out)
					}
					if !strings.Contains(out, "## Presenting Commands to the User") {
						t.Errorf("missing command presentation section:\n%s", out)
					}
					for _, bad := range forbidden {
						if strings.Contains(out, bad) {
							t.Errorf("tools-disabled prompt must not contain %q:\n%s", bad, out)
						}
					}
				})
			}
		}
	}

	t.Run("custom-body", func(t *testing.T) {
		t.Parallel()
		out := Build(Options{
			CustomBody:        "You are Atlas, an architecture reviewer.",
			Identity:          Identity{Model: "claude-sonnet-4-5", ProviderName: "Anthropic"},
			ToolNames:         []string{tools.ReadFileToolName, tools.WriteFileToolName, tools.ShellToolName},
			Interactive:       true,
			EditEnabled:       true,
			SymbolsEnabled:    true,
			ScratchpadEnabled: true,
			WaitUntilEnabled:  true,
			SkillsAvailable:   true,
			ToolsDisabled:     true,
		})
		if !strings.Contains(out, "You are Atlas, an architecture reviewer.") {
			t.Fatalf("missing custom body:\n%s", out)
		}
		if !strings.Contains(out, toolsDisabledDirective) {
			t.Fatalf("missing tools-disabled directive in custom prompt:\n%s", out)
		}
		for _, bad := range forbidden {
			if strings.Contains(out, bad) {
				t.Errorf("custom tools-disabled prompt must not contain %q:\n%s", bad, out)
			}
		}
	})
}
