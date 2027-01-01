package tools

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/modes"
)

func TestWorkspaceResolvePlanPath(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	activePlansDir := filepath.Join(root, SagittariusDirName, PlansSubdirName)
	if err := os.MkdirAll(activePlansDir, 0o755); err != nil {
		t.Fatal(err)
	}
	legacyPlansDir := filepath.Join(root, PlansDirRelative)
	if err := os.MkdirAll(legacyPlansDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "secret.md")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	planFile := filepath.Join(activePlansDir, "alpha.md")
	if err := os.WriteFile(planFile, []byte("# Alpha"), 0o644); err != nil {
		t.Fatal(err)
	}
	legacyFile := filepath.Join(legacyPlansDir, "legacy.md")
	if err := os.WriteFile(legacyFile, []byte("# Legacy"), 0o644); err != nil {
		t.Fatal(err)
	}

	ws, err := NewWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		in      string
		wantRel string
		wantErr bool
	}{
		{name: "active workspace fallback relative", in: ".sagittarius/plans/alpha.md", wantRel: ".sagittarius/plans/alpha.md"},
		{name: "legacy workspace relative", in: "docs/plans/legacy.md", wantRel: "docs/plans/legacy.md"},
		{name: "bare filename resolves to active plans", in: "alpha.md", wantRel: ".sagittarius/plans/alpha.md"},
		{name: "absolute inside active plans", in: planFile, wantRel: ".sagittarius/plans/alpha.md"},
		{name: "new file under active plans", in: ".sagittarius/plans/sub/new.md", wantRel: ".sagittarius/plans/sub/new.md"},
		{name: "plans dir itself rejected", in: ".sagittarius/plans", wantErr: true},
		{name: "legacy plans dir itself rejected", in: "docs/plans", wantErr: true},
		{name: "project_root marker rejected", in: ".sagittarius/plans/.project_root", wantErr: true},
		{name: "empty rejected", in: "  ", wantErr: true},
		{name: "traversal rejected", in: "../outside.md", wantErr: true},
		{name: "traversal from plans rejected", in: ".sagittarius/plans/../../etc/passwd", wantErr: true},
		{name: "other repo dir rejected", in: "src/main.go", wantErr: true},
		{name: "absolute outside rejected", in: outsideFile, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, rel, resolveErr := ws.ResolvePlanPath(tc.in)
			if tc.wantErr {
				if resolveErr == nil {
					t.Fatalf("ResolvePlanPath(%q) succeeded with rel=%q, want error", tc.in, rel)
				}
				return
			}
			if resolveErr != nil {
				t.Fatalf("ResolvePlanPath(%q): %v", tc.in, resolveErr)
			}
			if rel != tc.wantRel {
				t.Errorf("rel = %q, want %q", rel, tc.wantRel)
			}
		})
	}

	if runtime.GOOS != "windows" {
		t.Run("symlink escape rejected", func(t *testing.T) {
			link := filepath.Join(activePlansDir, "escape.md")
			if err := os.Symlink(outsideFile, link); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
			if _, rel, err := ws.ResolvePlanPath(".sagittarius/plans/escape.md"); err == nil {
				t.Fatalf("expected symlink escape error, got rel=%q", rel)
			}
			if _, rel, err := ws.ResolvePlanPath("escape.md"); err == nil {
				t.Fatalf("expected bare symlink escape error, got rel=%q", rel)
			}
			legacyLink := filepath.Join(legacyPlansDir, "escape.md")
			if err := os.Symlink(outsideFile, legacyLink); err == nil {
				if _, rel, err := ws.ResolvePlanPath("docs/plans/escape.md"); err == nil {
					t.Fatalf("expected legacy symlink escape error, got rel=%q", rel)
				}
			}
		})
	}
}

func TestInteractionModePresentPlanGate(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	ws, err := NewWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}

	if !ToolVisibleInMode(modes.ModePlan, PresentPlanToolName) {
		t.Error("present_plan should be visible in plan mode")
	}
	for _, m := range []modes.Mode{modes.ModeAgent, modes.ModeAsk, modes.ModeDebug} {
		if ToolVisibleInMode(m, PresentPlanToolName) {
			t.Errorf("present_plan should NOT be visible in %s mode", m)
		}
		allowed, reason := InteractionModeAllow(m, PresentPlanToolName, map[string]any{
			PresentPlanParamPath: "docs/plans/a.md",
		}, ws)
		if allowed || reason == "" {
			t.Errorf("%s mode should deny present_plan, got allowed=%v reason=%q", m, allowed, reason)
		}
	}

	if allowed, reason := InteractionModeAllow(modes.ModePlan, PresentPlanToolName, map[string]any{
		PresentPlanParamPath: "docs/plans/a.md",
	}, ws); !allowed {
		t.Errorf("plan mode should allow present_plan inside docs/plans, got reason=%q", reason)
	}

	if allowed, _ := InteractionModeAllow(modes.ModePlan, PresentPlanToolName, map[string]any{
		PresentPlanParamPath: "src/main.go",
	}, ws); allowed {
		t.Error("plan mode should reject present_plan targeting outside docs/plans")
	}

	// Ensure write_file cannot write to workspace root using a bare filename.
	if allowed, _ := InteractionModeAllow(modes.ModePlan, WriteFileToolName, map[string]any{
		ParamFilePath:         "main.go",
		WriteFileParamContent: "bad",
	}, ws); allowed {
		t.Error("plan mode must reject bare root-level filename in write_file")
	}
}

type rangeSpyHost struct {
	LocalHost
	readFileCalls  int
	rangeCalls     int
	lastRangeLimit int
}

func (s *rangeSpyHost) ReadFile(name string) ([]byte, error) {
	s.readFileCalls++
	return s.LocalHost.ReadFile(name)
}

func (s *rangeSpyHost) ReadFileRange(name string, offset int64, limit int) ([]byte, error) {
	s.rangeCalls++
	s.lastRangeLimit = limit
	return s.LocalHost.ReadFileRange(name, offset, limit)
}

func TestReadFileCappedUsesRangeReaderAndUTF8Boundary(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	p := filepath.Join(dir, "plan.md")
	// 3 ASCII bytes + 3-byte UTF-8 rune "✓" (0xE2 0x9C 0x93) + trailing text:
	// cutting at 5 bytes lands mid-rune and must back up to byte 3.
	raw := "abc✓defghij"
	if err := os.WriteFile(p, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}

	spy := &rangeSpyHost{}
	got, truncated, err := ReadFileCapped(spy, p, 5)
	if err != nil {
		t.Fatalf("ReadFileCapped: %v", err)
	}
	if !truncated {
		t.Fatal("expected truncated=true")
	}
	if got != "abc" {
		t.Errorf("got %q, want %q (clean UTF-8 boundary)", got, "abc")
	}
	if spy.readFileCalls != 0 {
		t.Errorf("ReadFile called %d times, want 0 when RangeReader is implemented", spy.readFileCalls)
	}
	if spy.rangeCalls != 1 || spy.lastRangeLimit != 6 {
		t.Errorf("rangeCalls=%d lastRangeLimit=%d, want 1 and 6 (maxBytes+1)", spy.rangeCalls, spy.lastRangeLimit)
	}

	full, trunc2, err := ReadFileCapped(spy, p, 64)
	if err != nil {
		t.Fatalf("ReadFileCapped full: %v", err)
	}
	if trunc2 || full != raw {
		t.Errorf("got (%q, %v), want (%q, false)", full, trunc2, raw)
	}
}
