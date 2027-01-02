package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/skills"
	"github.com/undeadindustries/sagittarius/internal/tools"
)

// fakeReadOnlyMCPTool is a read-only MCP double for the child-registry tests;
// it implements tools.ReadOnlyHinter so the ask-mode gate admits it.
type fakeReadOnlyMCPTool struct{ name string }

func (f fakeReadOnlyMCPTool) Name() string { return f.name }
func (f fakeReadOnlyMCPTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{Name: f.name}
}
func (f fakeReadOnlyMCPTool) RequiresConfirmation() bool { return false }
func (f fakeReadOnlyMCPTool) ReadOnlyHint() bool         { return true }
func (f fakeReadOnlyMCPTool) Execute(context.Context, map[string]any) (map[string]any, error) {
	return map[string]any{"result": "ok"}, nil
}

// TestRuntimeToolsForChildNilRuntime: a parent without a runtime (tests,
// headless without MCP) gives the child no extra tools, and must not panic.
func TestRuntimeToolsForChildNilRuntime(t *testing.T) {
	t.Parallel()
	h := newSubagentHarness(t, openAISettingsWithModelPins(nil))
	if got := h.parent.runtimeToolsForChild(ApprovalDefault); got != nil {
		t.Errorf("runtimeToolsForChild with no runtime = %v, want nil", got)
	}
}

// TestRuntimeToolsForChildIncludesSkillAndMCP: with a real catalog, the child
// inherits activate_skill and whatever MCP tools the manager has discovered.
func TestRuntimeToolsForChildIncludesSkillAndMCP(t *testing.T) {
	t.Parallel()

	ws, err := tools.NewWorkspace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cat, err := NewCatalog(CatalogConfig{Workspace: ws})
	if err != nil {
		t.Fatalf("NewCatalog: %v", err)
	}
	t.Cleanup(func() { _ = cat.Close() })

	h := newSubagentHarness(t, openAISettingsWithModelPins(nil))
	h.parent.runtime = &Runtime{Catalog: cat}

	got := h.parent.runtimeToolsForChild(ApprovalDefault)
	var names []string
	for _, tool := range got {
		names = append(names, tool.Name())
	}
	if !containsString(names, "activate_skill") {
		t.Errorf("child tools %v missing activate_skill", names)
	}

	off := false
	cat.RefreshBuiltinToggles(&config.Settings{
		Sagittarius: &config.SagittariusSettings{SkillsEnabled: &off},
	})
	gotDisabled := h.parent.runtimeToolsForChild(ApprovalDefault)
	for _, tool := range gotDisabled {
		if tool.Name() == "activate_skill" {
			t.Fatal("child tools still include activate_skill when skillsEnabled=false")
		}
	}
}

// fakeUntrustedMCPTool is a read-only MCP double from an untrusted server: its
// calls require confirmation, which a non-interactive child cannot give.
type fakeUntrustedMCPTool struct{ fakeReadOnlyMCPTool }

func (fakeUntrustedMCPTool) RequiresConfirmation() bool { return true }

// fakeMutatingMCPTool is a trusted write-capable (or unannotated) MCP double:
// it skips confirmation, yet its ReadOnlyHint is false so leased code_task and
// read-only children must not declare it.
type fakeMutatingMCPTool struct{ fakeReadOnlyMCPTool }

func (fakeMutatingMCPTool) ReadOnlyHint() bool { return false }

// TestFilterChildRuntimeTools: a child only inherits tools its approval policy
// and read-only/lease gates let it run unattended. Non-read-only MCP tools are
// dropped even under yolo so code_task never advertises calls leaseAllow would
// reject, while read-only MCP tools (such as calculator with readOnlyTools)
// remain available.
func TestFilterChildRuntimeTools(t *testing.T) {
	t.Parallel()
	trustedRO := fakeReadOnlyMCPTool{name: "mcp_trusted_calculate"}
	untrustedRO := fakeUntrustedMCPTool{fakeReadOnlyMCPTool{name: "mcp_untrusted_search"}}
	trustedWrite := fakeMutatingMCPTool{fakeReadOnlyMCPTool{name: "mcp_trusted_delete"}}

	cases := []struct {
		approval ApprovalMode
		want     []string
	}{
		{ApprovalDefault, []string{"mcp_trusted_calculate"}},
		{ApprovalAutoEdit, []string{"mcp_trusted_calculate", "mcp_untrusted_search"}},
		{ApprovalYolo, []string{"mcp_trusted_calculate", "mcp_untrusted_search"}},
	}
	for _, tc := range cases {
		t.Run(string(tc.approval), func(t *testing.T) {
			t.Parallel()
			got := filterChildRuntimeTools([]tools.Tool{trustedRO, untrustedRO, trustedWrite}, tc.approval)
			var names []string
			for _, tool := range got {
				names = append(names, tool.Name())
			}
			if len(names) != len(tc.want) {
				t.Fatalf("tools = %v, want %v", names, tc.want)
			}
			for i := range names {
				if names[i] != tc.want[i] {
					t.Errorf("tools = %v, want %v", names, tc.want)
				}
			}
		})
	}
}

// TestChildExtraToolsRegisteredAndDeclared: ExtraTools land in the child's
// registry and, for a read-only MCP tool and activate_skill in ask mode, in
// the declared tools the model actually sees (including the skills catalog).
func TestChildExtraToolsRegisteredAndDeclared(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	skillDir := filepath.Join(dir, ".sagittarius", "skills", "testskill")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: testskill\ndescription: A child test skill\n---\nBody.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mgr := skills.NewManager(dir, true)
	if err := mgr.Discover(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	skillTool := tools.NewActivateSkillTool(mgr)

	mcp := fakeReadOnlyMCPTool{name: "mcp_palace_search"}
	child, err := NewRunner(RunnerConfig{
		Generator:   &fakeGenerator{batches: [][]provider.StreamResponse{{{TextDelta: "ok", Done: true}}}},
		Model:       "child-model",
		WorkDir:     t.TempDir(),
		Interactive: false,
		Settings:    openAISettingsWithModelPins(nil),
		InitialMode: modes.ModeAsk,
		ExtraTools:  []tools.Tool{mcp, skillTool},
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	t.Cleanup(func() { _ = child.Close() })

	if _, ok := child.Registry().Lookup("mcp_palace_search"); !ok {
		t.Fatal("extra MCP tool not in child registry")
	}
	if _, ok := child.Registry().Lookup("activate_skill"); !ok {
		t.Fatal("extra activate_skill tool not in child registry")
	}

	// In ask mode the read-only MCP tool and activate_skill must be declared to the model.
	decls := child.Registry().ListDeclarationsForMode(modes.ModeAsk)
	var declared []string
	var skillDecl *provider.ToolDeclaration
	for _, d := range decls {
		declared = append(declared, d.Name)
		if d.Name == "activate_skill" {
			dCopy := d
			skillDecl = &dCopy
		}
	}
	if !containsString(declared, "mcp_palace_search") {
		t.Errorf("read-only MCP tool not declared in ask mode: %v", declared)
	}
	if !containsString(declared, "activate_skill") {
		t.Errorf("activate_skill tool not declared in ask mode: %v", declared)
	}
	if skillDecl == nil || !strings.Contains(skillDecl.Description, "Available skills:\n- testskill: A child test skill") {
		t.Errorf("activate_skill declaration in child missing catalog: %+v", skillDecl)
	}
}

// TestMCPToolAdapterForwardsReadOnlyHint is the latent AD-133 guard: the
// adapter must satisfy tools.ReadOnlyHinter or the mode and lease gates deny
// every MCP tool regardless of the server's annotation.
func TestMCPToolAdapterForwardsReadOnlyHint(t *testing.T) {
	t.Parallel()
	var _ tools.ReadOnlyHinter = (*mcpToolAdapter)(nil)
}
