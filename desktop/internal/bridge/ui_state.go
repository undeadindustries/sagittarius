package bridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"

	"github.com/undeadindustries/sagittarius/pkg/client"
)

const (
	sagittariusHomeEnv = "SAGITTARIUS_HOME"
	sagittariusDirName = ".sagittarius"
	desktopUIStateFile = "desktop-ui.json"
	uiStateDirPerm     = 0o700
	uiStateFilePerm    = 0o600

	maxPanelWorkspaces    = 50
	maxWorkspaceOpenTabs  = 20
	maxWorkspaceRecents   = 20
	maxWorkspaceExpanded  = 500
	maxWorkspaceGroups    = 9
	maxLayoutTreeDepth    = 8
	minSplitRatio         = 0.2
	maxSplitRatio         = 0.8
	defaultSplitRatio     = 0.5
	minPersistedPaneWidth = 160
	maxPersistedPaneWidth = 4096

	layoutNodeKindLeaf  = "leaf"
	layoutNodeKindSplit = "split"
	layoutSplitDirRow   = "row"
	layoutSplitDirCol   = "col"
)

// WorkspaceGroupState persists one editor group's open tabs and active tab.
type WorkspaceGroupState struct {
	ID        string   `json:"id,omitempty"`
	OpenTabs  []string `json:"openTabs,omitempty"`
	ActiveTab string   `json:"activeTab,omitempty"`
}

// EditorLayoutNode is a recursive binary split tree describing how editor
// groups are arranged in the desktop right panel.
type EditorLayoutNode struct {
	Kind    string            `json:"kind"`              // "leaf" | "split"
	GroupID string            `json:"groupId,omitempty"` // for kind == "leaf"
	ID      string            `json:"id,omitempty"`      // for kind == "split"
	Dir     string            `json:"dir,omitempty"`     // "row" (left|right) | "col" (top/bottom)
	Ratio   float64           `json:"ratio,omitempty"`   // clamped [0.2, 0.8]
	A       *EditorLayoutNode `json:"a,omitempty"`
	B       *EditorLayoutNode `json:"b,omitempty"`
}

// WorkspacePanelState persists per-workspace right-panel state. OpenTabs and
// Recents preserve insertion/MRU order rather than sorting alphabetically.
type WorkspacePanelState struct {
	OpenTabs     []string              `json:"openTabs,omitempty"`
	ActiveTab    string                `json:"activeTab,omitempty"`
	Expanded     []string              `json:"expanded,omitempty"`
	Recents      []string              `json:"recents,omitempty"`
	LastUsed     int64                 `json:"lastUsed,omitempty"`
	Groups       []WorkspaceGroupState `json:"groups,omitempty"`
	Layout       *EditorLayoutNode     `json:"layout,omitempty"`
	SplitRatio   float64               `json:"splitRatio,omitempty"`
	FocusedGroup int                   `json:"focusedGroup,omitempty"`
}

// PanelUIState persists right-panel geometry and per-workspace explorer state.
// A nil *PanelUIState in DesktopUIState means the user has never customized the
// panel (defaulting to Collapsed: true in the frontend).
type PanelUIState struct {
	Collapsed    bool                           `json:"collapsed"`
	CompactWidth int                            `json:"compactWidth,omitempty"`
	EditorWidth  int                            `json:"editorWidth,omitempty"`
	TreeWidth    int                            `json:"treeWidth,omitempty"`
	TreeHidden   bool                           `json:"treeHidden,omitempty"`
	Workspaces   map[string]WorkspacePanelState `json:"workspaces,omitempty"`
}

// DesktopUIState persists desktop-only presentation preferences (such as which
// sidebar project groups are collapsed) across app restarts. Storing this in
// ~/.sagittarius/desktop-ui.json rather than WKWebView localStorage ensures
// state survives bundle rebuilds and relocations while respecting
// SAGITTARIUS_HOME in tests.
type DesktopUIState struct {
	CollapsedProjects []string `json:"collapsedProjects"`
	// CollapsedHosts lists sidebar server groups the user folded away. The
	// local machine uses the key "local"; SSH hosts use their profile ID.
	CollapsedHosts []string `json:"collapsedHosts"`
	// ShowArchivedProjects lists project workspace keys where the user toggled
	// "Show archived" on in the sidebar.
	ShowArchivedProjects []string `json:"showArchivedProjects"`
	// Panel holds collapsible right-panel geometry and per-workspace tabs/tree state.
	Panel *PanelUIState `json:"panel,omitempty"`
	// StickyPromptHidden remembers whether the user minimized the sticky active
	// prompt bar at the top of the conversation area.
	StickyPromptHidden bool `json:"stickyPromptHidden,omitempty"`
}

// desktopStateDir returns the active global Sagittarius directory (honoring
// SAGITTARIUS_DIR, ~/.sagittarius/home.json, and SAGITTARIUS_HOME) so
// desktop-ui.json, composer-drafts/, and desktop-backups/ follow global
// directory overrides alongside daemon and CLI state.
func desktopStateDir() (string, error) {
	dir, err := client.ResolveGlobalHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve desktop state dir: %w", err)
	}
	return dir, nil
}

func desktopUIStatePath() (string, error) {
	dir, err := desktopStateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, desktopUIStateFile), nil
}

// loadDesktopUIState loads desktop-ui.json from desktopStateDir(). If it does
// not yet exist and SAGITTARIUS_HOME is set with a legacy
// $SAGITTARIUS_HOME/desktop-ui.json file, it migrates the legacy state to the
// new path (leaving the legacy file intact on disk).
func loadDesktopUIState() (DesktopUIState, error) {
	newPath, err := desktopUIStatePath()
	if err != nil {
		return DesktopUIState{}, err
	}
	st, err := loadUIStateFromPathStrict(newPath)
	if err == nil {
		return st, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return DesktopUIState{}, err
	}

	if env := strings.TrimSpace(os.Getenv(sagittariusHomeEnv)); env != "" {
		legacyPath := filepath.Join(env, desktopUIStateFile)
		if legacySt, lErr := loadUIStateFromPathStrict(legacyPath); lErr == nil {
			if sErr := saveUIStateToPath(newPath, legacySt); sErr != nil {
				slog.Warn("desktop: migrate legacy ui state failed", "from", legacyPath, "to", newPath, "error", sErr)
			}
			return legacySt, nil
		}
	}

	return emptyUIState(), nil
}

func emptyUIState() DesktopUIState {
	return DesktopUIState{
		CollapsedProjects:    []string{},
		CollapsedHosts:       []string{},
		ShowArchivedProjects: []string{},
	}
}

func normalizeUIState(in DesktopUIState) DesktopUIState {
	return DesktopUIState{
		CollapsedProjects:    normalizeKeyList(in.CollapsedProjects),
		CollapsedHosts:       normalizeKeyList(in.CollapsedHosts),
		ShowArchivedProjects: normalizeKeyList(in.ShowArchivedProjects),
		Panel:                normalizePanelState(in.Panel),
		StickyPromptHidden:   in.StickyPromptHidden,
	}
}

func normalizePanelState(in *PanelUIState) *PanelUIState {
	if in == nil {
		return nil
	}
	out := &PanelUIState{
		Collapsed:    in.Collapsed,
		CompactWidth: clampPersistedWidth(in.CompactWidth),
		EditorWidth:  clampPersistedWidth(in.EditorWidth),
		TreeWidth:    clampPersistedWidth(in.TreeWidth),
		TreeHidden:   in.TreeHidden,
	}
	if len(in.Workspaces) > 0 {
		type keyedWS struct {
			key string
			ws  WorkspacePanelState
		}
		items := make([]keyedWS, 0, len(in.Workspaces))
		for rawKey, ws := range in.Workspaces {
			k := strings.TrimSpace(rawKey)
			if k == "" {
				continue
			}
			normGroups := normalizeWorkspaceGroups(ws.Groups)
			validGroupIDs := collectValidGroupIDs(normGroups)
			normLayout := normalizeEditorLayout(ws.Layout, 1, make(map[string]struct{}), make(map[string]struct{}), validGroupIDs)
			normWS := WorkspacePanelState{
				OpenTabs:     normalizeOrderedList(ws.OpenTabs, maxWorkspaceOpenTabs),
				ActiveTab:    strings.TrimSpace(ws.ActiveTab),
				Expanded:     normalizeCappedSortedList(ws.Expanded, maxWorkspaceExpanded),
				Recents:      normalizeOrderedList(ws.Recents, maxWorkspaceRecents),
				LastUsed:     max(int64(0), ws.LastUsed),
				Groups:       normGroups,
				Layout:       normLayout,
				SplitRatio:   clampSplitRatio(ws.SplitRatio),
				FocusedGroup: clampFocusedGroup(ws.FocusedGroup, len(normGroups)),
			}
			items = append(items, keyedWS{key: k, ws: normWS})
		}
		// Sort by LastUsed descending (key tie-break) to keep the most recent
		// maxPanelWorkspaces entries bounded on disk.
		sort.Slice(items, func(i, j int) bool {
			if items[i].ws.LastUsed != items[j].ws.LastUsed {
				return items[i].ws.LastUsed > items[j].ws.LastUsed
			}
			return items[i].key < items[j].key
		})
		if len(items) > maxPanelWorkspaces {
			items = items[:maxPanelWorkspaces]
		}
		if len(items) > 0 {
			out.Workspaces = make(map[string]WorkspacePanelState, len(items))
			for _, it := range items {
				out.Workspaces[it.key] = it.ws
			}
		}
	}
	return out
}

func clampPersistedWidth(px int) int {
	if px <= 0 {
		return 0
	}
	if px < minPersistedPaneWidth {
		return minPersistedPaneWidth
	}
	if px > maxPersistedPaneWidth {
		return maxPersistedPaneWidth
	}
	return px
}

func normalizeWorkspaceGroups(in []WorkspaceGroupState) []WorkspaceGroupState {
	if len(in) == 0 {
		return nil
	}
	n := min(len(in), maxWorkspaceGroups)
	out := make([]WorkspaceGroupState, 0, n)
	for _, g := range in[:n] {
		out = append(out, WorkspaceGroupState{
			ID:        strings.TrimSpace(g.ID),
			OpenTabs:  normalizeOrderedList(g.OpenTabs, maxWorkspaceOpenTabs),
			ActiveTab: strings.TrimSpace(g.ActiveTab),
		})
	}
	return out
}

func collectValidGroupIDs(groups []WorkspaceGroupState) map[string]struct{} {
	if len(groups) == 0 {
		return nil
	}
	ids := make(map[string]struct{}, len(groups))
	for _, g := range groups {
		if g.ID != "" {
			ids[g.ID] = struct{}{}
		}
	}
	return ids
}

// normalizeEditorLayout validates and prunes a persisted binary split tree so
// malformed, over-deep, duplicate, or orphaned nodes cannot corrupt layout
// restoration on startup.
func normalizeEditorLayout(
	node *EditorLayoutNode,
	depth int,
	seenGroupIDs map[string]struct{},
	seenSplitIDs map[string]struct{},
	validGroupIDs map[string]struct{},
) *EditorLayoutNode {
	if node == nil || depth > maxLayoutTreeDepth || len(seenGroupIDs) >= maxWorkspaceGroups {
		return nil
	}
	switch strings.TrimSpace(node.Kind) {
	case layoutNodeKindLeaf:
		gid := strings.TrimSpace(node.GroupID)
		if gid == "" || strings.Contains(gid, ":") {
			return nil
		}
		if _, dup := seenGroupIDs[gid]; dup {
			return nil
		}
		if len(validGroupIDs) > 0 {
			if _, ok := validGroupIDs[gid]; !ok {
				return nil
			}
		}
		seenGroupIDs[gid] = struct{}{}
		return &EditorLayoutNode{
			Kind:    layoutNodeKindLeaf,
			GroupID: gid,
		}
	case layoutNodeKindSplit:
		splitID := strings.TrimSpace(node.ID)
		if splitID == "" {
			return nil
		}
		if _, dup := seenSplitIDs[splitID]; dup {
			return nil
		}
		dir := strings.TrimSpace(node.Dir)
		if dir != layoutSplitDirRow && dir != layoutSplitDirCol {
			return nil
		}
		seenSplitIDs[splitID] = struct{}{}
		a := normalizeEditorLayout(node.A, depth+1, seenGroupIDs, seenSplitIDs, validGroupIDs)
		b := normalizeEditorLayout(node.B, depth+1, seenGroupIDs, seenSplitIDs, validGroupIDs)
		if a == nil && b == nil {
			return nil
		}
		if a == nil {
			return b
		}
		if b == nil {
			return a
		}
		return &EditorLayoutNode{
			Kind:  layoutNodeKindSplit,
			ID:    splitID,
			Dir:   dir,
			Ratio: clampLayoutRatio(node.Ratio),
			A:     a,
			B:     b,
		}
	default:
		return nil
	}
}

func clampLayoutRatio(ratio float64) float64 {
	if ratio == 0 || math.IsNaN(ratio) || math.IsInf(ratio, 0) {
		return defaultSplitRatio
	}
	if ratio < minSplitRatio {
		return minSplitRatio
	}
	if ratio > maxSplitRatio {
		return maxSplitRatio
	}
	return ratio
}

func clampSplitRatio(ratio float64) float64 {
	if ratio == 0 || math.IsNaN(ratio) || math.IsInf(ratio, 0) {
		return 0
	}
	if ratio < minSplitRatio {
		return minSplitRatio
	}
	if ratio > maxSplitRatio {
		return maxSplitRatio
	}
	return ratio
}

func clampFocusedGroup(focused, groupCount int) int {
	if focused < 0 || focused >= groupCount || focused >= maxWorkspaceGroups {
		return 0
	}
	return focused
}

func normalizeOrderedList(in []string, capCount int) []string {
	if len(in) == 0 || capCount <= 0 {
		return nil
	}
	seen := make(map[string]struct{}, min(len(in), capCount))
	out := make([]string, 0, min(len(in), capCount))
	for _, raw := range in {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
		if len(out) >= capCount {
			break
		}
	}
	return out
}

func normalizeCappedSortedList(in []string, capCount int) []string {
	sorted := normalizeKeyList(in)
	if len(sorted) == 0 {
		return nil
	}
	if len(sorted) > capCount {
		sorted = sorted[:capCount]
	}
	return sorted
}

// normalizeKeyList trims, drops blanks, dedupes, and sorts so the persisted
// file is stable regardless of the order the frontend toggled groups in.
func normalizeKeyList(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, key := range in {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

func loadUIStateFromPathStrict(path string) (DesktopUIState, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return DesktopUIState{}, fmt.Errorf("read desktop ui state: %w", err)
	}
	var st DesktopUIState
	if err := json.Unmarshal(raw, &st); err != nil {
		return DesktopUIState{}, fmt.Errorf("decode desktop ui state: %w", err)
	}
	return normalizeUIState(st), nil
}

func saveUIStateToPath(path string, st DesktopUIState) error {
	norm := normalizeUIState(st)
	data, err := json.MarshalIndent(norm, "", "  ")
	if err != nil {
		return fmt.Errorf("encode desktop ui state: %w", err)
	}
	data = append(data, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, uiStateDirPerm); err != nil {
		return fmt.Errorf("create desktop ui state dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, "desktop-ui-*.tmp")
	if err != nil {
		return fmt.Errorf("create desktop ui state temp file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			// Best-effort removal of orphaned temp file on error path.
			_ = os.Remove(tmpName)
		}
	}()

	if err := tmp.Chmod(uiStateFilePerm); err != nil {
		_ = tmp.Close() // best-effort close before returning chmod error
		return fmt.Errorf("chmod desktop ui state temp file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close() // best-effort close before returning write error
		return fmt.Errorf("write desktop ui state temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close() // best-effort close before returning sync error
		return fmt.Errorf("sync desktop ui state temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close desktop ui state temp file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("replace desktop ui state file: %w", err)
	}
	cleanup = false
	if err := syncDir(dir); err != nil {
		return fmt.Errorf("sync desktop ui state dir: %w", err)
	}
	return nil
}

// scopedWorkspaceKey builds the canonical workspace key matching the frontend's
// projectWorkspaceKey(hostId, root) ("root" for local, "ssh://hostId/root" for
// remote SSH workspaces).
func scopedWorkspaceKey(hostID, root string) string {
	h := strings.TrimSpace(hostID)
	r := strings.TrimSpace(root)
	if h == "" {
		return r
	}
	return "ssh://" + h + "/" + strings.TrimPrefix(r, "/")
}

// mergeScopedWindowUIState merges only the scoped window's workspace panel and
// archived-toggle state into existing on-disk DesktopUIState so a project or
// chat window never clobbers the All-Projects window's sidebar collapse state
// or unrelated projects' right-panel layouts.
func mergeScopedWindowUIState(existing, incoming DesktopUIState, spec WindowSpec) DesktopUIState {
	out := existing
	wsKey := scopedWorkspaceKey(spec.HostID, spec.Root)
	if wsKey == "" {
		return out
	}

	// Update ShowArchivedProjects only for wsKey.
	wantArchived := false
	for _, k := range incoming.ShowArchivedProjects {
		if k == wsKey {
			wantArchived = true
			break
		}
	}
	nextArchived := make([]string, 0, len(existing.ShowArchivedProjects)+1)
	for _, k := range existing.ShowArchivedProjects {
		if k != wsKey {
			nextArchived = append(nextArchived, k)
		}
	}
	if wantArchived {
		nextArchived = append(nextArchived, wsKey)
	}
	out.ShowArchivedProjects = nextArchived

	if incoming.Panel != nil {
		if wsState, ok := incoming.Panel.Workspaces[wsKey]; ok {
			mergedPanel := PanelUIState{Collapsed: true}
			if existing.Panel != nil {
				mergedPanel = *existing.Panel
			}
			nextWorkspaces := make(map[string]WorkspacePanelState, len(mergedPanel.Workspaces)+1)
			for k, v := range mergedPanel.Workspaces {
				nextWorkspaces[k] = v
			}
			nextWorkspaces[wsKey] = wsState
			mergedPanel.Workspaces = nextWorkspaces
			out.Panel = &mergedPanel
		}
	}
	return out
}

// cloneDesktopUIState makes a deep copy of the slices and workspace maps in
// DesktopUIState so cached 3-way merge baselines cannot alias later mutations.
func cloneDesktopUIState(st DesktopUIState) DesktopUIState {
	out := st
	if st.CollapsedProjects != nil {
		out.CollapsedProjects = append([]string(nil), st.CollapsedProjects...)
	}
	if st.CollapsedHosts != nil {
		out.CollapsedHosts = append([]string(nil), st.CollapsedHosts...)
	}
	if st.ShowArchivedProjects != nil {
		out.ShowArchivedProjects = append([]string(nil), st.ShowArchivedProjects...)
	}
	if st.Panel != nil {
		p := *st.Panel
		if st.Panel.Workspaces != nil {
			p.Workspaces = make(map[string]WorkspacePanelState, len(st.Panel.Workspaces))
			for k, v := range st.Panel.Workspaces {
				p.Workspaces[k] = v
			}
		}
		out.Panel = &p
	}
	return out
}

// mergeMainWindowUIState performs a per-workspace 3-way merge when the
// All-Projects ("main") window persists state, so stale boot-time entries held
// in memory by the main window do not overwrite panel layouts or archive toggles
// that a scoped project/chat window saved more recently.
func mergeMainWindowUIState(base *DesktopUIState, existing, incoming DesktopUIState) DesktopUIState {
	out := cloneDesktopUIState(incoming)

	// Per-key 3-way merge for ShowArchivedProjects.
	baseArchived := make(map[string]bool)
	if base != nil {
		for _, k := range base.ShowArchivedProjects {
			baseArchived[k] = true
		}
	}
	existingArchived := make(map[string]bool, len(existing.ShowArchivedProjects))
	for _, k := range existing.ShowArchivedProjects {
		existingArchived[k] = true
	}
	incomingArchived := make(map[string]bool, len(incoming.ShowArchivedProjects))
	for _, k := range incoming.ShowArchivedProjects {
		incomingArchived[k] = true
	}
	allKeys := make(map[string]struct{}, len(existingArchived)+len(incomingArchived))
	for k := range existingArchived {
		allKeys[k] = struct{}{}
	}
	for k := range incomingArchived {
		allKeys[k] = struct{}{}
	}
	mergedArchived := make([]string, 0, len(allKeys))
	for k := range allKeys {
		inVal := incomingArchived[k]
		exVal := existingArchived[k]
		baseVal := baseArchived[k]
		// If main did not change this key relative to its baseline, keep the
		// on-disk value (which may have been updated by a scoped window).
		finalVal := inVal
		if inVal == baseVal {
			finalVal = exVal
		}
		if finalVal {
			mergedArchived = append(mergedArchived, k)
		}
	}
	sort.Strings(mergedArchived)
	out.ShowArchivedProjects = mergedArchived

	// Per-workspace 3-way merge for Panel.Workspaces.
	if existing.Panel != nil && len(existing.Panel.Workspaces) > 0 {
		if out.Panel == nil {
			p := PanelUIState{Collapsed: existing.Panel.Collapsed}
			out.Panel = &p
		}
		if out.Panel.Workspaces == nil {
			out.Panel.Workspaces = make(map[string]WorkspacePanelState, len(existing.Panel.Workspaces))
		}
		var baseWS map[string]WorkspacePanelState
		if base != nil && base.Panel != nil {
			baseWS = base.Panel.Workspaces
		}
		for k, exState := range existing.Panel.Workspaces {
			inState, inOK := out.Panel.Workspaces[k]
			baseState, baseOK := baseWS[k]
			if !inOK && !baseOK {
				// Scoped window added a workspace the main window never knew about.
				out.Panel.Workspaces[k] = exState
				continue
			}
			if inOK && baseOK && workspacePanelStateEqual(inState, baseState) {
				// Main window still holds its unmodified baseline; keep disk state.
				out.Panel.Workspaces[k] = exState
			}
		}
	}
	return out
}

func workspacePanelStateEqual(a, b WorkspacePanelState) bool {
	ja, errA := json.Marshal(a)
	jb, errB := json.Marshal(b)
	if errA != nil || errB != nil {
		return false
	}
	return string(ja) == string(jb)
}

// syncDir flushes directory metadata after an atomic rename so the new entry
// survives power loss. Filesystems and platforms that do not support syncing
// directory handles (such as Windows or filesystems returning EINVAL/ENOSYS/EBADF)
// are treated as best-effort no-ops.
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	f, err := os.Open(dir)
	if err != nil {
		return nil
	}
	syncErr := f.Sync()
	closeErr := f.Close()
	if syncErr != nil {
		if errors.Is(syncErr, syscall.EINVAL) ||
			errors.Is(syncErr, syscall.ENOSYS) ||
			errors.Is(syncErr, syscall.EBADF) ||
			errors.Is(syncErr, syscall.EPERM) ||
			errors.Is(syncErr, os.ErrPermission) {
			return nil
		}
		return fmt.Errorf("sync directory %q: %w", dir, syncErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close directory %q after sync: %w", dir, closeErr)
	}
	return nil
}
