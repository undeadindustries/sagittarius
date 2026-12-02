package slash_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/slash"
)

func TestOperationsListsEveryRegisteredCommandOnce(t *testing.T) {
	t.Parallel()

	reg := slash.NewRegistry()
	ops := reg.Operations()
	if len(ops) == 0 {
		t.Fatal("Operations() returned empty slice")
	}

	seen := make(map[string]slash.Operation, len(ops))
	for i, op := range ops {
		key := strings.Join(op.Path, " ")
		if _, dup := seen[key]; dup {
			t.Fatalf("duplicate operation path %q", key)
		}
		seen[key] = op

		if i > 0 {
			prev := strings.ToLower(strings.Join(ops[i-1].Path, " "))
			cur := strings.ToLower(key)
			if prev > cur {
				t.Fatalf("Operations() not sorted: %q came before %q", ops[i-1].Path, op.Path)
			}
		}

		cmd, canonical := reg.LookupExact(op.Path)
		if cmd == nil {
			t.Fatalf("LookupExact(%v) = nil for operation in Operations()", op.Path)
		}
		if !reflect.DeepEqual(canonical, op.Path) {
			t.Fatalf("LookupExact(%v) canonical = %v, want %v", op.Path, canonical, op.Path)
		}
	}

	// Verify every visible tree node is present in Operations(), plus known
	// hidden scripting subcommands.
	var visibleCount int
	var countVisible func(prefix []string, cmds []slash.Command)
	countVisible = func(prefix []string, cmds []slash.Command) {
		for _, c := range cmds {
			p := append(append([]string(nil), prefix...), c.Name)
			key := strings.Join(p, " ")
			if _, ok := seen[key]; !ok {
				t.Errorf("command %q missing from Operations()", key)
			}
			visibleCount++
			countVisible(p, c.SubCommands)
		}
	}
	countVisible(nil, reg.List())

	for _, hiddenKey := range []string{
		"modes override",
		"modes clear",
		"subagents set",
		"subagents clear",
		"subagents reset",
	} {
		op, ok := seen[hiddenKey]
		if !ok {
			t.Errorf("hidden command %q missing from Operations()", hiddenKey)
			continue
		}
		if !op.Hidden {
			t.Errorf("operation %q has Hidden=false, want true", hiddenKey)
		}
	}
	if len(ops) < visibleCount {
		t.Fatalf("len(Operations()) = %d, want >= %d visible commands", len(ops), visibleCount)
	}
}

func TestProcessorInvokeMatchesProcess(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		input string
		path  []string
		args  string
	}{
		{name: "help", input: "/help", path: []string{"help"}, args: ""},
		{name: "about", input: "/about", path: []string{"about"}, args: ""},
		{name: "mode show", input: "/mode show", path: []string{"mode", "show"}, args: ""},
		{name: "mode switch", input: "/plan", path: []string{"plan"}, args: ""},
		{name: "chat rename", input: "/chat rename My Title", path: []string{"chat", "rename"}, args: "My Title"},
		{name: "constraints add", input: "/constraints add stay scoped", path: []string{"constraints", "add"}, args: "stay scoped"},
		{name: "constraints parent usage", input: "/constraints", path: []string{"constraints"}, args: ""},
		{name: "hidden modes override", input: "/modes override plan anthropic/claude-sonnet-4-6 project", path: []string{"modes", "override"}, args: "plan anthropic/claude-sonnet-4-6 project"},
		{name: "settings dialog", input: "/settings", path: []string{"settings"}, args: ""},
		{name: "case insensitive path", input: "/STATS Tools", path: []string{"STATS", "Tools"}, args: ""},
		{name: "unknown command", input: "/nonexistent", path: []string{"nonexistent"}, args: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			proc := slash.NewProcessor()
			depsA := slash.Deps{Hooks: &mockHooks{workDir: t.TempDir()}}
			depsB := slash.Deps{Hooks: &mockHooks{workDir: t.TempDir()}}

			gotProcess := proc.Process(context.Background(), tc.input, depsA)
			gotInvoke := proc.Invoke(context.Background(), tc.path, tc.args, depsB)

			if !reflect.DeepEqual(gotInvoke, gotProcess) {
				t.Fatalf("Invoke(%v, %q) = %+v, want Process(%q) = %+v",
					tc.path, tc.args, gotInvoke, tc.input, gotProcess)
			}
		})
	}
}

// TestInteractiveFlagMatchesDialogHandlers guards that every registered command
// whose bare invocation opens an overlay dialog sets Interactive=true, and no
// non-dialog command sets Interactive=true falsely.
func TestInteractiveFlagMatchesDialogHandlers(t *testing.T) {
	t.Parallel()

	proc := slash.NewProcessor()
	ops := proc.Registry().Operations()

	for _, op := range ops {
		t.Run(strings.Join(op.Path, "_"), func(t *testing.T) {
			deps := slash.Deps{
				Hooks: &mockHooks{workDir: t.TempDir()},
			}
			res := proc.Invoke(context.Background(), op.Path, "", deps)
			opensDialog := res.OpenDialog != ""
			if opensDialog && !op.Interactive {
				t.Fatalf("command /%s opened dialog %q on bare invocation, but Interactive=false",
					strings.Join(op.Path, " "), res.OpenDialog)
			}
			if !opensDialog && op.Interactive {
				t.Fatalf("command /%s has Interactive=true, but bare invocation did not open a dialog (res=%+v)",
					strings.Join(op.Path, " "), res)
			}
		})
	}
}
