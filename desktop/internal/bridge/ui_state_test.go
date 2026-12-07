package bridge

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestUIStateRoundTripAndNormalization(t *testing.T) {
	home := t.TempDir()
	t.Setenv(sagittariusHomeEnv, home)

	svc := New(LaunchFlags{}, "test")

	// Missing file returns an empty state, not an error.
	got := svc.loadUIState()
	if len(got.CollapsedProjects) != 0 {
		t.Fatalf("initial CollapsedProjects = %v, want empty", got.CollapsedProjects)
	}

	input := DesktopUIState{
		CollapsedProjects:    []string{"/z/proj", "  ", "/a/proj", "/z/proj"},
		CollapsedHosts:       []string{"5090s", "local", " ", "5090s"},
		ShowArchivedProjects: []string{"/b/proj", " ", "/a/proj", "/b/proj"},
	}
	if err := svc.SaveUIState(input); err != nil {
		t.Fatalf("SaveUIState: %v", err)
	}

	want := []string{"/a/proj", "/z/proj"}
	reloaded := svc.loadUIState()
	if !slices.Equal(reloaded.CollapsedProjects, want) {
		t.Fatalf("reloaded CollapsedProjects = %v, want %v", reloaded.CollapsedProjects, want)
	}
	if wantHosts := []string{"5090s", "local"}; !slices.Equal(reloaded.CollapsedHosts, wantHosts) {
		t.Fatalf("reloaded CollapsedHosts = %v, want %v", reloaded.CollapsedHosts, wantHosts)
	}
	if wantArch := []string{"/a/proj", "/b/proj"}; !slices.Equal(reloaded.ShowArchivedProjects, wantArch) {
		t.Fatalf("reloaded ShowArchivedProjects = %v, want %v", reloaded.ShowArchivedProjects, wantArch)
	}

	info, err := os.Stat(filepath.Join(home, desktopUIStateFile))
	if err != nil {
		t.Fatalf("stat state file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != uiStateFilePerm {
		t.Fatalf("file perm = %o, want %o", perm, uiStateFilePerm)
	}
	// Legacy files without "panel" keep Panel == nil so the frontend defaults to Collapsed: true.
	if reloaded.Panel != nil {
		t.Fatalf("expected nil Panel when omitted, got %+v", reloaded.Panel)
	}
}

func TestUIStatePanelOrderAndLRUEviction(t *testing.T) {
	home := t.TempDir()
	t.Setenv(sagittariusHomeEnv, home)
	svc := New(LaunchFlags{}, "test")

	wsMap := make(map[string]WorkspacePanelState, maxPanelWorkspaces+5)
	for i := range maxPanelWorkspaces + 5 {
		key := fmt.Sprintf("/proj/%03d", i)
		wsMap[key] = WorkspacePanelState{
			OpenTabs:  []string{"file:z.go", "file:a.go", "file:z.go", " "},
			ActiveTab: " file:a.go ",
			Expanded:  []string{"src/z", "src/a", "src/z"},
			Recents:   []string{"README.md", "cmd/main.go", "README.md"},
			LastUsed:  int64(i + 1),
		}
	}

	if err := svc.SaveUIState(DesktopUIState{
		Panel: &PanelUIState{
			Collapsed:    false,
			CompactWidth: 260,
			EditorWidth:  640,
			TreeWidth:    240,
			TreeHidden:   true,
			Workspaces:   wsMap,
		},
	}); err != nil {
		t.Fatalf("SaveUIState: %v", err)
	}

	got := svc.loadUIState()
	if got.Panel == nil || got.Panel.Collapsed {
		t.Fatalf("Panel = %+v, want non-nil Collapsed=false", got.Panel)
	}
	if got.Panel.CompactWidth != 260 || got.Panel.EditorWidth != 640 || !got.Panel.TreeHidden {
		t.Fatalf("unexpected Panel dimensions: %+v", got.Panel)
	}
	if len(got.Panel.Workspaces) != maxPanelWorkspaces {
		t.Fatalf("len(Workspaces) = %d, want %d", len(got.Panel.Workspaces), maxPanelWorkspaces)
	}
	if _, evicted := got.Panel.Workspaces["/proj/000"]; evicted {
		t.Fatal("expected oldest workspace /proj/000 to be evicted by LRU")
	}
	newest, ok := got.Panel.Workspaces[fmt.Sprintf("/proj/%03d", maxPanelWorkspaces+4)]
	if !ok {
		t.Fatal("expected newest workspace to be retained")
	}
	// OpenTabs and Recents MUST preserve order rather than sorting alphabetically.
	if !slices.Equal(newest.OpenTabs, []string{"file:z.go", "file:a.go"}) {
		t.Fatalf("OpenTabs = %v, want [file:z.go file:a.go]", newest.OpenTabs)
	}
	if !slices.Equal(newest.Recents, []string{"README.md", "cmd/main.go"}) {
		t.Fatalf("Recents = %v, want [README.md cmd/main.go]", newest.Recents)
	}
	if !slices.Equal(newest.Expanded, []string{"src/a", "src/z"}) {
		t.Fatalf("Expanded = %v, want [src/a src/z]", newest.Expanded)
	}
}
