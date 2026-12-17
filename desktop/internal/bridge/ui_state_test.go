package bridge

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"testing"

	"github.com/undeadindustries/sagittarius/pkg/client"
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
	if err := svc.SaveUIState(context.Background(), input); err != nil {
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
	if runtime.GOOS != "windows" {
		if perm := dirInfo.Mode().Perm(); perm != uiStateDirPerm {
			t.Fatalf("dir perm = %o, want %o", perm, uiStateDirPerm)
		}
	}

	info, err := os.Stat(filepath.Join(stateDir, desktopUIStateFile))
	if err != nil {
		t.Fatalf("stat state file: %v", err)
	}
	if runtime.GOOS != "windows" {
		if perm := info.Mode().Perm(); perm != uiStateFilePerm {
			t.Fatalf("file perm = %o, want %o", perm, uiStateFilePerm)
		}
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

	if err := svc.SaveUIState(context.Background(), DesktopUIState{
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
	if runtime.GOOS != "windows" {
		if perm := dirInfo.Mode().Perm(); perm != uiStateDirPerm {
			t.Fatalf("migrated dir perm = %o, want %o", perm, uiStateDirPerm)
		}
	}
	fileInfo, err := os.Stat(newPath)
	if err != nil {
		t.Fatalf("stat migrated file: %v", err)
	}
	if runtime.GOOS != "windows" {
		if perm := fileInfo.Mode().Perm(); perm != uiStateFilePerm {
			t.Fatalf("migrated file perm = %o, want %o", perm, uiStateFilePerm)
		}
	}

	// Legacy file must remain intact on disk.
	if _, err := os.Stat(legacyPath); err != nil {
		t.Fatalf("legacy file should be left in place: %v", err)
	}

	// Subsequent loads must read the new path rather than re-migrating legacy.
	if err := svc.SaveUIState(context.Background(), DesktopUIState{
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

		if err := svc.SaveUIState(context.Background(), DesktopUIState{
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

		groups := make([]WorkspaceGroupState, 0, maxWorkspaceGroups+2)
		groups = append(groups,
			WorkspaceGroupState{ID: " g1 ", OpenTabs: manyTabs, ActiveTab: " file:f01.go "},
			WorkspaceGroupState{ID: "g2", OpenTabs: []string{"file:z.go", "file:a.go", "file:z.go"}, ActiveTab: "file:z.go"},
		)
		for i := 3; i <= maxWorkspaceGroups+2; i++ {
			tab := fmt.Sprintf("file:g%02d.go", i)
			groups = append(groups, WorkspaceGroupState{
				ID:        fmt.Sprintf("g%d", i),
				OpenTabs:  []string{tab},
				ActiveTab: tab,
			})
		}

		if err := svc.SaveUIState(context.Background(), DesktopUIState{
			Panel: &PanelUIState{
				Workspaces: map[string]WorkspacePanelState{
					"/proj/split": {
						Groups:       groups,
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
		if ws.Groups[0].ID != "g1" {
			t.Fatalf("Groups[0].ID = %q, want g1", ws.Groups[0].ID)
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
		if err := svc.SaveUIState(context.Background(), DesktopUIState{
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

func TestUIStateEditorLayoutPersistence(t *testing.T) {
	leaf := func(gid string) *EditorLayoutNode {
		return &EditorLayoutNode{Kind: layoutNodeKindLeaf, GroupID: gid}
	}
	split := func(id, dir string, ratio float64, a, b *EditorLayoutNode) *EditorLayoutNode {
		return &EditorLayoutNode{Kind: layoutNodeKindSplit, ID: id, Dir: dir, Ratio: ratio, A: a, B: b}
	}
	makeGroups := func(n int) []WorkspaceGroupState {
		out := make([]WorkspaceGroupState, 0, n)
		for i := 1; i <= n; i++ {
			id := fmt.Sprintf("g%d", i)
			tab := fmt.Sprintf("file:%s.go", id)
			out = append(out, WorkspaceGroupState{ID: id, OpenTabs: []string{tab}, ActiveTab: tab})
		}
		return out
	}

	t.Run("nested row and col N-group roundtrip", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv(sagittariusHomeEnv, home)
		svc := New(LaunchFlags{}, "test")

		inputLayout := split(" s-root ", " row ", 0.4,
			leaf(" g1 "),
			split(" s-right ", " col ", 0.65,
				leaf("g2"),
				leaf("g3"),
			),
		)
		wantLayout := split("s-root", "row", 0.4,
			leaf("g1"),
			split("s-right", "col", 0.65,
				leaf("g2"),
				leaf("g3"),
			),
		)

		if err := svc.SaveUIState(context.Background(), DesktopUIState{
			Panel: &PanelUIState{
				Workspaces: map[string]WorkspacePanelState{
					"/proj/grid": {
						Groups:       makeGroups(3),
						Layout:       inputLayout,
						FocusedGroup: 2,
						LastUsed:     100,
					},
				},
			},
		}); err != nil {
			t.Fatalf("SaveUIState: %v", err)
		}

		got := svc.loadUIState()
		ws := got.Panel.Workspaces["/proj/grid"]
		if len(ws.Groups) != 3 {
			t.Fatalf("len(Groups) = %d, want 3", len(ws.Groups))
		}
		if ws.FocusedGroup != 2 {
			t.Fatalf("FocusedGroup = %d, want 2", ws.FocusedGroup)
		}
		if !reflect.DeepEqual(ws.Layout, wantLayout) {
			t.Fatalf("Layout = %#v, want %#v", ws.Layout, wantLayout)
		}
	})

	t.Run("normalization edge cases", func(t *testing.T) {
		// Build a chain of `splits` nested splits (tree height = splits+1, with `splits+1` leaves).
		buildChain := func(splits int) *EditorLayoutNode {
			cur := leaf(fmt.Sprintf("g%d", splits+1))
			for i := splits; i >= 1; i-- {
				cur = split(fmt.Sprintf("s%d", i), "row", 0.5, leaf(fmt.Sprintf("g%d", i)), cur)
			}
			return cur
		}
		// Build a balanced 10-leaf tree (depth 4, exceeding maxWorkspaceGroups=9).
		tenLeafTree := split("r", "row", 0.5,
			split("l", "col", 0.5,
				split("ll", "row", 0.5, leaf("g1"), leaf("g2")),
				split("lr", "row", 0.5, leaf("g3"), split("lrr", "col", 0.5, leaf("g4"), leaf("g5"))),
			),
			split("ri", "col", 0.5,
				split("rl", "row", 0.5, leaf("g6"), leaf("g7")),
				split("rr", "row", 0.5, leaf("g8"), split("rrr", "col", 0.5, leaf("g9"), leaf("g10"))),
			),
		)

		cases := []struct {
			name       string
			groups     []WorkspaceGroupState
			layout     *EditorLayoutNode
			wantLayout *EditorLayoutNode
			wantLeaves int
		}{
			{
				name:       "backward compat when layout absent",
				groups:     []WorkspaceGroupState{{OpenTabs: []string{"file:a.go"}, ActiveTab: "file:a.go"}},
				layout:     nil,
				wantLayout: nil,
			},
			{
				name:       "invalid dir rejected at root",
				groups:     makeGroups(2),
				layout:     split("s1", "diagonal", 0.5, leaf("g1"), leaf("g2")),
				wantLayout: nil,
			},
			{
				name:   "invalid nested dir promotes valid sibling",
				groups: makeGroups(3),
				layout: split("s1", "row", 0.5,
					leaf("g1"),
					split("bad", "invalid", 0.5, leaf("g2"), leaf("g3")),
				),
				wantLayout: leaf("g1"),
			},
			{
				name:       "ratio unset defaults to 0.5",
				groups:     makeGroups(2),
				layout:     split("s1", "row", 0, leaf("g1"), leaf("g2")),
				wantLayout: split("s1", "row", defaultSplitRatio, leaf("g1"), leaf("g2")),
			},
			{
				name:       "ratio NaN defaults to 0.5",
				groups:     makeGroups(2),
				layout:     split("s1", "row", math.NaN(), leaf("g1"), leaf("g2")),
				wantLayout: split("s1", "row", defaultSplitRatio, leaf("g1"), leaf("g2")),
			},
			{
				name:       "ratio +Inf defaults to 0.5",
				groups:     makeGroups(2),
				layout:     split("s1", "col", math.Inf(1), leaf("g1"), leaf("g2")),
				wantLayout: split("s1", "col", defaultSplitRatio, leaf("g1"), leaf("g2")),
			},
			{
				name:       "ratio -Inf defaults to 0.5",
				groups:     makeGroups(2),
				layout:     split("s1", "col", math.Inf(-1), leaf("g1"), leaf("g2")),
				wantLayout: split("s1", "col", defaultSplitRatio, leaf("g1"), leaf("g2")),
			},
			{
				name:       "ratio below min clamps to 0.2",
				groups:     makeGroups(2),
				layout:     split("s1", "row", 0.05, leaf("g1"), leaf("g2")),
				wantLayout: split("s1", "row", minSplitRatio, leaf("g1"), leaf("g2")),
			},
			{
				name:       "ratio above max clamps to 0.8",
				groups:     makeGroups(2),
				layout:     split("s1", "row", 0.95, leaf("g1"), leaf("g2")),
				wantLayout: split("s1", "row", maxSplitRatio, leaf("g1"), leaf("g2")),
			},
			{
				name:   "duplicate leaf pruned and sibling promoted",
				groups: makeGroups(2),
				layout: split("s1", "row", 0.5,
					leaf("g1"),
					split("s2", "col", 0.5, leaf("g1"), leaf("g2")),
				),
				wantLayout: split("s1", "row", 0.5, leaf("g1"), leaf("g2")),
			},
			{
				name:   "orphan leaf not in Groups pruned and sibling promoted",
				groups: makeGroups(2),
				layout: split("s1", "row", 0.5,
					leaf("g1"),
					split("s2", "col", 0.5, leaf("orphan"), leaf("g2")),
				),
				wantLayout: split("s1", "row", 0.5, leaf("g1"), leaf("g2")),
			},
			{
				name:       "all leaves invalid returns nil",
				groups:     makeGroups(1),
				layout:     split("s1", "row", 0.5, leaf("orphan-a"), leaf(" ")),
				wantLayout: nil,
			},
			{
				name: "leaf groupId containing colon rejected and sibling promoted",
				groups: []WorkspaceGroupState{
					{ID: "g:1", OpenTabs: []string{"file:a.go"}, ActiveTab: "file:a.go"},
					{ID: "g2", OpenTabs: []string{"file:b.go"}, ActiveTab: "file:b.go"},
				},
				layout:     split("s1", "row", 0.5, leaf("g:1"), leaf("g2")),
				wantLayout: leaf("g2"),
			},
			{
				name:       "empty split id rejected at root",
				groups:     makeGroups(2),
				layout:     split("", "row", 0.5, leaf("g1"), leaf("g2")),
				wantLayout: nil,
			},
			{
				name:   "empty nested split id rejected and sibling promoted",
				groups: makeGroups(3),
				layout: split("s1", "row", 0.5,
					leaf("g1"),
					split("   ", "col", 0.5, leaf("g2"), leaf("g3")),
				),
				wantLayout: leaf("g1"),
			},
			{
				name:   "duplicate split id rejected and sibling promoted",
				groups: makeGroups(3),
				layout: split("s1", "row", 0.5,
					leaf("g1"),
					split("s1", "col", 0.5, leaf("g2"), leaf("g3")),
				),
				wantLayout: leaf("g1"),
			},
			{
				name:   "duplicate sibling split id rejected and first subtree promoted",
				groups: makeGroups(4),
				layout: split("s-root", "row", 0.5,
					split("s-dup", "col", 0.5, leaf("g1"), leaf("g2")),
					split("s-dup", "col", 0.5, leaf("g3"), leaf("g4")),
				),
				wantLayout: split("s-dup", "col", 0.5, leaf("g1"), leaf("g2")),
			},
			{
				name:       "exact max depth 8 preserved (8 leaves)",
				groups:     makeGroups(8),
				layout:     buildChain(maxLayoutTreeDepth - 1),
				wantLeaves: 8,
			},
			{
				name:   "depth exceeding maxLayoutTreeDepth pruned",
				groups: makeGroups(9),
				// 8 nested splits push deepest leaves to depth 9 (> maxLayoutTreeDepth=8).
				layout:     buildChain(maxLayoutTreeDepth),
				wantLeaves: 7,
			},
			{
				name:       "more than 9 leaves capped to 9 even without Groups",
				groups:     nil,
				layout:     tenLeafTree,
				wantLeaves: maxWorkspaceGroups,
			},
			{
				name:       "more than 9 groups caps Groups and prunes 10th leaf",
				groups:     makeGroups(11),
				layout:     tenLeafTree,
				wantLeaves: maxWorkspaceGroups,
			},
		}

		var countLeaves func(n *EditorLayoutNode) int
		countLeaves = func(n *EditorLayoutNode) int {
			if n == nil {
				return 0
			}
			if n.Kind == layoutNodeKindLeaf {
				return 1
			}
			return countLeaves(n.A) + countLeaves(n.B)
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				norm := normalizePanelState(&PanelUIState{
					Workspaces: map[string]WorkspacePanelState{
						"/proj": {
							Groups: tc.groups,
							Layout: tc.layout,
						},
					},
				})
				ws := norm.Workspaces["/proj"]
				if tc.wantLeaves > 0 {
					if gotLeaves := countLeaves(ws.Layout); gotLeaves != tc.wantLeaves {
						t.Fatalf("leaf count = %d, want %d (layout=%#v)", gotLeaves, tc.wantLeaves, ws.Layout)
					}
					return
				}
				if !reflect.DeepEqual(ws.Layout, tc.wantLayout) {
					t.Fatalf("Layout = %#v, want %#v", ws.Layout, tc.wantLayout)
				}
			})
		}

		// SaveUIState with NaN layout ratio must succeed because normalizeUIState runs before JSON encoding.
		home := t.TempDir()
		t.Setenv(sagittariusHomeEnv, home)
		svc := New(LaunchFlags{}, "test")
		if err := svc.SaveUIState(context.Background(), DesktopUIState{
			Panel: &PanelUIState{
				Workspaces: map[string]WorkspacePanelState{
					"/proj/nan-layout": {
						Groups: makeGroups(2),
						Layout: split("s1", "row", math.NaN(), leaf("g1"), leaf("g2")),
					},
				},
			},
		}); err != nil {
			t.Fatalf("SaveUIState with NaN layout ratio: %v", err)
		}
		got := svc.loadUIState().Panel.Workspaces["/proj/nan-layout"].Layout
		if got == nil || got.Ratio != defaultSplitRatio {
			t.Fatalf("reloaded NaN layout = %#v, want Ratio=%v", got, defaultSplitRatio)
		}
	})
}

func TestUIStateFollowsHomePointerRedirect(t *testing.T) {
	home := t.TempDir()
	redirected := filepath.Join(t.TempDir(), "custom-agent")
	t.Setenv(sagittariusHomeEnv, home)
	t.Setenv(client.GlobalDirEnvOverride, "")

	canonical := filepath.Join(home, sagittariusDirName)
	if err := os.MkdirAll(canonical, uiStateDirPerm); err != nil {
		t.Fatalf("mkdir canonical dir: %v", err)
	}
	ptrPath := filepath.Join(canonical, client.HomePointerFileName)
	ptrBody := fmt.Sprintf(`{"version":1,"globalDir":%q}`, redirected)
	if err := os.WriteFile(ptrPath, []byte(ptrBody), uiStateFilePerm); err != nil {
		t.Fatalf("write home pointer: %v", err)
	}

	svc := New(LaunchFlags{}, "test")
	wantProjects := []string{"/proj/alpha", "/proj/beta"}
	if err := svc.SaveUIState(context.Background(), DesktopUIState{
		CollapsedProjects: wantProjects,
	}); err != nil {
		t.Fatalf("SaveUIState: %v", err)
	}

	redirectedPath := filepath.Join(redirected, desktopUIStateFile)
	if _, err := os.Stat(redirectedPath); err != nil {
		t.Fatalf("expected desktop-ui.json in redirected dir %q: %v", redirectedPath, err)
	}
	canonicalStatePath := filepath.Join(canonical, desktopUIStateFile)
	if _, err := os.Stat(canonicalStatePath); !os.IsNotExist(err) {
		t.Fatalf("expected no desktop-ui.json in canonical dir %q, got err=%v", canonicalStatePath, err)
	}

	reloaded := svc.loadUIState()
	if !slices.Equal(reloaded.CollapsedProjects, wantProjects) {
		t.Fatalf("reloaded CollapsedProjects = %v, want %v", reloaded.CollapsedProjects, wantProjects)
	}
}
