package tools

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

func TestResolvePlanPath(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	plansDir := filepath.Join(root, PlansDirRelative)
	if err := os.MkdirAll(plansDir, 0o755); err != nil {
		t.Fatal(err)
	}
	planFile := filepath.Join(plansDir, "phase-01.md")
	if err := os.WriteFile(planFile, []byte("plan"), 0o644); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		path    string
		wantErr bool
	}{
		{name: "relative to plans dir", path: "phase-01.md"},
		{name: "relative to project root", path: PlansDirRelative + "/phase-01.md"},
		{name: "absolute under plans", path: planFile},
		{name: "outside plans absolute", path: filepath.Join(root, "README.md"), wantErr: true},
		{name: "traversal escape", path: "../outside.md", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := ResolvePlanPath(tt.path, root, plansDir)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}
			if err != nil {
				t.Fatalf("ResolvePlanPath: %v", err)
			}
		})
	}
}

func TestInteractionModeAllowAskBlocksWrites(t *testing.T) {
	t.Parallel()

	ws, err := NewWorkspace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	allowed, reason := InteractionModeAllow(modes.ModeAsk, WriteFileToolName, map[string]any{
		ParamFilePath:         "notes.md",
		WriteFileParamContent: "hi",
	}, ws)
	if allowed || reason == "" {
		t.Fatalf("ask mode should block write_file, got allowed=%v reason=%q", allowed, reason)
	}

	allowed, _ = InteractionModeAllow(modes.ModeAsk, ReadFileToolName, map[string]any{
		ParamFilePath: "notes.md",
	}, ws)
	if !allowed {
		t.Fatal("ask mode should allow read_file")
	}

	allowed, _ = InteractionModeAllow(modes.ModeAsk, ShellToolName, map[string]any{
		ShellParamCommand: "git status",
	}, ws)
	if !allowed {
		t.Fatal("ask mode should allow read-only shell commands")
	}

	allowed, reason = InteractionModeAllow(modes.ModeAsk, ShellToolName, map[string]any{
		ShellParamCommand: "rm -rf foo",
	}, ws)
	if allowed || reason == "" {
		t.Fatalf("ask mode should block mutating shell, got allowed=%v reason=%q", allowed, reason)
	}

	allowed, reason = grillModeAllow(ShellToolName, map[string]any{
		ShellParamCommand: "git status",
	}, nil)
	if allowed || reason == "" {
		t.Fatalf("grill mode should stay strictly non-shell, got allowed=%v reason=%q", allowed, reason)
	}
}

func TestInteractionModeAllowPlanWritesPlansOnly(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	plansDir := filepath.Join(root, SagittariusDirName, PlansSubdirName)
	if err := os.MkdirAll(plansDir, 0o755); err != nil {
		t.Fatal(err)
	}
	legacyDir := filepath.Join(root, PlansDirRelative)
	if err := os.MkdirAll(legacyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, "existing.md"), []byte("# Old"), 0o644); err != nil {
		t.Fatal(err)
	}
	ws, err := NewWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}

	allowed, _ := InteractionModeAllow(modes.ModePlan, WriteFileToolName, map[string]any{
		ParamFilePath:         SagittariusDirName + "/" + PlansSubdirName + "/new-plan.md",
		WriteFileParamContent: "plan body",
	}, ws)
	if !allowed {
		t.Fatal("plan mode should allow write under active plans dir")
	}

	// Legacy docs/plans/ allows editing an existing file but blocks creating new files.
	if ok, reason := InteractionModeAllow(modes.ModePlan, WriteFileToolName, map[string]any{
		ParamFilePath:         PlansDirRelative + "/existing.md",
		WriteFileParamContent: "revised",
	}, ws); !ok {
		t.Fatalf("plan mode should allow updating an existing legacy docs/plans file, got reason=%q", reason)
	}
	if ok, _ := InteractionModeAllow(modes.ModePlan, WriteFileToolName, map[string]any{
		ParamFilePath:         PlansDirRelative + "/brand-new.md",
		WriteFileParamContent: "new legacy",
	}, ws); ok {
		t.Fatal("plan mode must reject creating brand-new files under legacy docs/plans/")
	}

	allowed, reason := InteractionModeAllow(modes.ModePlan, WriteFileToolName, map[string]any{
		ParamFilePath:         filepath.Join(root, "src", "main.go"),
		WriteFileParamContent: "code",
	}, ws)
	if allowed || reason == "" {
		t.Fatalf("plan mode should block source writes, got allowed=%v reason=%q", allowed, reason)
	}
}

// TestInteractionModeAllowSaveMemoryDeniedInReadOnlyModes ensures the model
// cannot write memory from plan or ask mode: the user owns deletion, and
// read-only research subagents (which run in ask mode) should never mutate
// AGENTS.md.
func TestInteractionModeAllowSaveMemoryDeniedInReadOnlyModes(t *testing.T) {
	t.Parallel()

	for _, mode := range []modes.Mode{modes.ModeAsk, modes.ModePlan} {
		allowed, reason := InteractionModeAllow(mode, SaveMemoryToolName, map[string]any{
			SaveMemoryParamText: "remember this",
		}, nil)
		if allowed || reason == "" {
			t.Fatalf("%s mode should block save_memory, got allowed=%v reason=%q", mode, allowed, reason)
		}
	}

	allowed, _ := InteractionModeAllow(modes.ModeAgent, SaveMemoryToolName, map[string]any{
		SaveMemoryParamText: "remember this",
	}, nil)
	if !allowed {
		t.Fatal("agent mode should allow save_memory")
	}
}

func TestListDeclarationsForMode(t *testing.T) {
	t.Parallel()

	ws, err := NewWorkspace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	registry := NewBuiltinRegistry(ws)

	agentDecls := registry.ListDeclarationsForMode(modes.ModeAgent)
	askDecls := registry.ListDeclarationsForMode(modes.ModeAsk)
	planDecls := registry.ListDeclarationsForMode(modes.ModePlan)

	if len(askDecls) >= len(agentDecls) {
		t.Fatalf("ask declarations = %d, want fewer than agent %d", len(askDecls), len(agentDecls))
	}

	assertHasTool(t, askDecls, ReadFileToolName)
	assertHasTool(t, askDecls, GrepToolName)
	assertHasTool(t, askDecls, ShellToolName)
	assertMissingTool(t, askDecls, WriteFileToolName)
	assertMissingTool(t, askDecls, EditToolName)

	assertHasTool(t, planDecls, WriteFileToolName)
	assertHasTool(t, planDecls, EditToolName)
	assertHasTool(t, planDecls, ShellToolName)
}

func assertHasTool(t *testing.T, decls []provider.ToolDeclaration, name string) {
	t.Helper()
	for _, d := range decls {
		if d.Name == name {
			return
		}
	}
	t.Fatalf("expected tool %q in declarations", name)
}

func assertMissingTool(t *testing.T, decls []provider.ToolDeclaration, name string) {
	t.Helper()
	for _, d := range decls {
		if d.Name == name {
			t.Fatalf("tool %q should not be in declarations", name)
		}
	}
}

func TestSchedulerAskModeBlocksWrite(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	ws, err := NewWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	registry := NewBuiltinRegistry(ws)
	mode := modes.ModeAsk
	scheduler := NewScheduler(registry, Policy{Mode: ApprovalAutoEdit}, false, func() modes.Mode {
		return mode
	}, ws)

	responses, err := scheduler.Execute(t.Context(), []provider.ToolCall{{
		Name: WriteFileToolName,
		Args: map[string]any{
			ParamFilePath:         "out.txt",
			WriteFileParamContent: "data",
		},
	}}, func(ui.StreamEvent) {})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(responses) != 1 {
		t.Fatalf("responses = %d, want 1", len(responses))
	}
	if responses[0].Response["error"] == nil {
		t.Fatalf("expected error response, got %#v", responses[0].Response)
	}
	if fileExists(filepath.Join(root, "out.txt")) {
		t.Fatal("file should not have been written")
	}
}

func TestSchedulerPlanAndAskShellGating(t *testing.T) {
	t.Parallel()

	for _, mode := range []modes.Mode{modes.ModePlan, modes.ModeAsk} {
		t.Run(mode.String(), func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			ws, err := NewWorkspace(root)
			if err != nil {
				t.Fatal(err)
			}
			registry := NewBuiltinRegistry(ws)

			t.Run("VerdictReadOnly auto-runs under ApprovalDefault", func(t *testing.T) {
				scheduler := NewScheduler(registry, Policy{Mode: ApprovalDefault}, true, func() modes.Mode {
					return mode
				}, ws)
				var confirms int
				responses, err := scheduler.Execute(t.Context(), []provider.ToolCall{{
					Name: ShellToolName,
					Args: map[string]any{ShellParamCommand: "echo read-only-ok"},
				}}, func(ev ui.StreamEvent) {
					if ev.Type == ui.StreamToolConfirm {
						confirms++
						ev.ConfirmReply <- ui.ConfirmDeny
					}
				})
				if err != nil {
					t.Fatalf("Execute: %v", err)
				}
				if confirms != 0 {
					t.Fatalf("confirms = %d, want 0 for VerdictReadOnly", confirms)
				}
				if responses[0].Response["error"] != nil {
					t.Fatalf("unexpected error: %#v", responses[0].Response)
				}
			})

			t.Run("VerdictMutating hard-denied even under ApprovalYolo", func(t *testing.T) {
				scheduler := NewScheduler(registry, Policy{Mode: ApprovalYolo}, true, func() modes.Mode {
					return mode
				}, ws)
				var confirms int
				responses, err := scheduler.Execute(t.Context(), []provider.ToolCall{{
					Name: ShellToolName,
					Args: map[string]any{ShellParamCommand: "echo hi > blocked.txt"},
				}}, func(ev ui.StreamEvent) {
					if ev.Type == ui.StreamToolConfirm {
						confirms++
						ev.ConfirmReply <- ui.ConfirmOnce
					}
				})
				if err != nil {
					t.Fatalf("Execute: %v", err)
				}
				if confirms != 0 {
					t.Fatalf("confirms = %d, want 0 for VerdictMutating", confirms)
				}
				if responses[0].Response["error"] == nil {
					t.Fatalf("expected hard-deny error, got %#v", responses[0].Response)
				}
				if fileExists(filepath.Join(root, "blocked.txt")) {
					t.Fatal("mutating redirect must not execute")
				}
			})

			t.Run("VerdictUnknown triggers OneShotOnly confirmation under ApprovalDefault and refuses ConfirmSession", func(t *testing.T) {
				scheduler := NewScheduler(registry, Policy{Mode: ApprovalDefault}, true, func() modes.Mode {
					return mode
				}, ws)
				var confirms int
				var sawOneShot bool
				call := provider.ToolCall{
					Name: ShellToolName,
					Args: map[string]any{ShellParamCommand: "python3 -c 'print(123)'"},
				}
				emit := func(ev ui.StreamEvent) {
					if ev.Type == ui.StreamToolConfirm {
						confirms++
						if ev.OneShotOnly {
							sawOneShot = true
						}
						// Attempt to smuggle ConfirmSession; scheduler must not record a grant.
						ev.ConfirmReply <- ui.ConfirmSession
					}
				}
				if _, err := scheduler.Execute(t.Context(), []provider.ToolCall{call}, emit); err != nil {
					t.Fatalf("Execute 1: %v", err)
				}
				if _, err := scheduler.Execute(t.Context(), []provider.ToolCall{call}, emit); err != nil {
					t.Fatalf("Execute 2: %v", err)
				}
				if confirms != 2 || !sawOneShot {
					t.Fatalf("confirms=%d sawOneShot=%v, want confirms=2 sawOneShot=true", confirms, sawOneShot)
				}
				if grants := scheduler.SessionGrants(); len(grants) != 0 {
					t.Fatalf("SessionGrants = %v, want empty on oneShotOnly", grants)
				}
			})

			t.Run("VerdictUnknown auto-runs under ApprovalYolo without prompting", func(t *testing.T) {
				scheduler := NewScheduler(registry, Policy{Mode: ApprovalYolo}, true, func() modes.Mode {
					return mode
				}, ws)
				var confirms int
				responses, err := scheduler.Execute(t.Context(), []provider.ToolCall{{
					Name: ShellToolName,
					Args: map[string]any{ShellParamCommand: "python3 -c 'print(123)'"},
				}}, func(ev ui.StreamEvent) {
					if ev.Type == ui.StreamToolConfirm {
						confirms++
						ev.ConfirmReply <- ui.ConfirmDeny
					}
				})
				if err != nil {
					t.Fatalf("Execute: %v", err)
				}
				if confirms != 0 {
					t.Fatalf("confirms = %d, want 0 under ApprovalYolo", confirms)
				}
				if responses[0].Response["error"] != nil {
					t.Fatalf("unexpected error under ApprovalYolo: %#v", responses[0].Response)
				}
			})

			t.Run("VerdictUnknown fails closed when non-interactive under ApprovalDefault", func(t *testing.T) {
				scheduler := NewScheduler(registry, Policy{Mode: ApprovalDefault}, false, func() modes.Mode {
					return mode
				}, ws)
				responses, err := scheduler.Execute(t.Context(), []provider.ToolCall{{
					Name: ShellToolName,
					Args: map[string]any{ShellParamCommand: "python3 -c 'print(123)'"},
				}}, func(ui.StreamEvent) {})
				if err != nil {
					t.Fatalf("Execute: %v", err)
				}
				if responses[0].Response["error"] == nil {
					t.Fatalf("expected non-interactive denial error, got %#v", responses[0].Response)
				}
			})

			t.Run("VerdictUnknown still fails closed with WithAutoDenyConfirmations even under ApprovalYolo", func(t *testing.T) {
				scheduler := NewScheduler(registry, Policy{Mode: ApprovalYolo}, false, func() modes.Mode {
					return mode
				}, ws, WithAutoDenyConfirmations("side question read-only"))
				responses, err := scheduler.Execute(t.Context(), []provider.ToolCall{{
					Name: ShellToolName,
					Args: map[string]any{ShellParamCommand: "python3 -c 'print(123)'"},
				}}, func(ui.StreamEvent) {})
				if err != nil {
					t.Fatalf("Execute: %v", err)
				}
				if responses[0].Response["error"] == nil {
					t.Fatalf("expected auto-deny error, got %#v", responses[0].Response)
				}
			})
		})
	}
}

func TestSchedulerReadOnlyPolicyYoloShellEscalation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		mode           modes.Mode
		readOnlyPolicy ReadOnlyPolicy
		interactive    bool
		command        string
		wantVerdict    ShellVerdict
		confirmReply   ui.ConfirmDecision
		wantConfirms   int
		wantOneShot    bool
		wantError      bool
	}{
		{
			name:           "PolicyShellInspect headless YOLO denies VerdictUnknown script",
			mode:           modes.ModeAgent,
			readOnlyPolicy: PolicyShellInspect,
			interactive:    false,
			command:        "./script.sh",
			wantVerdict:    VerdictUnknown,
			wantConfirms:   0,
			wantError:      true,
		},
		{
			name:           "PolicyShellInspect headless YOLO denies VerdictUnknown python",
			mode:           modes.ModeAgent,
			readOnlyPolicy: PolicyShellInspect,
			interactive:    false,
			command:        "python3 -c 'print(1)'",
			wantVerdict:    VerdictUnknown,
			wantConfirms:   0,
			wantError:      true,
		},
		{
			name:           "PolicyShellInspect headless YOLO allows VerdictReadOnly git status",
			mode:           modes.ModeAgent,
			readOnlyPolicy: PolicyShellInspect,
			interactive:    false,
			command:        "git status",
			wantVerdict:    VerdictReadOnly,
			wantConfirms:   0,
			wantError:      false,
		},
		{
			name:           "PolicyInspect interactive YOLO escalates VerdictUnknown to one-shot confirm",
			mode:           modes.ModeAgent,
			readOnlyPolicy: PolicyInspect,
			interactive:    true,
			command:        "python3 -c 'print(1)'",
			wantVerdict:    VerdictUnknown,
			confirmReply:   ui.ConfirmSession, // scheduler must still treat as one-shot and not persist grant
			wantConfirms:   1,
			wantOneShot:    true,
			wantError:      false,
		},
		{
			name:           "PolicyInspect interactive YOLO denies VerdictUnknown when user denies",
			mode:           modes.ModeAgent,
			readOnlyPolicy: PolicyInspect,
			interactive:    true,
			command:        "./script.sh",
			wantVerdict:    VerdictUnknown,
			confirmReply:   ui.ConfirmDeny,
			wantConfirms:   1,
			wantOneShot:    true,
			wantError:      true,
		},
		{
			name:           "PolicyInspect interactive YOLO allows VerdictReadOnly without prompt",
			mode:           modes.ModeAgent,
			readOnlyPolicy: PolicyInspect,
			interactive:    true,
			command:        "echo ok",
			wantVerdict:    VerdictReadOnly,
			wantConfirms:   0,
			wantError:      false,
		},
		{
			name:           "ModePlan PolicyNone interactive YOLO auto-settles VerdictUnknown",
			mode:           modes.ModePlan,
			readOnlyPolicy: PolicyNone,
			interactive:    true,
			command:        "python3 -c 'print(1)'",
			wantVerdict:    VerdictUnknown,
			wantConfirms:   0,
			wantError:      false,
		},
		{
			name:           "ModeAsk PolicyNone interactive YOLO auto-settles VerdictUnknown",
			mode:           modes.ModeAsk,
			readOnlyPolicy: PolicyNone,
			interactive:    true,
			command:        "python3 -c 'print(1)'",
			wantVerdict:    VerdictUnknown,
			wantConfirms:   0,
			wantError:      false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got, _ := ClassifyShellReadOnly(tt.command); got != tt.wantVerdict {
				t.Fatalf("ClassifyShellReadOnly(%q) = %v, want %v", tt.command, got, tt.wantVerdict)
			}

			root := t.TempDir()
			ws, err := NewWorkspace(root)
			if err != nil {
				t.Fatal(err)
			}
			registry := NewBuiltinRegistry(ws)
			scheduler := NewScheduler(
				registry,
				Policy{Mode: ApprovalYolo},
				tt.interactive,
				func() modes.Mode { return tt.mode },
				ws,
				WithReadOnlyPolicy(func() ReadOnlyPolicy { return tt.readOnlyPolicy }),
			)

			var confirms int
			var sawOneShot bool
			responses, err := scheduler.Execute(t.Context(), []provider.ToolCall{{
				Name: ShellToolName,
				Args: map[string]any{ShellParamCommand: tt.command},
			}}, func(ev ui.StreamEvent) {
				if ev.Type == ui.StreamToolConfirm {
					confirms++
					if ev.OneShotOnly {
						sawOneShot = true
					}
					ev.ConfirmReply <- tt.confirmReply
				}
			})
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if len(responses) != 1 {
				t.Fatalf("responses = %d, want 1", len(responses))
			}
			if confirms != tt.wantConfirms {
				t.Fatalf("confirms = %d, want %d (response=%#v)", confirms, tt.wantConfirms, responses[0].Response)
			}
			if tt.wantOneShot && !sawOneShot {
				t.Fatalf("expected OneShotOnly=true on StreamToolConfirm")
			}
			if tt.wantOneShot {
				if grants := scheduler.SessionGrants(); len(grants) != 0 {
					t.Fatalf("SessionGrants = %v, want empty on one-shot escalation", grants)
				}
			}
			hasErr := responses[0].Response["error"] != nil
			if hasErr != tt.wantError {
				t.Fatalf("hasError = %v, want %v (response=%#v)", hasErr, tt.wantError, responses[0].Response)
			}
		})
	}
}

func TestTeamLeadAndPlanModeToolAndPathGates(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	outside := t.TempDir()
	ws, err := NewWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".sagittarius", "team", "team-1", "coder"), 0o755); err != nil {
		t.Fatal(err)
	}
	escapeLink := filepath.Join(root, ".sagittarius", "team", "escape")
	if err := os.Symlink(outside, escapeLink); err != nil {
		t.Skipf("symlink unsupported on host: %v", err)
	}

	// 1. team_* tools are strictly gated to ModeTeamLead (never leaked into Agent/Plan/Ask/Debug).
	teamTools := []string{
		TeamStatusToolName,
		TeamCreateMemberToolName,
		TeamConfigureMemberToolName,
		TeamSendToolName,
		TeamWaitToolName,
		TeamReleaseMemberToolName,
	}
	for _, toolName := range teamTools {
		for _, m := range []modes.Mode{modes.ModeAgent, modes.ModePlan, modes.ModeAsk, modes.ModeDebug} {
			if ok, reason := InteractionModeAllow(m, toolName, nil, ws); ok || reason == "" {
				t.Fatalf("%s in %s: got allowed=%v reason=%q, want denied", toolName, m, ok, reason)
			}
		}
		if ok, reason := InteractionModeAllow(modes.ModeTeamLead, toolName, nil, ws); !ok {
			t.Fatalf("%s in ModeTeamLead: got denied (%s), want allowed", toolName, reason)
		}
	}

	// 2. ModeTeamLead blocks code-edit, shell, and subagent tools, while allowing read-only + /goal + ask_user.
	for _, blocked := range []string{
		EditToolName,
		ShellToolName,
		PresentPlanToolName,
		SaveMemoryToolName,
		"task",
		"code_task",
	} {
		if ok, reason := InteractionModeAllow(modes.ModeTeamLead, blocked, map[string]any{}, ws); ok || reason == "" {
			t.Fatalf("ModeTeamLead should block %s, got allowed=%v reason=%q", blocked, ok, reason)
		}
	}
	for _, allowedTool := range []string{
		ReadFileToolName,
		GrepToolName,
		FindSymbolToolName,
		AskUserToolName,
		"get_goal",
		"update_goal",
	} {
		if ok, reason := InteractionModeAllow(modes.ModeTeamLead, allowedTool, nil, ws); !ok {
			t.Fatalf("ModeTeamLead should allow %s, got denied: %s", allowedTool, reason)
		}
	}

	// 3. Path containment for write_file in ModeTeamLead and write_file/edit in ModePlan.
	if err := os.MkdirAll(filepath.Join(root, PlansDirRelative), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, PlansDirRelative, "existing-spec.md"), []byte("# existing"), 0o644); err != nil {
		t.Fatal(err)
	}
	pathCases := []struct {
		name    string
		relPath string
		wantOK  bool
	}{
		{name: "active fallback plans allowed", relPath: ".sagittarius/plans/game-spec.md", wantOK: true},
		{name: "existing legacy docs plans allowed", relPath: "docs/plans/existing-spec.md", wantOK: true},
		{name: "new legacy docs plans blocked", relPath: "docs/plans/new-spec.md", wantOK: false},
		{name: "sagittarius team handoff allowed", relPath: ".sagittarius/team/team-1/coder/plan.md", wantOK: true},
		{name: "source file blocked", relPath: "src/main.go", wantOK: false},
		{name: "dotdot traversal out of team blocked", relPath: ".sagittarius/team/../../evil.go", wantOK: false},
		{name: "symlink escape out of team blocked", relPath: ".sagittarius/team/escape/leaked.md", wantOK: false},
	}
	for _, tc := range pathCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			args := map[string]any{
				ParamFilePath:         tc.relPath,
				WriteFileParamContent: "# spec",
			}
			gotLead, _ := InteractionModeAllow(modes.ModeTeamLead, WriteFileToolName, args, ws)
			if gotLead != tc.wantOK {
				t.Errorf("ModeTeamLead write_file(%q) = %v, want %v", tc.relPath, gotLead, tc.wantOK)
			}
			gotPlanWrite, _ := InteractionModeAllow(modes.ModePlan, WriteFileToolName, args, ws)
			if gotPlanWrite != tc.wantOK {
				t.Errorf("ModePlan write_file(%q) = %v, want %v", tc.relPath, gotPlanWrite, tc.wantOK)
			}
			gotPlanEdit, _ := InteractionModeAllow(modes.ModePlan, EditToolName, map[string]any{
				ParamFilePath: tc.relPath,
			}, ws)
			if gotPlanEdit != tc.wantOK {
				t.Errorf("ModePlan edit(%q) = %v, want %v", tc.relPath, gotPlanEdit, tc.wantOK)
			}
			gotLeadEdit, _ := InteractionModeAllow(modes.ModeTeamLead, EditToolName, map[string]any{
				ParamFilePath: tc.relPath,
			}, ws)
			if gotLeadEdit != tc.wantOK {
				t.Errorf("ModeTeamLead edit(%q) = %v, want %v", tc.relPath, gotLeadEdit, tc.wantOK)
			}
			gotLeadPresent, _ := InteractionModeAllow(modes.ModeTeamLead, PresentPlanToolName, map[string]any{
				PresentPlanParamPath: tc.relPath,
			}, ws)
			wantPresent := tc.wantOK || tc.name == "new legacy docs plans blocked"
			if gotLeadPresent != wantPresent {
				t.Errorf("ModeTeamLead present_plan(%q) = %v, want %v", tc.relPath, gotLeadPresent, wantPresent)
			}
		})
	}

	if ok, _ := InteractionModeAllow(modes.ModeAgent, PresentPlanToolName, nil, ws); ok {
		t.Error("ModeAgent must not allow present_plan")
	}
	if ok, _ := InteractionModeAllow(modes.ModeTeamLead, PresentPlanToolName, nil, ws); !ok {
		t.Error("ModeTeamLead must expose present_plan")
	}
}
