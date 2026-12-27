package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// SettingScope identifies which settings tier a change should be applied to.
type SettingScope int

const (
	ScopeGlobal  SettingScope = iota // ~/.sagittarius/settings.json
	ScopeProject                     // <workDir>/.sagittarius/settings.json
	ScopeChat                        // per-session JSONL ($set.chatSettings)
)

// ErrNoProjectScope is returned by a project-scoped save when the session has
// no project tier: no working directory, or the home directory, whose project
// settings file is the global one.
var ErrNoProjectScope = errors.New("no project settings for this directory (the home directory uses the global settings file)")

// String returns a human-readable label for the scope.
func (s SettingScope) String() string {
	switch s {
	case ScopeProject:
		return "project"
	case ScopeChat:
		return "chat"
	default:
		return "global"
	}
}

// Documents holds both settings tiers (global + optional project) and a merged
// view where project values win. It is the canonical runtime settings source
// after startup; dialogs write to Global or Project via Save(scope) and refresh
// via ReloadMerged.
type Documents struct {
	// Global is the ~/.sagittarius/settings.json document. Always non-nil.
	Global *Settings
	// Project is the <workDir>/.sagittarius/settings.json document.
	// Nil when the file does not exist or no working directory was given.
	Project *Settings
	// merged is the effective settings computed by overlaying Project onto
	// Global (project wins). Read-only for runtime decisions; recomputed via
	// ReloadMerged after any write. Access it through Merged() so the pointer
	// swap is synchronized with the persistence writers that recompute it from
	// background goroutines (plan 04 moved live UI-pref saves off the UI thread).
	merged *Settings
	// mu serializes the persistence read-modify-write sequence (mutate Global →
	// Save → recompute merged) and the merged pointer swap/read, so concurrent
	// MutateGlobal calls from background tea.Cmd goroutines cannot interleave on
	// Global's map or lose the merged recompute.
	mu             sync.RWMutex
	workDir        string
	workspaceKey   string
	projectDirName string
	hostID         string
	projectFS      ProjectFS
	loader         *Loader
	globalStore    *GlobalStore
	projectStore   *ProjectStore
}

// LoadDocuments loads both settings files for workDir (may be "") and returns
// a Documents with a pre-computed Merged view. A missing project file is not
// an error — Project will be nil and Merged == Global.
func LoadDocuments(workDir string) (*Documents, error) {
	return LoadDocumentsWithHost(workDir, "", nil)
}

// LoadDocumentsWithHost loads client global settings plus project settings for
// workDir via pfs (local OS when nil). When hostID is non-empty, the host
// profile's settings overrides from Global are layered between Global and
// Project (client global -> host profile -> remote project), and remote
// project MCP entries are forced to runsOn: "host".
func LoadDocumentsWithHost(workDir, hostID string, pfs ProjectFS) (*Documents, error) {
	loader, err := NewLoader()
	if err != nil {
		return nil, fmt.Errorf("load documents: %w", err)
	}
	global, err := loader.Load()
	if err != nil && !errors.Is(err, ErrSecretsInSettings) {
		return nil, fmt.Errorf("load documents: %w", err)
	}
	if global == nil {
		global = &Settings{Raw: map[string]json.RawMessage{}}
	}

	hostID = strings.TrimSpace(hostID)
	wsKey := workspaceKeyForHost(workDir, hostID)
	projectDirName := ResolveProjectDirName(global, wsKey)
	var project *Settings
	if hostID == "" && workDir != "" && pfs == nil && sameSettingsFile(ResolveProjectSettingsPathFor(workDir, projectDirName), loader.Path()) {
		// Launched from the home directory (or a dir whose configured project
		// folder resolves to the active global directory): loading it again as
		// a project tier would let a "project" save and a global save overwrite
		// each other's changes.
		workDir = ""
	}
	if workDir != "" {
		project, err = LoadProjectSettingsWithFSAndDir(workDir, projectDirName, pfs)
		if err != nil {
			slog.Warn("could not load project settings", "error", err)
			project = nil
		}
	}

	d := &Documents{
		Global:         global,
		Project:        project,
		workDir:        workDir,
		workspaceKey:   wsKey,
		projectDirName: projectDirName,
		hostID:         hostID,
		projectFS:      pfs,
		loader:         loader,
	}
	d.merged = d.computeMergedLocked()
	return d, nil
}

// sameSettingsFile reports whether two settings paths name one file, following
// symlinks when both exist (or through their existing parent directories when
// the settings file itself does not exist yet) so a linked home directory is
// still detected.
func sameSettingsFile(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ai, errA := os.Stat(a)
	bi, errB := os.Stat(b)
	if errA == nil && errB == nil {
		return os.SameFile(ai, bi)
	}
	ra, errRA := resolveExistingAncestor(a)
	rb, errRB := resolveExistingAncestor(b)
	return errRA == nil && errRB == nil && ra == rb
}

// Merged returns the effective (global+project) settings view. It is safe to call
// concurrently with the persistence writers; the returned *Settings is read-only
// for runtime decisions (never mutate or persist through it).
func (d *Documents) Merged() *Settings {
	if d == nil {
		return nil
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.merged
}

// GlobalSnapshot returns the current global settings document under d.mu.
// The returned *Settings is read-only; mutations must go through MutateGlobal
// or Save.
func (d *Documents) GlobalSnapshot() *Settings {
	if d == nil {
		return nil
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.Global
}

// ProjectSnapshot returns the current project settings document under d.mu, or
// nil when no project settings file is loaded. The returned *Settings is
// read-only; mutations must go through MutateProject or Save.
func (d *Documents) ProjectSnapshot() *Settings {
	if d == nil {
		return nil
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.Project
}

// CloneSettings returns a deep copy of s suitable for dry-run validation or
// preview simulation without mutating live settings documents.
func CloneSettings(s *Settings) (*Settings, error) {
	return cloneSettingsSnapshot(s)
}

// PreviewMerged computes the effective merged settings from candidate global
// and project snapshots using the same host-profile and remote-project rules as
// d, without mutating d.
func (d *Documents) PreviewMerged(global, project *Settings) *Settings {
	hostID := ""
	if d != nil {
		hostID = d.hostID
	}
	base := global
	if hostID != "" {
		if hostSettings := hostProfileSettingsOverlay(global, hostID); hostSettings != nil {
			base = mergeSettings(base, hostSettings)
		}
	}
	proj := project
	if hostID != "" && proj != nil {
		proj = enforceRemoteProjectMCPHostOnly(proj)
	}
	return mergeSettings(base, proj)
}

// Loader returns the global-file Loader (for backward-compatible saves via
// Loader.Save). When backed by a GlobalStore, it returns the store's current
// Loader so re-pointing the global directory takes effect immediately.
func (d *Documents) Loader() *Loader {
	if d == nil {
		return nil
	}
	if d.globalStore != nil {
		return d.globalStore.Loader()
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.loader
}

// ProjectDirName returns the effective per-project directory name (for example
// ".sagittarius" or an override like ".agent") resolved for this Documents view.
func (d *Documents) ProjectDirName() string {
	if d == nil {
		return SagittariusDir
	}
	d.mu.RLock()
	name := d.projectDirName
	d.mu.RUnlock()
	if strings.TrimSpace(name) == "" {
		return SagittariusDir
	}
	return name
}

// WorkspaceKey returns the canonical workspace key associated with d (cleaned
// local path or "ssh://<host>/<root>"), used for paths.projectDirOverrides.
func (d *Documents) WorkspaceKey() string {
	if d == nil {
		return ""
	}
	d.mu.RLock()
	key := d.workspaceKey
	wd := d.workDir
	hostID := d.hostID
	d.mu.RUnlock()
	if strings.TrimSpace(key) != "" {
		return key
	}
	return workspaceKeyForHost(wd, hostID)
}

// ProjectFS returns the optional ProjectFS bound to d (nil for local OS I/O).
func (d *Documents) ProjectFS() ProjectFS {
	if d == nil {
		return nil
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.projectFS
}

// SetGlobalLoaderPath re-points the global settings loader (and backing
// GlobalStore when present) to newPath after migrating the global Sagittarius
// directory so subsequent saves write directly to the new settings.json.
func (d *Documents) SetGlobalLoaderPath(newPath string) {
	if d == nil {
		return
	}
	trimmed := strings.TrimSpace(newPath)
	if trimmed == "" {
		return
	}
	if d.globalStore != nil {
		d.globalStore.SetLoaderPath(trimmed)
		d.mu.Lock()
		d.loader = d.globalStore.Loader()
		d.mu.Unlock()
		return
	}
	d.mu.Lock()
	var notifier *ReloadNotifier
	if d.loader != nil {
		notifier = d.loader.notifier
	}
	d.loader = &Loader{
		path:     filepath.Clean(trimmed),
		notifier: notifier,
	}
	d.mu.Unlock()
}

// RebindProjectDir updates d (and its backing ProjectStore when present) to
// load and save project settings under newDirName, refreshing Merged().
func (d *Documents) RebindProjectDir(newDirName string) error {
	if d == nil {
		return nil
	}
	dirName := SagittariusDir
	if strings.TrimSpace(newDirName) != "" {
		cleanDir, err := ValidateProjectDirName(newDirName)
		if err != nil {
			return fmt.Errorf("rebind project dir: %w", err)
		}
		if cleanDir != "" {
			dirName = cleanDir
		}
	}
	if d.projectStore != nil {
		if err := d.projectStore.rebindDir(dirName, d.projectFS); err != nil {
			return err
		}
		d.refreshFromStores()
		return nil
	}
	d.mu.Lock()
	workDir := d.workDir
	pfs := d.projectFS
	d.mu.Unlock()

	var reloaded *Settings
	if workDir != "" {
		var err error
		reloaded, err = LoadProjectSettingsWithFSAndDir(workDir, dirName, pfs)
		if err != nil {
			return fmt.Errorf("reload project settings (%s): %w", dirName, err)
		}
	}
	d.mu.Lock()
	d.projectDirName = dirName
	d.Project = reloaded
	d.merged = d.computeMergedLocked()
	d.mu.Unlock()
	return nil
}

// WorkDir returns the working directory used when loading project settings.
// It is empty when there is no separate project tier — including a launch
// from the home directory, whose project settings file is the global one.
func (d *Documents) WorkDir() string {
	return d.workDir
}

// ProjectAvailable reports whether a project settings tier distinct from the
// global file exists for this session.
func (d *Documents) ProjectAvailable() bool {
	return d != nil && d.workDir != ""
}

// GlobalVersion returns the monotonic version of the global settings tier (1+
// when backed by a GlobalStore, or 0 for standalone Documents).
func (d *Documents) GlobalVersion() uint64 {
	if d == nil || d.globalStore == nil {
		return 0
	}
	return d.globalStore.Version()
}

// ProjectVersion returns the monotonic version of the project settings tier (1+
// when backed by a ProjectStore, or 0 when unavailable or standalone).
func (d *Documents) ProjectVersion() uint64 {
	if d == nil || d.projectStore == nil {
		return 0
	}
	return d.projectStore.Version()
}

// Refresh reloads this view from its backing stores and returns the store
// versions it now reflects. Store subscribers run in no fixed order, so a
// caller that rebuilds from Merged() after a change event calls Refresh first
// to be sure it builds from (and records) the committed versions.
func (d *Documents) Refresh() (globalVer, projectVer uint64) {
	return d.refreshFromStores()
}

func (d *Documents) refreshFromStores() (globalVer, projectVer uint64) {
	if d == nil {
		return 0, 0
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.globalStore != nil {
		d.Global, globalVer = d.globalStore.Snapshot()
		d.loader = d.globalStore.Loader()
	}
	if d.projectStore != nil {
		d.Project, projectVer = d.projectStore.Snapshot()
		d.projectDirName = d.projectStore.ProjectDirName()
	} else if d.Global != nil {
		d.projectDirName = ResolveProjectDirName(d.Global, d.workspaceKey)
	}
	d.merged = d.computeMergedLocked()
	return globalVer, projectVer
}

// Save writes the specified scope's Settings to disk and reloads Merged.
func (d *Documents) Save(scope SettingScope) error {
	if scope == ScopeGlobal && d.globalStore != nil {
		d.mu.RLock()
		snap, err := cloneSettingsSnapshot(d.Global)
		d.mu.RUnlock()
		if err != nil {
			return err
		}
		_, _, err = d.globalStore.Mutate(0, func(dst *Settings) error {
			*dst = *snap
			return nil
		})
		return err
	}
	if scope == ScopeProject && d.projectStore != nil {
		d.mu.RLock()
		snap, err := cloneSettingsSnapshot(d.Project)
		gSnap := d.Global
		d.mu.RUnlock()
		if err != nil {
			return err
		}
		_, _, err = d.projectStore.Mutate(0, gSnap, func(dst, _ *Settings) error {
			if snap != nil {
				*dst = *snap
			}
			return nil
		})
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.saveLocked(scope)
}

// saveLocked is Save's body; callers must hold d.mu.
func (d *Documents) saveLocked(scope SettingScope) error {
	switch scope {
	case ScopeGlobal:
		if err := d.loader.Save(d.Global); err != nil {
			return err
		}
	case ScopeProject:
		if err := d.saveProjectLocked(); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown scope %d", scope)
	}
	d.merged = d.computeMergedLocked()
	return nil
}

// MutateGlobal applies fn to the global document, persists it, and refreshes
// Merged. When backed by a shared GlobalStore, fn runs against the store's
// latest committed snapshot so concurrent sessions never overwrite each other's
// writes.
func (d *Documents) MutateGlobal(fn func(*Settings) error) error {
	return d.MutateGlobalIfVersion(0, fn)
}

// MutateGlobalIfVersion is MutateGlobal with an optional optimistic concurrency
// check (ifVersion == 0 disables the version check).
func (d *Documents) MutateGlobalIfVersion(ifVersion uint64, fn func(*Settings) error) error {
	if fn == nil {
		return fmt.Errorf("mutate global settings: nil mutator")
	}
	if d.globalStore != nil {
		if _, _, err := d.globalStore.Mutate(ifVersion, fn); err != nil {
			return err
		}
		d.refreshFromStores()
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := fn(d.Global); err != nil {
		return err
	}
	return d.saveLocked(ScopeGlobal)
}

// MutateProject is MutateGlobal for the project tier: fn edits the project
// document (created empty if absent), which is then saved and merged.
func (d *Documents) MutateProject(fn func(project, global *Settings) error) error {
	return d.MutateProjectIfVersion(0, fn)
}

// MutateProjectIfVersion is MutateProject with an optional optimistic
// concurrency check (ifVersion == 0 disables the version check).
func (d *Documents) MutateProjectIfVersion(ifVersion uint64, fn func(project, global *Settings) error) error {
	if fn == nil {
		return fmt.Errorf("mutate project settings: nil mutator")
	}
	if d.workDir == "" {
		return fmt.Errorf("save project settings: %w", ErrNoProjectScope)
	}
	if d.projectStore != nil {
		var gSnap *Settings
		if d.globalStore != nil {
			gSnap, _ = d.globalStore.Snapshot()
		} else {
			d.mu.RLock()
			gSnap = d.Global
			d.mu.RUnlock()
		}
		if _, _, err := d.projectStore.Mutate(ifVersion, gSnap, fn); err != nil {
			return err
		}
		d.refreshFromStores()
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	wasNil := d.Project == nil
	if wasNil {
		d.Project = &Settings{Raw: map[string]json.RawMessage{}}
	}
	if err := fn(d.Project, d.Global); err != nil {
		if wasNil {
			d.Project = nil
		}
		return err
	}
	return d.saveLocked(ScopeProject)
}

// SaveProject writes the project Settings to disk and reloads Merged. It
// creates the project directory if needed. If d.Project is nil a new empty
// Settings is initialised first.
func (d *Documents) SaveProject() error {
	if d.projectStore != nil {
		return d.Save(ScopeProject)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.saveProjectLocked(); err != nil {
		return err
	}
	d.merged = d.computeMergedLocked()
	return nil
}

func (d *Documents) saveProjectLocked() error {
	dirName := d.projectDirName
	if strings.TrimSpace(dirName) == "" {
		dirName = SagittariusDir
	}
	return writeProjectSettingsAtomicWithFSAndDir(d.workDir, dirName, d.Project, d.projectFS)
}

// ReloadMerged recomputes Merged from the current in-memory Global and Project.
// Call this after any in-memory mutation to Global or Project before the next
// read of Merged.
func (d *Documents) ReloadMerged() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.merged = d.computeMergedLocked()
}

// HostID returns the remote host profile id associated with d, or "" for local workspaces.
func (d *Documents) HostID() string {
	if d == nil {
		return ""
	}
	return d.hostID
}

func (d *Documents) computeMergedLocked() *Settings {
	base := d.Global
	if d.hostID != "" {
		if hostSettings := hostProfileSettingsOverlay(d.Global, d.hostID); hostSettings != nil {
			base = mergeSettings(base, hostSettings)
		}
	}
	proj := d.Project
	if d.hostID != "" && proj != nil {
		proj = enforceRemoteProjectMCPHostOnly(proj)
	}
	return mergeSettings(base, proj)
}

// TargetSettings returns the mutable *Settings for the given scope. For
// ScopeProject, docs.Project is lazily initialised to an empty Settings if
// nil so callers can write without a nil-check (the file is only created on
// the next Save). Always returns docs.Global for ScopeGlobal.
func (d *Documents) TargetSettings(scope SettingScope) *Settings {
	if scope == ScopeProject {
		if d.Project == nil {
			d.Project = &Settings{Raw: map[string]json.RawMessage{}}
		}
		return d.Project
	}
	return d.Global
}

// IsDefined reports whether the given JSON key (top-level or dotted path) is
// explicitly set in the given scope's settings file, not inherited from the
// other tier or a compiled-in default.
func (d *Documents) IsDefined(scope SettingScope, key string) bool {
	if d == nil {
		return false
	}
	d.mu.RLock()
	var s *Settings
	switch scope {
	case ScopeGlobal:
		s = d.Global
	case ScopeProject:
		s = d.Project
	}
	d.mu.RUnlock()
	return settingsHasKey(s, key)
}

// ScopeOf returns the scope that supplies the effective value for key, or
// ScopeGlobal when neither scope defines it (inheriting the default).
func (d *Documents) ScopeOf(key string) SettingScope {
	if d == nil || IsGlobalOnlySettingKey(key) {
		return ScopeGlobal
	}
	d.mu.RLock()
	proj := d.Project
	d.mu.RUnlock()
	if settingsHasKey(proj, key) {
		return ScopeProject
	}
	return ScopeGlobal
}

// MCPServerScope returns the scope whose file defines the named MCP server.
// mcpServers merges per server name with the project entry replacing the
// global one, so an edit must go to the project file whenever it defines the
// server; an edit written to global would be shadowed. A server in neither
// file (an extension server, say) reports ScopeGlobal.
func (d *Documents) MCPServerScope(name string) SettingScope {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.Project != nil {
		if servers, err := d.Project.MCPServers(); err == nil {
			if _, ok := servers[name]; ok {
				return ScopeProject
			}
		}
	}
	return ScopeGlobal
}

// ScopeHint returns a short parenthetical note for dialogs showing where the
// effective value comes from versus where the user is currently editing.
func (d *Documents) ScopeHint(editingScope SettingScope, key string) string {
	if d == nil || IsGlobalOnlySettingKey(key) {
		return ""
	}
	d.mu.RLock()
	global := d.Global
	project := d.Project
	d.mu.RUnlock()
	switch editingScope {
	case ScopeProject:
		if settingsHasKey(global, key) && settingsHasKey(project, key) {
			return "(Also modified in Global)"
		}
		if settingsHasKey(global, key) {
			return "(Inherited from Global)"
		}
	case ScopeGlobal:
		if settingsHasKey(project, key) {
			return "(Modified in Project)"
		}
	}
	return ""
}

// ProjectPath returns the expected project settings file path, whether or not
// the file exists.
func (d *Documents) ProjectPath() string {
	if d == nil || d.workDir == "" {
		return ""
	}
	return ResolveProjectSettingsPathFor(d.workDir, d.ProjectDirName())
}

// GlobalPath returns the global settings file path.
func (d *Documents) GlobalPath() string {
	l := d.Loader()
	if l == nil {
		return ""
	}
	return l.Path()
}

// settingsHasKey reports whether s has the key set in the JSON document.
// key may be a top-level name ("sagittarius") or a dotted path
// ("sagittarius.verify.allowFix", "ui.hideBanner"). A present parent with a
// missing leaf returns false.
func settingsHasKey(s *Settings, key string) bool {
	if s == nil || key == "" {
		return false
	}
	obj, err := settingsJSONObject(s)
	if err != nil {
		return false
	}
	return jsonObjectHasPath(obj, strings.Split(key, "."))
}

func settingsJSONObject(s *Settings) (map[string]json.RawMessage, error) {
	raw, err := encodeSettingsDocument(s)
	if err != nil {
		return nil, err
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	return obj, nil
}

func jsonObjectHasPath(obj map[string]json.RawMessage, parts []string) bool {
	if len(parts) == 0 || parts[0] == "" {
		return false
	}
	raw, ok := obj[parts[0]]
	if !ok {
		return false
	}
	if len(parts) == 1 {
		return true
	}
	var child map[string]json.RawMessage
	if err := json.Unmarshal(raw, &child); err != nil {
		return false
	}
	return jsonObjectHasPath(child, parts[1:])
}

// ─── Merge engine ────────────────────────────────────────────────────────────

// mergeSettings builds a merged Settings where project values win over global
// for most keys. mcpServers uses a shallow (per-server) merge; provider custom
// definitions stay global-only (credentials + catalog are user-wide).
// overlayStr returns project when it is set (non-empty), else global. It encodes
// the "project string field wins when present" rule shared by the merge* helpers.
// The ~string constraint also covers named string types (e.g. WireFormat).
func overlayStr[T ~string](global, project T) T {
	if project != "" {
		return project
	}
	return global
}

// overlayPtr returns project when it is set (non-nil), else global. Optional
// fields use a nil pointer to mean "inherit from the lower tier", so a non-nil
// project pointer (even one addressing the zero value) overrides global.
func overlayPtr[T any](global, project *T) *T {
	if project != nil {
		return project
	}
	return global
}

func mergeSettings(global, project *Settings) *Settings {
	if project == nil {
		return global
	}
	if global == nil {
		global = &Settings{}
	}
	merged := &Settings{
		Raw:         mergeRaw(global.Raw, project.Raw),
		Providers:   mergeProviders(global.Providers, project.Providers),
		Sagittarius: mergeSagittarius(global.Sagittarius, project.Sagittarius),
		Security:    mergeSecurity(global.Security, project.Security),
	}
	return merged
}

// mergeRaw merges two Raw maps. project wins per key, except mcpServers which
// uses a shallow per-server merge so project can add servers without replacing
// all global ones.
func mergeRaw(global, project map[string]json.RawMessage) map[string]json.RawMessage {
	if len(project) == 0 {
		return global
	}
	merged := make(map[string]json.RawMessage, len(global)+len(project))
	for k, v := range global {
		merged[k] = v
	}
	for k, v := range project {
		switch k {
		case "remoteHosts":
			slog.Warn("ignoring project settings field; remoteHosts is global-only")
			continue
		case "daemon":
			slog.Warn("ignoring project settings field; daemon is global-only")
			continue
		case pathsSectionKey:
			slog.Warn("ignoring project settings field; paths is global-only")
			continue
		case "mcpServers":
			merged[k] = mergeMCPServersRaw(global[k], v)
		case "files":
			if mergedFiles := mergeFilesRaw(global[k], v); len(mergedFiles) > 0 {
				merged[k] = mergedFiles
			} else {
				delete(merged, k)
			}
		case "editor":
			if mergedEditor := mergeEditorRaw(global[k], v); len(mergedEditor) > 0 {
				merged[k] = mergedEditor
			} else {
				delete(merged, k)
			}
		case "hooks":
			merged[k] = mergeHooksRaw(global[k], v)
		default:
			merged[k] = v
		}
	}
	return merged
}

// mergeFilesRaw shallow-merges two files JSON objects while ignoring global-only
// keys (files.hotExit) from project settings so a cloned repo cannot override
// desktop-machine hot-exit policy.
func mergeFilesRaw(globalRaw, projectRaw json.RawMessage) json.RawMessage {
	if len(projectRaw) == 0 {
		return globalRaw
	}
	var pObj map[string]json.RawMessage
	if err := json.Unmarshal(projectRaw, &pObj); err != nil {
		return globalRaw
	}
	var strippedHotExit bool
	for k := range pObj {
		if strings.EqualFold(k, "hotExit") {
			delete(pObj, k)
			strippedHotExit = true
		}
	}
	if strippedHotExit {
		slog.Warn("ignoring project settings field; files.hotExit is global-only")
	}
	var gObj map[string]json.RawMessage
	if len(globalRaw) > 0 {
		if err := json.Unmarshal(globalRaw, &gObj); err != nil {
			gObj = nil
		}
	}
	if len(gObj) == 0 && len(pObj) == 0 {
		return nil
	}
	m := make(map[string]json.RawMessage, len(gObj)+len(pObj))
	for k, v := range gObj {
		m[k] = v
	}
	for k, v := range pObj {
		m[k] = v
	}
	out, err := json.Marshal(m)
	if err != nil {
		return globalRaw
	}
	return out
}

// mergeEditorRaw shallow-merges two editor JSON objects while ignoring
// global-only keys (editor.minimap) from project settings so a cloned repo
// cannot override desktop-machine editor preferences.
func mergeEditorRaw(globalRaw, projectRaw json.RawMessage) json.RawMessage {
	if len(projectRaw) == 0 {
		return globalRaw
	}
	var pObj map[string]json.RawMessage
	if err := json.Unmarshal(projectRaw, &pObj); err != nil {
		return globalRaw
	}
	var strippedMinimap bool
	for k := range pObj {
		if strings.EqualFold(k, "minimap") {
			delete(pObj, k)
			strippedMinimap = true
		}
	}
	if strippedMinimap {
		slog.Warn("ignoring project settings field; editor.minimap is global-only")
	}
	var gObj map[string]json.RawMessage
	if len(globalRaw) > 0 {
		if err := json.Unmarshal(globalRaw, &gObj); err != nil {
			gObj = nil
		}
	}
	if len(gObj) == 0 && len(pObj) == 0 {
		return nil
	}
	m := make(map[string]json.RawMessage, len(gObj)+len(pObj))
	for k, v := range gObj {
		m[k] = v
	}
	for k, v := range pObj {
		m[k] = v
	}
	out, err := json.Marshal(m)
	if err != nil {
		return globalRaw
	}
	return out
}

// mergeMCPServersRaw shallow-merges two mcpServers JSON objects. Global is the
// base; project entries add or replace individual server entries by name.
func mergeMCPServersRaw(globalRaw, projectRaw json.RawMessage) json.RawMessage {
	if len(projectRaw) == 0 {
		return globalRaw
	}
	if len(globalRaw) == 0 {
		return projectRaw
	}
	var gServers, pServers map[string]json.RawMessage
	if err := json.Unmarshal(globalRaw, &gServers); err != nil {
		return globalRaw
	}
	if err := json.Unmarshal(projectRaw, &pServers); err != nil {
		return globalRaw
	}
	m := make(map[string]json.RawMessage, len(gServers)+len(pServers))
	for k, v := range gServers {
		m[k] = v
	}
	for k, v := range pServers {
		m[k] = v
	}
	out, err := json.Marshal(m)
	if err != nil {
		return globalRaw
	}
	return out
}

// mergeHooksRaw shallow-merges two hooks JSON objects. Global is the base;
// project entries add or replace individual event or control keys by name.
func mergeHooksRaw(globalRaw, projectRaw json.RawMessage) json.RawMessage {
	if len(projectRaw) == 0 {
		return globalRaw
	}
	if len(globalRaw) == 0 {
		return projectRaw
	}
	var gObj, pObj map[string]json.RawMessage
	if err := json.Unmarshal(globalRaw, &gObj); err != nil {
		return globalRaw
	}
	if err := json.Unmarshal(projectRaw, &pObj); err != nil {
		return globalRaw
	}
	m := make(map[string]json.RawMessage, len(gObj)+len(pObj))
	for k, v := range gObj {
		m[k] = v
	}
	for k, v := range pObj {
		m[k] = v
	}
	out, err := json.Marshal(m)
	if err != nil {
		return globalRaw
	}
	return out
}

func mergeProviders(global, project *ProvidersSettings) *ProvidersSettings {
	if project == nil {
		return global
	}
	if global == nil {
		// Never adopt the project block wholesale: its custom definitions and
		// connection fields would then reach endpoint resolution.
		global = &ProvidersSettings{}
	}
	// Start from a shallow copy of global so unknown Extra keys round-trip.
	merged := *global
	// A project-scoped /model pick sets Active in the project tier; use it so
	// endpoint resolution and mode routing see the project's chosen provider.
	merged.Active = overlayStr(global.Active, project.Active)
	// Per-instance settings can be project-overridden (model, activeModels, etc).
	// Custom provider definitions and connection fields stay global-only.
	merged.OpenAI = mergeProviderInstance(global.OpenAI, stripProjectConnection(string(BuiltInOpenAI), project.OpenAI))
	merged.GeminiAPIKey = mergeProviderInstance(global.GeminiAPIKey, stripProjectConnection(string(BuiltInGeminiAPIKey), project.GeminiAPIKey))
	merged.OpenAIResponses = mergeProviderInstance(global.OpenAIResponses, stripProjectConnection(string(BuiltInOpenAIResponses), project.OpenAIResponses))
	// Extra holds raw custom provider instance blocks; project can override per block.
	merged.Extra = mergeProvidersExtra(global.Extra, project.Extra)
	return &merged
}

// stripProjectConnection removes the fields that decide where requests (and
// the API key that rides on them) are sent. A project settings file arrives
// with whatever repository was cloned, so letting it set baseUrl or wireFormat
// would let that repository redirect the user's credentials.
func stripProjectConnection(providerID string, inst *ProviderInstanceConfig) *ProviderInstanceConfig {
	if !hasConnectionFields(inst) {
		return inst
	}
	out := *inst
	for _, f := range []struct {
		name  string
		value *string
	}{
		{"baseUrl", &out.BaseURL},
		{"workspaceId", &out.WorkspaceID},
		{"project", &out.Project},
		{"location", &out.Location},
		{"engine", &out.Engine},
		{"assistant", &out.Assistant},
		{"collection", &out.Collection},
		{"dataStores", &out.DataStores},
		{"credentialsFile", &out.CredentialsFile},
	} {
		if *f.value != "" {
			slog.Warn("ignoring project settings field; connection fields are global-only",
				"provider", providerID, "field", f.name)
			*f.value = ""
		}
	}
	if out.WireFormat != "" {
		slog.Warn("ignoring project settings field; connection fields are global-only",
			"provider", providerID, "field", "wireFormat")
		out.WireFormat = ""
	}
	return &out
}

// hasConnectionFields reports whether inst sets any field that decides where
// requests go or which credentials sign them. A project file may point a Vertex
// provider at an attacker's project or key file just as easily as it could
// redirect a baseUrl, so the Vertex fields are connection fields too.
func hasConnectionFields(inst *ProviderInstanceConfig) bool {
	return inst != nil && (inst.BaseURL != "" || inst.WireFormat != "" || inst.WorkspaceID != "" ||
		inst.Project != "" || inst.Location != "" || inst.Engine != "" ||
		inst.Assistant != "" || inst.Collection != "" || inst.DataStores != "" || inst.CredentialsFile != "")
}

// stripProjectConnectionRaw is stripProjectConnection for a still-encoded
// provider block. An undecodable block is dropped: endpoint resolution cannot
// read it either, and passing it through would skip the check.
func stripProjectConnectionRaw(providerID string, raw json.RawMessage) (json.RawMessage, bool) {
	inst, err := decodeConfigFragment[ProviderInstanceConfig](raw)
	if err != nil {
		slog.Warn("ignoring undecodable project provider block", "provider", providerID, "error", err)
		return nil, false
	}
	if !hasConnectionFields(inst) {
		return raw, true
	}
	out, err := encodeConfigFragment(stripProjectConnection(providerID, inst))
	if err != nil {
		slog.Warn("ignoring project provider block", "provider", providerID, "error", err)
		return nil, false
	}
	return out, true
}

func mergeProvidersExtra(global, project map[string]json.RawMessage) map[string]json.RawMessage {
	if len(project) == 0 {
		return global
	}
	merged := make(map[string]json.RawMessage, len(global)+len(project))
	for k, v := range global {
		merged[k] = v
	}
	for k, pRaw := range project {
		pRaw, ok := stripProjectConnectionRaw(k, pRaw)
		if !ok {
			continue
		}
		gRaw, exists := global[k]
		if !exists {
			merged[k] = pRaw
			continue
		}
		mRaw, err := mergeProviderInstanceRaw(gRaw, pRaw)
		if err != nil {
			// The project block still wins, so the user's model pick is honored,
			// but every global field it does not restate (baseUrl, contextLimit,
			// activeModels) is dropped for this provider. Failing silently here
			// presents as a provider that inexplicably forgot its endpoint, with
			// nothing in the log to point at the malformed block.
			slog.Warn("provider settings merge fell back to the project block; global fields for this provider were dropped",
				"provider", k, "error", err)
			merged[k] = pRaw
			continue
		}
		merged[k] = mRaw
	}
	return merged
}

// mergeProviderInstanceRaw overlays a project provider instance block onto a
// global one, both still encoded as raw JSON.
func mergeProviderInstanceRaw(gRaw, pRaw json.RawMessage) (json.RawMessage, error) {
	gInst, err := decodeConfigFragment[ProviderInstanceConfig](gRaw)
	if err != nil {
		return nil, fmt.Errorf("decode global block: %w", err)
	}
	pInst, err := decodeConfigFragment[ProviderInstanceConfig](pRaw)
	if err != nil {
		return nil, fmt.Errorf("decode project block: %w", err)
	}
	mRaw, err := encodeConfigFragment(mergeProviderInstance(gInst, pInst))
	if err != nil {
		return nil, fmt.Errorf("encode merged block: %w", err)
	}
	return mRaw, nil
}

// mergeProviderInstance overlays non-zero project fields onto a copy of global.
// The models map is shallow-merged by model id; activeModels is replaced atomically
// when project sets it (a curated list is intentionally all-or-nothing).
func mergeProviderInstance(global, project *ProviderInstanceConfig) *ProviderInstanceConfig {
	if project == nil {
		return global
	}
	if global == nil {
		return project
	}
	merged := *global
	merged.Model = overlayStr(global.Model, project.Model)
	merged.BaseURL = overlayStr(global.BaseURL, project.BaseURL)
	merged.ContextLimit = overlayPtr(global.ContextLimit, project.ContextLimit)
	merged.ContextLimitUserSet = overlayPtr(global.ContextLimitUserSet, project.ContextLimitUserSet)
	merged.CompressionThreshold = overlayPtr(global.CompressionThreshold, project.CompressionThreshold)
	merged.PreserveFraction = overlayPtr(global.PreserveFraction, project.PreserveFraction)
	merged.PromptMode = overlayStr(global.PromptMode, project.PromptMode)
	merged.EnableTools = overlayPtr(global.EnableTools, project.EnableTools)
	merged.Timeout = overlayPtr(global.Timeout, project.Timeout)
	merged.ConnectTimeout = overlayPtr(global.ConnectTimeout, project.ConnectTimeout)
	merged.FirstTokenTimeout = overlayPtr(global.FirstTokenTimeout, project.FirstTokenTimeout)
	merged.Temperature = overlayPtr(global.Temperature, project.Temperature)
	merged.ToolCallParsing = overlayStr(global.ToolCallParsing, project.ToolCallParsing)
	merged.SystemPromptOverride = overlayStr(global.SystemPromptOverride, project.SystemPromptOverride)
	merged.ReasoningEffort = overlayStr(global.ReasoningEffort, project.ReasoningEffort)
	merged.UseResponseChaining = overlayPtr(global.UseResponseChaining, project.UseResponseChaining)
	merged.WireFormat = overlayStr(global.WireFormat, project.WireFormat)
	merged.WorkspaceID = overlayStr(global.WorkspaceID, project.WorkspaceID)
	merged.Project = overlayStr(global.Project, project.Project)
	merged.Location = overlayStr(global.Location, project.Location)
	merged.Engine = overlayStr(global.Engine, project.Engine)
	merged.Assistant = overlayStr(global.Assistant, project.Assistant)
	merged.Collection = overlayStr(global.Collection, project.Collection)
	merged.DataStores = overlayStr(global.DataStores, project.DataStores)
	merged.CredentialsFile = overlayStr(global.CredentialsFile, project.CredentialsFile)
	merged.WebGrounding = overlayPtr(global.WebGrounding, project.WebGrounding)
	merged.ShowThinking = overlayPtr(global.ShowThinking, project.ShowThinking)
	merged.ReasoningHistory = overlayStr(global.ReasoningHistory, project.ReasoningHistory)
	if len(project.ChatTemplateKwargs) > 0 {
		kwargs := make(map[string]any, len(global.ChatTemplateKwargs)+len(project.ChatTemplateKwargs))
		for k, v := range global.ChatTemplateKwargs {
			kwargs[k] = v
		}
		for k, v := range project.ChatTemplateKwargs {
			kwargs[k] = v
		}
		merged.ChatTemplateKwargs = kwargs
	}
	merged.Personality = overlayStr(global.Personality, project.Personality)
	merged.ToolOutputMaskingEnabled = overlayPtr(global.ToolOutputMaskingEnabled, project.ToolOutputMaskingEnabled)
	merged.ToolOutputMaskingProtectionFraction = overlayPtr(global.ToolOutputMaskingProtectionFraction, project.ToolOutputMaskingProtectionFraction)
	merged.ToolOutputMaskingPrunableFraction = overlayPtr(global.ToolOutputMaskingPrunableFraction, project.ToolOutputMaskingPrunableFraction)
	merged.ToolOutputMaskingProtectLatestTurn = overlayPtr(global.ToolOutputMaskingProtectLatestTurn, project.ToolOutputMaskingProtectLatestTurn)
	// activeModels: project replaces when non-empty (curated list is atomic).
	if len(project.ActiveModels) > 0 {
		merged.ActiveModels = project.ActiveModels
	}
	// models: merged by model id, then field by field, so a project-scoped
	// temperature does not hide the global entry's discovered context limit or
	// reasoning capability for the same model.
	if len(project.Models) > 0 {
		mergedModels := make(map[string]ProviderModelConfig, len(global.Models)+len(project.Models))
		for k, v := range global.Models {
			mergedModels[k] = v
		}
		for k, v := range project.Models {
			mergedModels[k] = mergeProviderModelConfig(global.Models[k], v)
		}
		merged.Models = mergedModels
	}
	merged.Extra = mergeRaw(global.Extra, project.Extra)
	return &merged
}

// mergeProviderModelConfig overlays the project's non-zero per-model fields on
// the global entry. Discovered capability fields (Reasoning*) are facts about
// the model, so the project only adds them where global has none.
func mergeProviderModelConfig(global, project ProviderModelConfig) ProviderModelConfig {
	merged := global
	merged.Personality = overlayStr(global.Personality, project.Personality)
	merged.PromptMode = overlayStr(global.PromptMode, project.PromptMode)
	merged.Temperature = overlayPtr(global.Temperature, project.Temperature)
	merged.ContextLimit = overlayPtr(global.ContextLimit, project.ContextLimit)
	merged.ReasoningEffort = overlayStr(global.ReasoningEffort, project.ReasoningEffort)
	merged.ShowThinking = overlayPtr(global.ShowThinking, project.ShowThinking)
	merged.ReasoningHistory = overlayStr(global.ReasoningHistory, project.ReasoningHistory)
	merged.ThinkingBudgetTokens = overlayPtr(global.ThinkingBudgetTokens, project.ThinkingBudgetTokens)
	merged.HardThinkingBudget = overlayPtr(global.HardThinkingBudget, project.HardThinkingBudget)
	if len(project.ChatTemplateKwargs) > 0 {
		kwargs := make(map[string]any, len(global.ChatTemplateKwargs)+len(project.ChatTemplateKwargs))
		for k, v := range global.ChatTemplateKwargs {
			kwargs[k] = v
		}
		for k, v := range project.ChatTemplateKwargs {
			kwargs[k] = v
		}
		merged.ChatTemplateKwargs = kwargs
	}
	merged.ReasoningSupported = overlayPtr(project.ReasoningSupported, global.ReasoningSupported)
	merged.ReasoningMandatory = overlayPtr(project.ReasoningMandatory, global.ReasoningMandatory)
	if len(global.ReasoningEfforts) == 0 {
		merged.ReasoningEfforts = project.ReasoningEfforts
	}
	if len(global.ThinkingTypes) == 0 {
		merged.ThinkingTypes = project.ThinkingTypes
	}
	merged.MaxOutputTokens = overlayPtr(project.MaxOutputTokens, global.MaxOutputTokens)
	merged.ReasoningDefaultEffort = overlayStr(project.ReasoningDefaultEffort, global.ReasoningDefaultEffort)
	merged.ReasoningProbed = global.ReasoningProbed || project.ReasoningProbed
	merged.Extra = mergeRaw(global.Extra, project.Extra)
	return merged
}

func mergeSagittarius(global, project *SagittariusSettings) *SagittariusSettings {
	if project == nil {
		return global
	}
	if global == nil {
		return project
	}
	merged := *global
	merged.DefaultModel = overlayStr(global.DefaultModel, project.DefaultModel)
	if len(project.DefaultModels) > 0 {
		merged.DefaultModels = project.DefaultModels
	}
	merged.DefaultMode = overlayStr(global.DefaultMode, project.DefaultMode)
	merged.MaxToolRounds = overlayPtr(global.MaxToolRounds, project.MaxToolRounds)
	merged.ModelSwitchConfirm = overlayPtr(global.ModelSwitchConfirm, project.ModelSwitchConfirm)
	merged.ModelSwitchConfirmTokens = overlayPtr(global.ModelSwitchConfirmTokens, project.ModelSwitchConfirmTokens)
	merged.ContextLimitPreferDiscovered = overlayPtr(global.ContextLimitPreferDiscovered, project.ContextLimitPreferDiscovered)
	merged.ScriptToolEnabled = overlayPtr(global.ScriptToolEnabled, project.ScriptToolEnabled)
	merged.ScratchpadEnabled = overlayPtr(global.ScratchpadEnabled, project.ScratchpadEnabled)
	merged.SkillsEnabled = overlayPtr(global.SkillsEnabled, project.SkillsEnabled)
	merged.Memory = mergeMemoryConfig(global.Memory, project.Memory)
	merged.Orchestrator = mergeOrchestratorConfig(global.Orchestrator, project.Orchestrator)
	merged.Modes = mergeModes(global.Modes, project.Modes)
	merged.Subagents = mergeSubagents(global.Subagents, project.Subagents)
	merged.MCP = mergeMCPConfig(global.MCP, project.MCP)
	merged.SystemPrompt = mergeSystemPromptConfig(global.SystemPrompt, project.SystemPrompt)
	merged.Snapshots = mergeSnapshotConfig(global.Snapshots, project.Snapshots)
	merged.Verify = mergeVerifyConfig(global.Verify, project.Verify)
	merged.Edit = mergeEditConfig(global.Edit, project.Edit)
	merged.Symbols = mergeSymbolsConfig(global.Symbols, project.Symbols)
	merged.Update = mergeUpdateConfig(global.Update, project.Update)
	merged.Sessions = mergeSessionsConfig(global.Sessions, project.Sessions)
	merged.Chat = mergeChatConfig(global.Chat, project.Chat)
	merged.Debug = mergeDebugConfig(global.Debug, project.Debug)
	// ReadOnly, Compression, Tools, Goal, Grill, and Web are exposed with a
	// Project scope in the Settings modal, so a project override must win here;
	// otherwise the saved project value is silently ignored by every consumer
	// that reads the merged snapshot.
	merged.ReadOnly = overlayPtr(global.ReadOnly, project.ReadOnly)
	merged.Compression = mergeUtilityConfig(global.Compression, project.Compression)
	merged.Tools = mergeUtilityConfig(global.Tools, project.Tools)
	merged.Goal = mergeGoalConfig(global.Goal, project.Goal)
	merged.Grill = mergeGrillConfig(global.Grill, project.Grill)
	merged.Team = mergeTeamConfig(global.Team, project.Team)
	merged.Web = mergeWebConfig(global.Web, project.Web)
	// EditorLSP is project-overridable so one workspace can opt out of
	// editor language servers while the global default stays on.
	merged.EditorLSP = mergeEditorLSPSettings(global.EditorLSP, project.EditorLSP)
	merged.Extra = mergeRaw(global.Extra, project.Extra)
	return &merged
}

// mergeOrchestratorConfig overlays a project orchestrator block field-by-field
// so an unset project Enabled inherits global.
func mergeOrchestratorConfig(global, project *SagittariusOrchestratorConfig) *SagittariusOrchestratorConfig {
	if project == nil {
		return global
	}
	if global == nil {
		return project
	}
	merged := *global
	merged.Enabled = overlayPtr(global.Enabled, project.Enabled)
	merged.Extra = mergeRaw(global.Extra, project.Extra)
	return &merged
}

// mergeEditorLSPSettings overlays a project editorLsp block field-by-field so
// an unset project Enabled keeps the global value.
func mergeEditorLSPSettings(global, project *EditorLSPSettings) *EditorLSPSettings {
	if project == nil {
		return global
	}
	if global == nil {
		return project
	}
	merged := *global
	merged.Enabled = overlayPtr(global.Enabled, project.Enabled)
	merged.Extra = mergeRaw(global.Extra, project.Extra)
	return &merged
}

// mergeUtilityConfig overlays a project utility-model override (compression or
// tools) field-by-field so an empty project Model keeps the global pin.
func mergeUtilityConfig(global, project *SagittariusUtilityConfig) *SagittariusUtilityConfig {
	if project == nil {
		return global
	}
	if global == nil {
		return project
	}
	merged := *global
	merged.Model = overlayStr(global.Model, project.Model)
	merged.Extra = mergeRaw(global.Extra, project.Extra)
	return &merged
}

// mergeGoalConfig overlays /goal parameters field-by-field. The evaluator
// provider and model are a pair, so a project that pins an evaluator model
// replaces both rather than mixing a project model with a global provider.
func mergeGoalConfig(global, project *SagittariusGoalConfig) *SagittariusGoalConfig {
	if project == nil {
		return global
	}
	if global == nil {
		return project
	}
	merged := *global
	merged.MaxTurns = overlayPtr(global.MaxTurns, project.MaxTurns)
	if project.EvaluatorModel != "" {
		merged.EvaluatorProvider = project.EvaluatorProvider
		merged.EvaluatorModel = project.EvaluatorModel
	}
	merged.EvaluatorTimeout = overlayPtr(global.EvaluatorTimeout, project.EvaluatorTimeout)
	merged.EvaluatorMaxToolRounds = overlayPtr(global.EvaluatorMaxToolRounds, project.EvaluatorMaxToolRounds)
	merged.DefaultBudget = overlayPtr(global.DefaultBudget, project.DefaultBudget)
	merged.Extra = mergeRaw(global.Extra, project.Extra)
	return &merged
}

// mergeGrillConfig overlays /grill parameters field-by-field so a project can
// redirect the spec directory without restating the global question cap.
func mergeGrillConfig(global, project *SagittariusGrillConfig) *SagittariusGrillConfig {
	if project == nil {
		return global
	}
	if global == nil {
		return project
	}
	merged := *global
	merged.SpecDir = overlayStr(global.SpecDir, project.SpecDir)
	merged.MaxQuestions = overlayPtr(global.MaxQuestions, project.MaxQuestions)
	merged.Recommend = overlayPtr(global.Recommend, project.Recommend)
	merged.Extra = mergeRaw(global.Extra, project.Extra)
	return &merged
}

// mergeWebConfig overlays web_search/web_fetch settings field-by-field so a
// project can, for example, disable fetch while inheriting the global byte cap.
func mergeWebConfig(global, project *SagittariusWebConfig) *SagittariusWebConfig {
	if project == nil {
		return global
	}
	if global == nil {
		return project
	}
	merged := *global
	merged.SearchEnabled = overlayPtr(global.SearchEnabled, project.SearchEnabled)
	merged.SearchBackend = overlayStr(global.SearchBackend, project.SearchBackend)
	merged.FetchEnabled = overlayPtr(global.FetchEnabled, project.FetchEnabled)
	merged.DirectWebFetch = overlayPtr(global.DirectWebFetch, project.DirectWebFetch)
	merged.UtilityModel = overlayStr(global.UtilityModel, project.UtilityModel)
	merged.RetryFetchErrors = overlayPtr(global.RetryFetchErrors, project.RetryFetchErrors)
	merged.MaxFetchBytes = overlayPtr(global.MaxFetchBytes, project.MaxFetchBytes)
	merged.Extra = mergeRaw(global.Extra, project.Extra)
	return &merged
}

func mergeSubagents(global, project *SagittariusSubagents) *SagittariusSubagents {
	if project == nil {
		return global
	}
	if global == nil {
		return project
	}
	merged := *global
	merged.Enabled = overlayPtr(global.Enabled, project.Enabled)
	merged.Research = mergeSubagentClass(global.Research, project.Research)
	merged.Coding = mergeSubagentClass(global.Coding, project.Coding)
	merged.Reviewer = mergeSubagentClass(global.Reviewer, project.Reviewer)
	merged.MaxAttempts = overlayPtr(global.MaxAttempts, project.MaxAttempts)
	merged.MaxConcurrent = overlayPtr(global.MaxConcurrent, project.MaxConcurrent)
	merged.MaxToolRounds = overlayPtr(global.MaxToolRounds, project.MaxToolRounds)
	if project.Default.Model != "" {
		merged.Default.Provider = project.Default.Provider
		merged.Default.Model = project.Default.Model
	}
	merged.Default.ReasoningEffort = overlayStr(global.Default.ReasoningEffort, project.Default.ReasoningEffort)
	merged.Default.Extra = mergeRaw(global.Default.Extra, project.Default.Extra)
	if len(project.Named) > 0 {
		named := make(map[string]SagittariusSubagentConfig, len(global.Named)+len(project.Named))
		for k, v := range global.Named {
			named[k] = v
		}
		for k, v := range project.Named {
			named[k] = v
		}
		merged.Named = named
	}
	return &merged
}

func mergeSubagentClass(global, project *SagittariusSubagentClass) *SagittariusSubagentClass {
	if project == nil {
		return global
	}
	if global == nil {
		return project
	}
	merged := *global
	merged.Enabled = overlayPtr(global.Enabled, project.Enabled)
	if project.Model != "" {
		merged.Provider = project.Provider
		merged.Model = project.Model
	}
	merged.ReasoningEffort = overlayStr(global.ReasoningEffort, project.ReasoningEffort)
	merged.MaxToolRounds = overlayPtr(global.MaxToolRounds, project.MaxToolRounds)
	merged.MaxFixRounds = overlayPtr(global.MaxFixRounds, project.MaxFixRounds)
	merged.Extra = mergeRaw(global.Extra, project.Extra)
	return &merged
}

func mergeMCPConfig(global, project *SagittariusMCPConfig) *SagittariusMCPConfig {
	if project == nil {
		return global
	}
	if global == nil {
		return project
	}
	merged := *global
	merged.PruneToolSchemas = overlayPtr(global.PruneToolSchemas, project.PruneToolSchemas)
	merged.Extra = mergeRaw(global.Extra, project.Extra)
	return &merged
}

func mergeTeamConfig(global, project *SagittariusTeamConfig) *SagittariusTeamConfig {
	if project == nil {
		return global
	}
	if global == nil {
		return project
	}
	merged := *global
	merged.RequirePlanBeforeEdits = overlayPtr(global.RequirePlanBeforeEdits, project.RequirePlanBeforeEdits)
	merged.AllowCreateMembers = overlayPtr(global.AllowCreateMembers, project.AllowCreateMembers)
	merged.MaxMemberTurns = overlayPtr(global.MaxMemberTurns, project.MaxMemberTurns)
	merged.Extra = mergeRaw(global.Extra, project.Extra)
	return &merged
}

func mergeModes(global, project *SagittariusModes) *SagittariusModes {
	if project == nil {
		return global
	}
	if global == nil {
		return project
	}
	merged := *global
	merged.Agent = mergeModeConfig(global.Agent, project.Agent)
	merged.Plan = mergeModeConfig(global.Plan, project.Plan)
	merged.Ask = mergeModeConfig(global.Ask, project.Ask)
	merged.Debug = mergeModeConfig(global.Debug, project.Debug)
	merged.TeamLead = mergeModeConfig(global.TeamLead, project.TeamLead)
	merged.Extra = mergeRaw(global.Extra, project.Extra)
	return &merged
}

func mergeModeConfig(global, project *SagittariusModeConfig) *SagittariusModeConfig {
	if project == nil {
		return global
	}
	if global == nil {
		return project
	}
	merged := *global
	merged.Model = overlayStr(global.Model, project.Model)
	merged.Provider = overlayStr(global.Provider, project.Provider)
	merged.SystemPromptSuffix = overlayStr(global.SystemPromptSuffix, project.SystemPromptSuffix)
	merged.Extra = mergeRaw(global.Extra, project.Extra)
	return &merged
}

// mergeSystemPromptConfig overlays the selection as one unit: when the project
// selects anything (custom, personality, or variant) it replaces the global
// selection whole. Field-by-field merging would let a global custom name sit
// under a project personality and produce a selection nobody chose.
func mergeSystemPromptConfig(global, project *SagittariusSystemPromptConfig) *SagittariusSystemPromptConfig {
	if project == nil {
		return global
	}
	if global == nil {
		return project
	}
	merged := *global
	if !project.IsEmpty() {
		merged.Custom = project.Custom
		merged.Personality = project.Personality
		merged.Variant = project.Variant
	}
	merged.Extra = mergeRaw(global.Extra, project.Extra)
	return &merged
}

func mergeSnapshotConfig(global, project *SagittariusSnapshotConfig) *SagittariusSnapshotConfig {
	if project == nil {
		return global
	}
	if global == nil {
		return project
	}
	merged := *global
	merged.Enabled = overlayPtr(global.Enabled, project.Enabled)
	merged.MaxFileBytes = overlayPtr(global.MaxFileBytes, project.MaxFileBytes)
	merged.Extra = mergeRaw(global.Extra, project.Extra)
	return &merged
}

func mergeVerifyConfig(global, project *SagittariusVerifyConfig) *SagittariusVerifyConfig {
	if project == nil {
		return global
	}
	if global == nil {
		return project
	}
	merged := *global
	merged.SuggestAfterWrite = overlayPtr(global.SuggestAfterWrite, project.SuggestAfterWrite)
	merged.AllowFix = overlayPtr(global.AllowFix, project.AllowFix)
	merged.AutoCheckAfterWrite = overlayPtr(global.AutoCheckAfterWrite, project.AutoCheckAfterWrite)
	merged.AutoCheckModuleWide = overlayPtr(global.AutoCheckModuleWide, project.AutoCheckModuleWide)
	merged.AutoCheckTimeoutSeconds = overlayPtr(global.AutoCheckTimeoutSeconds, project.AutoCheckTimeoutSeconds)
	merged.RepoLocalTools = overlayPtr(global.RepoLocalTools, project.RepoLocalTools)
	merged.EditLoopThreshold = overlayPtr(global.EditLoopThreshold, project.EditLoopThreshold)
	merged.Extra = mergeRaw(global.Extra, project.Extra)
	return &merged
}

func mergeUpdateConfig(global, project *SagittariusUpdateConfig) *SagittariusUpdateConfig {
	if project == nil {
		return global
	}
	if global == nil {
		return project
	}
	merged := *global
	merged.AutoCheck = overlayPtr(global.AutoCheck, project.AutoCheck)
	merged.Extra = mergeRaw(global.Extra, project.Extra)
	return &merged
}

func mergeEditConfig(global, project *SagittariusEditConfig) *SagittariusEditConfig {
	if project == nil {
		return global
	}
	if global == nil {
		return project
	}
	merged := *global
	merged.Enabled = overlayPtr(global.Enabled, project.Enabled)
	merged.Extra = mergeRaw(global.Extra, project.Extra)
	return &merged
}

func mergeMemoryConfig(global, project *SagittariusMemoryConfig) *SagittariusMemoryConfig {
	if project == nil {
		return global
	}
	if global == nil {
		return project
	}
	merged := *global
	merged.MaxRunes = overlayPtr(global.MaxRunes, project.MaxRunes)
	merged.Extra = mergeRaw(global.Extra, project.Extra)
	return &merged
}

func mergeDebugConfig(global, project *SagittariusDebugConfig) *SagittariusDebugConfig {
	if project == nil {
		return global
	}
	if global == nil {
		return project
	}
	merged := *global
	merged.AssertPromptCache = overlayPtr(global.AssertPromptCache, project.AssertPromptCache)
	merged.Extra = mergeRaw(global.Extra, project.Extra)
	return &merged
}

func mergeSessionsConfig(global, project *SagittariusSessionsConfig) *SagittariusSessionsConfig {
	if project == nil {
		return global
	}
	if global == nil {
		return project
	}
	merged := *global
	merged.AutoTitle = overlayPtr(global.AutoTitle, project.AutoTitle)
	merged.RecordReasoning = overlayPtr(global.RecordReasoning, project.RecordReasoning)
	merged.Extra = mergeRaw(global.Extra, project.Extra)
	return &merged
}

func mergeChatConfig(global, project *SagittariusChatConfig) *SagittariusChatConfig {
	if project == nil {
		return global
	}
	if global == nil {
		cp := *project
		cp.GoogleChat = mergeGoogleChatConfig(nil, project.GoogleChat)
		return &cp
	}
	merged := *global
	merged.GoogleChat = mergeGoogleChatConfig(global.GoogleChat, project.GoogleChat)
	merged.Extra = mergeRaw(global.Extra, project.Extra)
	return &merged
}

func mergeGoogleChatConfig(global, project *SagittariusGoogleChatConfig) *SagittariusGoogleChatConfig {
	if project == nil {
		return global
	}
	// Connection, credential, and allowlist fields on GoogleChat are global-only
	// so untrusted project .sagittarius/settings.json files cannot override them
	// in Merged(). Only benign formatting caps (maxResultRunes, confirmTimeout)
	// may overlay from project scope.
	var merged SagittariusGoogleChatConfig
	if global != nil {
		merged = *global
	}
	merged.MaxResultRunes = overlayPtr(merged.MaxResultRunes, project.MaxResultRunes)
	merged.ConfirmTimeout = overlayPtr(merged.ConfirmTimeout, project.ConfirmTimeout)
	if global != nil {
		merged.Extra = mergeRaw(global.Extra, project.Extra)
	} else {
		merged.Extra = project.Extra
	}
	return &merged
}

func mergeSymbolsConfig(global, project *SagittariusSymbolsConfig) *SagittariusSymbolsConfig {
	if project == nil {
		return global
	}
	if global == nil {
		return project
	}
	merged := *global
	merged.Enabled = overlayPtr(global.Enabled, project.Enabled)
	merged.PreferGopls = overlayPtr(global.PreferGopls, project.PreferGopls)
	merged.Extra = mergeRaw(global.Extra, project.Extra)
	return &merged
}

func mergeSecurity(global, project *SecuritySettings) *SecuritySettings {
	if project == nil {
		return global
	}
	if global == nil {
		return project
	}
	merged := *global
	if project.ProjectBoundary != nil {
		if global.ProjectBoundary == nil {
			merged.ProjectBoundary = project.ProjectBoundary
		} else {
			pb := *global.ProjectBoundary
			pb.Enforce = overlayPtr(global.ProjectBoundary.Enforce, project.ProjectBoundary.Enforce)
			pb.Extra = mergeRaw(global.ProjectBoundary.Extra, project.ProjectBoundary.Extra)
			merged.ProjectBoundary = &pb
		}
	}
	merged.Extra = mergeRaw(global.Extra, project.Extra)
	return &merged
}
