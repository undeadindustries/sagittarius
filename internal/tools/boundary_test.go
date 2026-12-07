package tools

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func newTestWorkspace(t *testing.T) *Workspace {
	t.Helper()
	ws, err := NewWorkspace(t.TempDir())
	if err != nil {
		t.Fatalf("NewWorkspace: %v", err)
	}
	return ws
}

func TestProjectBoundaryAllow(t *testing.T) {
	ws := newTestWorkspace(t)
	outside := filepath.Join(filepath.Dir(ws.Root()), "escape.txt")
	protected := filepath.Join(ws.Root(), ".sagittarius", "snapshots", "x.jsonl")
	trashPath := filepath.Join(ws.Root(), ".sagittarius", "trash", "id1", "payload")
	gitHook := filepath.Join(ws.Root(), ".git", "hooks", "pre-commit")
	gitConfig := filepath.Join(ws.Root(), ".git", "config")

	cases := []struct {
		name    string
		enforce bool
		tool    string
		args    map[string]any
		want    bool
	}{
		{"write inside, enforce on", true, WriteFileToolName,
			map[string]any{ParamFilePath: "in.txt"}, true},
		{"write absolute outside, enforce on", true, WriteFileToolName,
			map[string]any{ParamFilePath: outside}, false},
		{"write ../ outside, enforce on", true, WriteFileToolName,
			map[string]any{ParamFilePath: "../escape.txt"}, false},
		{"edit ../ outside, enforce on", true, EditToolName,
			map[string]any{ParamFilePath: "../escape.txt"}, false},
		{"write outside, enforce off", false, WriteFileToolName,
			map[string]any{ParamFilePath: outside}, true},
		{"protected snapshot path always blocked, enforce off", false, WriteFileToolName,
			map[string]any{ParamFilePath: protected}, false},
		{"protected trash path always blocked, enforce off", false, WriteFileToolName,
			map[string]any{ParamFilePath: trashPath}, false},
		{"git hook blocked on write, enforce off", false, WriteFileToolName,
			map[string]any{ParamFilePath: gitHook}, false},
		{"git config blocked on edit, enforce off", false, EditToolName,
			map[string]any{ParamFilePath: gitConfig}, false},
		{"shell write outside, enforce on", true, ShellToolName,
			map[string]any{ShellParamCommand: "echo hi > /tmp/escape.txt"}, false},
		{"shell write inside, enforce on", true, ShellToolName,
			map[string]any{ShellParamCommand: "echo hi > notes.txt"}, true},
		{"shell read outside, enforce on", true, ShellToolName,
			map[string]any{ShellParamCommand: "cat /etc/hosts"}, true},
		{"read tool always allowed", true, ReadFileToolName,
			map[string]any{ParamFilePath: outside}, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := ProjectBoundaryAllow(tc.enforce, tc.tool, tc.args, ws)
			if got != tc.want {
				t.Fatalf("allowed = %v (%q), want %v", got, reason, tc.want)
			}
		})
	}

	if runtime.GOOS != "windows" {
		t.Run("symlink into git hooks blocked", func(t *testing.T) {
			hooksDir := filepath.Join(ws.Root(), ".git", "hooks")
			if err := os.MkdirAll(hooksDir, 0o755); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(ws.Root(), "innocent-hook.sh")
			if err := os.Symlink(filepath.Join(hooksDir, "post-checkout"), link); err != nil {
				t.Fatal(err)
			}
			got, _ := ProjectBoundaryAllow(true, WriteFileToolName, map[string]any{ParamFilePath: "innocent-hook.sh"}, ws)
			if got {
				t.Fatal("expected symlink targeting .git/hooks to be blocked")
			}
		})
	}

	t.Run("IsProtectedEditPath honors extraGlobs and case folding", func(t *testing.T) {
		if !IsProtectedEditPath(ws.Root(), filepath.Join(ws.Root(), ".GIT", "Hooks", "pre-push"), nil) {
			t.Fatal("expected case-folded .GIT/Hooks/pre-push to be protected")
		}
		if !IsProtectedEditPath(ws.Root(), filepath.Join(ws.Root(), "secrets.env"), []string{"*.env"}) {
			t.Fatal("expected *.env extraGlob match to be protected")
		}
		if IsProtectedEditPath(ws.Root(), filepath.Join(ws.Root(), "README.md"), []string{"*.env"}) {
			t.Fatal("unexpected protection on README.md")
		}
	})
}

func TestShellMutatesOutsideRoot(t *testing.T) {
	root := t.TempDir()
	cases := []struct {
		name    string
		command string
		want    bool
	}{
		{"redirect to absolute", "echo x > /tmp/out.txt", true},
		{"append redirect to absolute", "echo x >> /etc/hosts", true},
		{"fd redirect to absolute", "make 2> /var/log/build.log", true},
		{"redirect inside", "echo x > build.log", false},
		{"rm parent escape", "rm ../secret", true},
		{"rm inside", "rm build/output.o", false},
		{"mv dest outside", "mv local.txt /tmp/local.txt", true},
		{"cp source outside dest inside", "cp /etc/hosts ./hosts", false},
		{"mkdir absolute outside", "mkdir /opt/thing", true},
		{"tee outside", "echo x | tee /etc/motd", true},
		{"sed in place outside", "sed -i 's/a/b/' /etc/hosts", true},
		{"sed read only", "sed 's/a/b/' /etc/hosts", false},
		{"home escape", "rm ~/important", true},
		{"chained inside", "mkdir build && rm build/old.o", false},
		{"plain read", "cat README.md", false},
		{"stderr to dev null", "ls /opt 2>/dev/null", false},
		{"stderr dup to stdout", "go build ./... 2>&1 | tail -5", false},
		{"bash >&file outside", "make >& /tmp/build.log", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, target := ShellMutatesOutsideRoot(tc.command, root)
			if got != tc.want {
				t.Fatalf("ShellMutatesOutsideRoot(%q) = %v (%q), want %v",
					tc.command, got, target, tc.want)
			}
		})
	}
}

func TestIsProtectedWritePath(t *testing.T) {
	root := "/proj"
	cases := []struct {
		path string
		want bool
	}{
		{"/proj/.sagittarius/snapshots/s.jsonl", true},
		{"/proj/.sagittarius/snapshots", true},
		{"/proj/.sagittarius/settings.json", false},
		{"/proj/src/main.go", false},
	}
	for _, tc := range cases {
		if got := IsProtectedWritePath(root, tc.path); got != tc.want {
			t.Errorf("IsProtectedWritePath(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}
