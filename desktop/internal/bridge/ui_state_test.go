package bridge

import (
	"fmt"
	"math"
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

	stateDir := filepath.Join(home, sagittariusDirName)
	dirInfo, err := os.Stat(stateDir)
	if err != nil {
		t.Fatalf("stat state dir: %v", err)
	}
	if perm := dirInfo.Mode().Perm(); perm != uiStateDirPerm {
		t.Fatalf("dir perm = %o, want %o", perm, uiStateDirPerm)
	}

	info, err := os.Stat(filepath.Join(stateDir, desktopUIStateFile))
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

func TestUIStateLegacyMigration(t *testing.T) {
	home := t.TempDir()
	t.Setenv(sagittariusHomeEnv, home)

	legacyPath := filepath.Join(home, desktopUIStateFile)
	legacyJSON := `{"collapsedProjects":["/srv/proj-a"],"collapsedHosts":["host1"],"showArchivedProjects":[]}` + "\n"
	if err := os.WriteFile(legacyPath, []byte(legacyJSON), 0o600); err != nil {
		t.Fatalf("write legacy ui state: %v", err)
	}

	svc := New(LaunchFlags{}, "test")
	got := svc.loadUIState()
	if !slices.Equal(got.CollapsedProjects, []string{"/srv/proj-a"}) {
		t.Fatalf("migrated CollapsedProjects = %v, want [/srv/proj-a]", got.CollapsedProjects)
	}
	if !slices.Equal(got.CollapsedHosts, []string{"host1"}) {
		t.Fatalf("migrated CollapsedHosts = %v, want [host1]", got.CollapsedHosts)
	}

	// New file should now exist with 0700 dir and 0600 file permissions.
	newDir := filepath.Join(home, sagittariusDirName)
	newPath := filepath.Join(newDir, desktopUIStateFile)
	dirInfo, err := os.Stat(newDir)
	if err != nil {
		t.Fatalf("stat migrated dir: %v", err)
	}
	if perm := dirInfo.Mode().Perm(); perm != uiStateDirPerm {
		t.Fatalf("migrated dir perm = %o, want %o", perm, uiStateDirPerm)
	}
	fileInfo, err := os.Stat(newPath)
	if err != nil {
		t.Fatalf("stat migrated file: %v", err)
	}
	if perm := fileInfo.Mode().Perm(); perm != uiStateFilePerm {
		t.Fatalf("migrated file perm = %o, want %o", perm, uiStateFilePerm)
	}

	// Legacy file must remain intact on disk.
	if _, err := os.Stat(legacyPath); err != nil {
		t.Fatalf("legacy file should be left in place: %v", err)
	}

	// Subsequent loads must read the new path rather than re-migrating legacy.
	if err := svc.SaveUIState(DesktopUIState{
		CollapsedProjects: []string{"/srv/proj-b"},
	}); err != nil {
		t.Fatalf("SaveUIState after migration: %v", err)
	}
	reloaded := svc.loadUIState()
	if !slices.Equal(reloaded.CollapsedProjects, []string{"/srv/proj-b"}) {
		t.Fatalf("reloaded CollapsedProjects = %v, want [/srv/proj-b]", reloaded.CollapsedProjects)
	}
}

func TestUIStateSplitEditorPersistence(t *testing.T) {
	t.Run("backward compat when groups omitted", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv(sagittariusHomeEnv, home)
		svc := New(LaunchFlags{}, "test")

		if err := svc.SaveUIState(DesktopUIState{
			Panel: &PanelUIState{
				Workspaces: map[string]WorkspacePanelState{
					"/proj/legacy": {
						OpenTabs:  []string{"file:a.go", "file:b.go"},
						ActiveTab: " file:b.go ",
						LastUsed:  10,
					},
				},
			},
		}); err != nil {
			t.Fatalf("SaveUIState: %v", err)
		}

		got := svc.loadUIState()
		ws := got.Panel.Workspaces["/proj/legacy"]
		if !slices.Equal(ws.OpenTabs, []string{"file:a.go", "file:b.go"}) {
			t.Fatalf("OpenTabs = %v, want [file:a.go file:b.go]", ws.OpenTabs)
		}
		if ws.ActiveTab != "file:b.go" {
			t.Fatalf("ActiveTab = %q, want file:b.go", ws.ActiveTab)
		}
		if ws.Groups != nil {
			t.Fatalf("Groups = %+v, want nil", ws.Groups)
		}
		if ws.SplitRatio != 0 || ws.FocusedGroup != 0 {
			t.Fatalf("SplitRatio=%v FocusedGroup=%d, want 0/0", ws.SplitRatio, ws.FocusedGroup)
		}
	})

	t.Run("group cap and per-group tab cap", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv(sagittariusHomeEnv, home)
		svc := New(LaunchFlags{}, "test")

		manyTabs := make([]string, 0, maxWorkspaceOpenTabs+5)
		for i := range maxWorkspaceOpenTabs + 5 {
			manyTabs = append(manyTabs, fmt.Sprintf("file:f%02d.go", i))
		}
		manyTabs = append([]string{"file:f00.go", "  "}, manyTabs...)

		if err := svc.SaveUIState(DesktopUIState{
			Panel: &PanelUIState{
				Workspaces: map[string]WorkspacePanelState{
					"/proj/split": {
						Groups: []WorkspaceGroupState{
							{OpenTabs: manyTabs, ActiveTab: " file:f01.go "},
							{OpenTabs: []string{"file:z.go", "file:a.go", "file:z.go"}, ActiveTab: "file:z.go"},
							{OpenTabs: []string{"file:dropped.go"}, ActiveTab: "file:dropped.go"},
						},
						SplitRatio:   0.6,
						FocusedGroup: 1,
						LastUsed:     20,
					},
				},
			},
		}); err != nil {
			t.Fatalf("SaveUIState: %v", err)
		}

		got := svc.loadUIState()
		ws := got.Panel.Workspaces["/proj/split"]
		if len(ws.Groups) != maxWorkspaceGroups {
			t.Fatalf("len(Groups) = %d, want %d", len(ws.Groups), maxWorkspaceGroups)
		}
		if len(ws.Groups[0].OpenTabs) != maxWorkspaceOpenTabs {
			t.Fatalf("len(Groups[0].OpenTabs) = %d, want %d", len(ws.Groups[0].OpenTabs), maxWorkspaceOpenTabs)
		}
		if ws.Groups[0].ActiveTab != "file:f01.go" {
			t.Fatalf("Groups[0].ActiveTab = %q, want file:f01.go", ws.Groups[0].ActiveTab)
		}
		if !slices.Equal(ws.Groups[1].OpenTabs, []string{"file:z.go", "file:a.go"}) {
			t.Fatalf("Groups[1].OpenTabs = %v, want [file:z.go file:a.go]", ws.Groups[1].OpenTabs)
		}
		if ws.SplitRatio != 0.6 {
			t.Fatalf("SplitRatio = %v, want 0.6", ws.SplitRatio)
		}
		if ws.FocusedGroup != 1 {
			t.Fatalf("FocusedGroup = %d, want 1", ws.FocusedGroup)
		}
	})

	t.Run("splitRatio and focusedGroup clamping", func(t *testing.T) {
		cases := []struct {
			name        string
			ratio       float64
			wantRatio   float64
			groups      []WorkspaceGroupState
			focused     int
			wantFocused int
		}{
			{name: "unset ratio stays 0", ratio: 0, wantRatio: 0, groups: nil, focused: 1, wantFocused: 0},
			{name: "too small clamps to min", ratio: 0.05, wantRatio: minSplitRatio, groups: []WorkspaceGroupState{{}, {}}, focused: 1, wantFocused: 1},
			{name: "too large clamps to max", ratio: 0.95, wantRatio: maxSplitRatio, groups: []WorkspaceGroupState{{}, {}}, focused: 2, wantFocused: 0},
			{name: "negative ratio clamps to min", ratio: -0.5, wantRatio: minSplitRatio, groups: []WorkspaceGroupState{{}}, focused: -1, wantFocused: 0},
			{name: "NaN resets to 0", ratio: math.NaN(), wantRatio: 0, groups: []WorkspaceGroupState{{}}, focused: 1, wantFocused: 0},
			{name: "+Inf resets to 0", ratio: math.Inf(1), wantRatio: 0, groups: []WorkspaceGroupState{{}, {}}, focused: 0, wantFocused: 0},
			{name: "-Inf resets to 0", ratio: math.Inf(-1), wantRatio: 0, groups: []WorkspaceGroupState{{}, {}}, focused: 1, wantFocused: 1},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				norm := normalizePanelState(&PanelUIState{
					Workspaces: map[string]WorkspacePanelState{
						"/proj": {
							Groups:       tc.groups,
							SplitRatio:   tc.ratio,
							FocusedGroup: tc.focused,
						},
					},
				})
				ws := norm.Workspaces["/proj"]
				if ws.SplitRatio != tc.wantRatio {
					t.Errorf("SplitRatio = %v, want %v", ws.SplitRatio, tc.wantRatio)
				}
				if ws.FocusedGroup != tc.wantFocused {
					t.Errorf("FocusedGroup = %d, want %d", ws.FocusedGroup, tc.wantFocused)
				}
			})
		}

		// SaveUIState with NaN must succeed because normalizeUIState runs before JSON encoding.
		home := t.TempDir()
		t.Setenv(sagittariusHomeEnv, home)
		svc := New(LaunchFlags{}, "test")
		if err := svc.SaveUIState(DesktopUIState{
			Panel: &PanelUIState{
				Workspaces: map[string]WorkspacePanelState{
					"/proj/nan": {SplitRatio: math.NaN()},
				},
			},
		}); err != nil {
			t.Fatalf("SaveUIState with NaN SplitRatio: %v", err)
		}
		if got := svc.loadUIState().Panel.Workspaces["/proj/nan"].SplitRatio; got != 0 {
			t.Fatalf("reloaded NaN SplitRatio = %v, want 0", got)
		}
	})
}
