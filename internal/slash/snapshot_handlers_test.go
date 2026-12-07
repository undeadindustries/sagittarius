package slash_test

import (
	"context"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/slash"
)

func TestDiffEmpty(t *testing.T) {
	t.Parallel()
	deps, _, _ := testDeps(t, nil)
	p := slash.NewProcessor()
	res := p.Process(context.Background(), "/diff", deps)
	if res.Err != nil {
		t.Fatalf("unexpected error: %v", res.Err)
	}
	if !strings.Contains(strings.Join(res.Messages, "\n"), "No file changes") {
		t.Fatalf("expected empty-stack message, got %v", res.Messages)
	}
}

func TestUndoInvalidArg(t *testing.T) {
	t.Parallel()
	deps, _, _ := testDeps(t, nil)
	p := slash.NewProcessor()
	for _, cmd := range []string{"/undo abc", "/undo 0", "/undo 1 2", "/undo --force nope"} {
		res := p.Process(context.Background(), cmd, deps)
		if res.Err == nil {
			t.Fatalf("expected error for %q", cmd)
		}
	}
}

func TestUndoForceFlagParsing(t *testing.T) {
	t.Parallel()
	deps, _, hooks := testDeps(t, nil)
	var gotN int
	var gotForce bool
	hooks.undoFn = func(n int, force bool) ([]string, error) {
		gotN = n
		gotForce = force
		return []string{"a.go", "b.go"}, nil
	}
	p := slash.NewProcessor()

	for _, tc := range []struct {
		cmd       string
		wantN     int
		wantForce bool
	}{
		{"/undo", 1, false},
		{"/undo 3", 3, false},
		{"/undo --force", 1, true},
		{"/undo -f 2", 2, true},
		{"/undo 4 --force", 4, true},
	} {
		res := p.Process(context.Background(), tc.cmd, deps)
		if res.Err != nil {
			t.Fatalf("%s: unexpected err: %v", tc.cmd, res.Err)
		}
		if gotN != tc.wantN || gotForce != tc.wantForce {
			t.Fatalf("%s: got (n=%d, force=%v), want (%d, %v)", tc.cmd, gotN, gotForce, tc.wantN, tc.wantForce)
		}
		if len(res.ChangedPaths) != 2 || res.ChangedPaths[0] != "a.go" {
			t.Fatalf("%s: ChangedPaths = %v, want [a.go b.go]", tc.cmd, res.ChangedPaths)
		}
	}
}

func TestDiffUndoRegistered(t *testing.T) {
	t.Parallel()
	help := slash.NewProcessor().Registry().RenderHelp()
	for _, want := range []string{"/diff", "/undo"} {
		if !strings.Contains(help, want) {
			t.Errorf("help missing %q", want)
		}
	}
}
