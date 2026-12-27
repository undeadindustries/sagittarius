package prompt

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/tools"
)

var updateGolden = flag.Bool("update-golden", false, "rewrite golden prompt surface snapshots")

// goldenPromptEnv returns a fixed session-start environment snapshot so golden
// prompt tests are 100% deterministic across OSes, timezones, and git states.
func goldenPromptEnv() *Environment {
	return &Environment{
		Date:          "2026-01-01",
		WorkDir:       "/workspace/demo",
		Host:          "linux/amd64",
		Shell:         "/bin/bash",
		Branch:        "main",
		Status:        "clean",
		RecentCommits: "0000000 initial commit",
	}
}

func goldenPromptToolNames() []string {
	return []string{
		tools.ReadFileToolName,
		tools.WriteFileToolName,
		tools.EditToolName,
		tools.ListDirectoryToolName,
		tools.GrepToolName,
		tools.FindSymbolToolName,
		tools.ShellToolName,
		tools.WaitUntilToolName,
		tools.ProjectChecksToolName,
		tools.GoogleWebSearchToolName,
		tools.WebFetchToolName,
		tools.SaveMemoryToolName,
		tools.UpdateScratchpadToolName,
		tools.SearchSessionToolName,
		tools.TaskToolName,
		tools.CodeTaskToolName,
	}
}

func goldenBaseOptions(p Personality, v Variant) Options {
	return Options{
		Personality:       p,
		Variant:           v,
		Identity:          Identity{Model: "claude-opus-5-5", ProviderName: "Anthropic"},
		ToolNames:         goldenPromptToolNames(),
		Interactive:       true,
		IsGitRepo:         true,
		OS:                "linux",
		EditEnabled:       true,
		SymbolsEnabled:    true,
		MemoryEnabled:     true,
		ScratchpadEnabled: true,
		WaitUntilEnabled:  true,
		SkillsAvailable:   true,
		TaskEnabled:       true,
		CodeTaskEnabled:   true,
		Environment:       goldenPromptEnv(),
	}
}

func TestGoldenSystemPrompts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		opts Options
	}{
		{name: "programmer_full", opts: goldenBaseOptions(PersonalityProgrammer, VariantFull)},
		{name: "programmer_lite", opts: goldenBaseOptions(PersonalityProgrammer, VariantLite)},
		{name: "sysadmin_full", opts: goldenBaseOptions(PersonalitySysadmin, VariantFull)},
		{name: "sysadmin_lite", opts: goldenBaseOptions(PersonalitySysadmin, VariantLite)},
		{name: "personal_assistant_full", opts: goldenBaseOptions(PersonalityPersonalAssistant, VariantFull)},
		{name: "creative_assistant_full", opts: goldenBaseOptions(PersonalityCreativeAssistant, VariantFull)},
		{name: "team_lead_full", opts: goldenBaseOptions(PersonalityTeamLead, VariantFull)},
		{name: "team_lead_lite", opts: goldenBaseOptions(PersonalityTeamLead, VariantLite)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := Build(tc.opts)
			assertGoldenFile(t, filepath.Join("testdata", tc.name+".golden"), got)
		})
	}
}

func TestGoldenSubagentCharters(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		got  string
	}{
		{name: "subagent_research", got: ResearchSubagentCharter()},
		{name: "subagent_coding", got: CodingSubagentCharter([]string{"internal/foo.go"}, "Implement Foo()")},
		{name: "subagent_review", got: ReviewSubagentCharter()},
		{name: "subagent_fix", got: FixSubagentCharter([]string{"internal/foo.go"}, "Fix nil check")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertGoldenFile(t, filepath.Join("testdata", tc.name+".golden"), tc.got)
		})
	}
}

func assertGoldenFile(t *testing.T, path, got string) {
	t.Helper()
	if *updateGolden {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatalf("write golden %s: %v", path, err)
		}
		return
	}
	wantBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s: %v\nRun: go test ./internal/prompt -run TestGolden -update-golden", path, err)
	}
	want := strings.ReplaceAll(string(wantBytes), "\r\n", "\n")
	if got == want {
		return
	}
	t.Fatalf(
		"prompt surface drift detected in %s\n%s\nIf this prompt change is intentional, bless it with:\n  go test ./internal/prompt -run TestGolden -update-golden",
		path, firstDiffContext(want, got),
	)
}

func firstDiffContext(want, got string) string {
	wantLines := strings.Split(want, "\n")
	gotLines := strings.Split(got, "\n")
	n := min(len(wantLines), len(gotLines))
	for i := range n {
		if wantLines[i] != gotLines[i] {
			return "first difference at line " + itoa(i+1) + ":\n  want: " + wantLines[i] + "\n   got: " + gotLines[i]
		}
	}
	return "line count mismatch: want " + itoa(len(wantLines)) + ", got " + itoa(len(gotLines))
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
