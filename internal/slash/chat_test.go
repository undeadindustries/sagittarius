package slash_test

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	stdpath "path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/slash"
	"github.com/undeadindustries/sagittarius/internal/tools"
)

func TestChatRegistered(t *testing.T) {
	t.Parallel()
	p := slash.NewProcessor()
	help := p.Registry().RenderHelp()
	if !strings.Contains(help, "/chat") {
		t.Fatalf("help missing /chat\n%s", help)
	}
}

// TestClearResetsScrollback verifies /clear asks every surface to drop the old
// transcript, so the GUI receives scrollback_reset instead of keeping stale cards.
func TestClearResetsScrollback(t *testing.T) {
	t.Parallel()
	deps, _, _ := testDeps(t, nil)
	res := slash.NewProcessor().Process(context.Background(), "/clear", deps)
	if res.Err != nil {
		t.Fatalf("unexpected error: %v", res.Err)
	}
	if !res.ClearScrollback {
		t.Fatal("/clear result did not set ClearScrollback")
	}
}

func TestChatDebug(t *testing.T) {
	t.Parallel()
	deps, _, _ := testDeps(t, nil)
	p := slash.NewProcessor()

	res := p.Process(context.Background(), "/chat debug", deps)
	if res.Err != nil {
		t.Fatalf("unexpected error: %v", res.Err)
	}
	joined := strings.Join(res.Messages, "\n")
	if !strings.Contains(joined, "sagittarius-request-test.json") {
		t.Fatalf("debug output missing request file path: %q", joined)
	}
}

func TestChatResumeScrollback(t *testing.T) {
	t.Parallel()
	deps, _, _ := testDeps(t, nil)
	p := slash.NewProcessor()

	// "alpha" is a checkpoint in the test hooks; an unknown ref would go to the
	// session lookup instead and never reach the checkpoint repaint path.
	res := p.Process(context.Background(), "/chat resume alpha", deps)
	if res.Err != nil {
		t.Fatalf("unexpected error: %v", res.Err)
	}
	if len(res.Scrollback) != 2 {
		t.Fatalf("expected 2 restored scrollback entries, got %d", len(res.Scrollback))
	}
	if res.Scrollback[0].Role != slash.ScrollUser || res.Scrollback[1].Role != slash.ScrollAssistant {
		t.Fatalf("unexpected scrollback roles: %+v", res.Scrollback)
	}
}

func TestChatShareRejectsBadExtension(t *testing.T) {
	t.Parallel()
	deps, _, _ := testDeps(t, nil)
	p := slash.NewProcessor()

	res := p.Process(context.Background(), "/chat share notes.txt", deps)
	if res.Err == nil {
		t.Fatal("expected error for unsupported extension")
	}
	if !strings.Contains(res.Err.Error(), "only .md and .json") {
		t.Fatalf("unexpected error: %v", res.Err)
	}
}

func TestChatList(t *testing.T) {
	t.Parallel()
	deps, _, _ := testDeps(t, nil)
	p := slash.NewProcessor()

	res := p.Process(context.Background(), "/chat list", deps)
	if res.Err != nil {
		t.Fatalf("unexpected error: %v", res.Err)
	}
	joined := strings.Join(res.Messages, "\n")
	for _, want := range []string{"alpha", "beta"} {
		if !strings.Contains(joined, want) {
			t.Errorf("list output missing %q\n%s", want, joined)
		}
	}
}

func TestChatSave(t *testing.T) {
	t.Parallel()
	deps, _, _ := testDeps(t, nil)
	p := slash.NewProcessor()

	res := p.Process(context.Background(), "/chat save mytag", deps)
	if res.Err != nil {
		t.Fatalf("unexpected error: %v", res.Err)
	}
	joined := strings.Join(res.Messages, "\n")
	if !strings.Contains(joined, "mytag") {
		t.Fatalf("save output missing tag: %q", joined)
	}
}

// TestChatSaveArgParsing covers the tag/force split. A multi-word name used to
// be truncated to its first word and the rest dropped in silence, so
// "/chat save sglang testing" saved a checkpoint called "sglang".
func TestChatSaveArgParsing(t *testing.T) {
	t.Parallel()

	cases := []struct {
		args      string
		wantTag   string
		wantForce bool
	}{
		{args: "sglang", wantTag: "sglang", wantForce: false},
		{args: "sglang testing", wantTag: "sglang-testing", wantForce: false},
		{args: "sglang testing force", wantTag: "sglang-testing", wantForce: true},
		{args: "sglang   testing", wantTag: "sglang-testing", wantForce: false},
		{args: "sglang --force", wantTag: "sglang", wantForce: true},
		{args: "sglang -f", wantTag: "sglang", wantForce: true},
		// Only a trailing token is the flag, so "force" mid-name is part of it.
		{args: "my force checkpoint", wantTag: "my-force-checkpoint", wantForce: false},
		// A lone "force" has to be the tag: there is nothing else to name.
		{args: "force", wantTag: "force", wantForce: false},
	}

	for _, tc := range cases {
		t.Run(tc.args, func(t *testing.T) {
			deps, _, hooks := testDeps(t, nil)
			p := slash.NewProcessor()

			res := p.Process(context.Background(), "/chat save "+tc.args, deps)
			if res.Err != nil {
				t.Fatalf("unexpected error: %v", res.Err)
			}
			if hooks.savedTag != tc.wantTag {
				t.Errorf("tag = %q, want %q", hooks.savedTag, tc.wantTag)
			}
			if hooks.savedForce != tc.wantForce {
				t.Errorf("force = %v, want %v", hooks.savedForce, tc.wantForce)
			}
			if !strings.Contains(strings.Join(res.Messages, "\n"), tc.wantTag) {
				t.Errorf("output must echo the resolved tag %q: %v", tc.wantTag, res.Messages)
			}
		})
	}
}

// TestChatCheckpointTagRoundTrip asserts resume and delete normalize a
// multi-word name the same way save does, so a name saved in two words is
// reachable by typing it the same way.
func TestChatCheckpointTagRoundTrip(t *testing.T) {
	t.Parallel()

	for _, cmd := range []string{"/chat resume", "/chat load", "/chat delete"} {
		t.Run(cmd, func(t *testing.T) {
			deps, _, _ := testDeps(t, nil)
			p := slash.NewProcessor()

			res := p.Process(context.Background(), cmd+" sglang testing", deps)
			if res.Err != nil {
				t.Fatalf("unexpected error: %v", res.Err)
			}
			joined := strings.Join(res.Messages, "\n")
			if !strings.Contains(joined, "sglang-testing") {
				t.Fatalf("%s must normalize the tag to sglang-testing: %q", cmd, joined)
			}
		})
	}
}

func TestChatShareMarkdown(t *testing.T) {
	t.Parallel()
	deps, _, hooks := testDeps(t, nil)
	dir := t.TempDir()
	hooks.workDir = dir
	out := filepath.Join(dir, "conversation.md")

	p := slash.NewProcessor()
	res := p.Process(context.Background(), "/chat share "+out, deps)
	if res.Err != nil {
		t.Fatalf("unexpected error: %v", res.Err)
	}

	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read share file: %v", err)
	}
	if !strings.Contains(string(data), "# Conversation") {
		t.Fatalf("share file missing header:\n%s", data)
	}
}

type mappedSlashHost struct {
	tools.LocalHost
	backingDir string
}

func (h *mappedSlashHost) mapPath(p string) (string, error) {
	clean := stdpath.Clean(p)
	if !strings.HasPrefix(clean, "/remote/") {
		return "", fmt.Errorf("%w: %s", fs.ErrPermission, p)
	}
	rel := strings.TrimPrefix(clean, "/remote/")
	return filepath.Join(h.backingDir, filepath.FromSlash(rel)), nil
}

func (h *mappedSlashHost) Stat(p string) (fs.FileInfo, error) {
	real, err := h.mapPath(p)
	if err != nil {
		return nil, err
	}
	return os.Stat(real)
}

func (h *mappedSlashHost) WriteFile(p string, data []byte, perm fs.FileMode) error {
	real, err := h.mapPath(p)
	if err != nil {
		return err
	}
	return os.WriteFile(real, data, perm)
}

func TestChatShareRemoteWorkspaceHostAndCollisionGuard(t *testing.T) {
	t.Parallel()
	deps, _, hooks := testDeps(t, nil)
	backing := t.TempDir()
	remoteRoot := "/remote/home/rob/src/benchmarks"
	if err := os.MkdirAll(filepath.Join(backing, "home", "rob", "src", "benchmarks"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	fakeHost := &mappedSlashHost{backingDir: backing}
	hooks.workDir = remoteRoot
	hooks.host = fakeHost

	p := slash.NewProcessor()
	res := p.Process(context.Background(), "/chat share export.md", deps)
	if res.Err != nil {
		t.Fatalf("unexpected error on remote /chat share: %v", res.Err)
	}
	realOut := filepath.Join(backing, "home", "rob", "src", "benchmarks", "export.md")
	data, err := os.ReadFile(realOut)
	if err != nil {
		t.Fatalf("expected remote share file at %s: %v", realOut, err)
	}
	if !strings.Contains(string(data), "# Conversation") {
		t.Fatalf("share file missing header:\n%s", data)
	}

	// Duplicate explicit filename must refuse to overwrite existing file.
	dup := p.Process(context.Background(), "/chat share export.md", deps)
	if dup.Err == nil || !strings.Contains(dup.Err.Error(), "already exists") {
		t.Fatalf("expected collision error on duplicate /chat share, got %v", dup.Err)
	}

	// Traversal outside remote workspace must be rejected.
	esc := p.Process(context.Background(), "/chat share ../outside.md", deps)
	if esc.Err == nil || !strings.Contains(esc.Err.Error(), "outside the workspace") {
		t.Fatalf("expected confinement error on ../outside.md, got %v", esc.Err)
	}
}

func TestChatRename(t *testing.T) {
	t.Parallel()
	deps, _, hooks := testDeps(t, nil)
	p := slash.NewProcessor()

	res := p.Process(context.Background(), "/chat rename Fix LSP pool race", deps)
	if res.Err != nil {
		t.Fatalf("unexpected error: %v", res.Err)
	}
	if hooks.renamedTitle != "Fix LSP pool race" {
		t.Fatalf("renamed title = %q, want %q", hooks.renamedTitle, "Fix LSP pool race")
	}
}

func TestChatRenameSanitizes(t *testing.T) {
	t.Parallel()
	deps, _, hooks := testDeps(t, nil)
	p := slash.NewProcessor()

	// Newlines, carriage returns and control chars are stripped; title survives.
	raw := "fix the\nLSP pool\r\nrace\tnow\x01"
	res := p.Process(context.Background(), "/chat rename "+raw, deps)
	if res.Err != nil {
		t.Fatalf("unexpected error: %v", res.Err)
	}
	got := hooks.renamedTitle
	if strings.ContainsAny(got, "\n\r\x01") {
		t.Fatalf("control characters survived sanitize: %q", got)
	}
	if !strings.Contains(got, "LSP pool") {
		t.Fatalf("content lost during sanitize: %q", got)
	}
}

func TestChatRenameEmptyRejected(t *testing.T) {
	t.Parallel()
	deps, _, _ := testDeps(t, nil)
	p := slash.NewProcessor()

	res := p.Process(context.Background(), "/chat rename   ", deps)
	if res.Err == nil {
		t.Fatal("expected error for empty title")
	}
	if !strings.Contains(res.Err.Error(), "cannot be empty") {
		t.Fatalf("unexpected error: %v", res.Err)
	}
}

func TestChatRenameTruncatesLongTitle(t *testing.T) {
	t.Parallel()
	deps, _, hooks := testDeps(t, nil)
	p := slash.NewProcessor()

	long := strings.Repeat("word ", 40) // 200 runes
	res := p.Process(context.Background(), "/chat rename "+long, deps)
	if res.Err != nil {
		t.Fatalf("unexpected error: %v", res.Err)
	}
	if n := len([]rune(hooks.renamedTitle)); n > 80 {
		t.Fatalf("title not capped at 80 runes: %d", n)
	}
}

func TestChatFork(t *testing.T) {
	t.Parallel()
	deps, _, _ := testDeps(t, nil)
	p := slash.NewProcessor()

	res := p.Process(context.Background(), "/chat fork", deps)
	if res.Err != nil {
		t.Fatalf("unexpected error: %v", res.Err)
	}
	joined := strings.Join(res.Messages, "\n")
	if !strings.Contains(joined, "forked-session-id") {
		t.Fatalf("fork output missing new session id: %q", joined)
	}
}
