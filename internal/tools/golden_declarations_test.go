package tools

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/modes"
)

var updateGolden = flag.Bool("update-golden", false, "rewrite golden tool declaration snapshots")

// osOverrideHost pins HostInfo.OS so both POSIX and Windows tool declaration
// surfaces are verified identically on every CI operating system.
type osOverrideHost struct {
	LocalHost
	os string
}

func (h osOverrideHost) Info(ctx context.Context) (HostInfo, error) {
	info, err := h.LocalHost.Info(ctx)
	if err != nil {
		return HostInfo{}, err
	}
	info.OS = h.os
	return info, nil
}

func TestGoldenBuiltinToolDeclarations(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		targetOS string
		mode     modes.Mode
	}{
		{name: "builtin_declarations_posix_agent", targetOS: "linux", mode: modes.ModeAgent},
		{name: "builtin_declarations_posix_plan", targetOS: "linux", mode: modes.ModePlan},
		{name: "builtin_declarations_windows_agent", targetOS: "windows", mode: modes.ModeAgent},
		{name: "builtin_declarations_windows_plan", targetOS: "windows", mode: modes.ModePlan},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ws, err := NewWorkspace(t.TempDir(), osOverrideHost{os: tc.targetOS})
			if err != nil {
				t.Fatalf("NewWorkspace: %v", err)
			}
			reg := NewBuiltinRegistry(
				ws,
				WithEdit(true),
				WithSymbols(true, false),
				WithWebTools(true, true, nil, true, 0),
			)
			decls := reg.ListDeclarationsForMode(tc.mode)
			raw, err := json.MarshalIndent(decls, "", "  ")
			if err != nil {
				t.Fatalf("json.MarshalIndent: %v", err)
			}
			got := string(raw) + "\n"
			assertGoldenToolFile(t, filepath.Join("testdata", tc.name+".golden"), got)
		})
	}
}

func assertGoldenToolFile(t *testing.T, path, got string) {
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
		t.Fatalf("read golden %s: %v\nRun: go test ./internal/tools -run TestGolden -update-golden", path, err)
	}
	want := strings.ReplaceAll(string(wantBytes), "\r\n", "\n")
	if got == want {
		return
	}
	wantLines := strings.Split(want, "\n")
	gotLines := strings.Split(got, "\n")
	diff := fmt.Sprintf("line count mismatch: want %d, got %d", len(wantLines), len(gotLines))
	for i := range min(len(wantLines), len(gotLines)) {
		if wantLines[i] != gotLines[i] {
			diff = fmt.Sprintf("first difference at line %d:\n  want: %s\n   got: %s", i+1, wantLines[i], gotLines[i])
			break
		}
	}
	t.Fatalf(
		"tool declaration surface drift detected in %s\n%s\nIf this tool schema/description change is intentional, bless it with:\n  go test ./internal/tools -run TestGolden -update-golden",
		path, diff,
	)
}
