package agent

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/internal/ui/settingsdialog"
)

// ReboundProject identifies a workspace whose project directory name changed
// during a global paths.projectDir migration so multi-session hosts (such as
// the daemon) can rebind open ProjectStores in StoreRegistry.
type ReboundProject struct {
	WorkspaceKey string
	WorkDir      string
	ProjectDir   string
}

// SettingWriteResult describes the committed outcome of a scoped settings
// write or clear, including any user-facing migration notice and restart flag.
type SettingWriteResult struct {
	Version         uint64
	Notice          string
	RestartRequired bool
	ReboundProjects []ReboundProject
}

// ListScopedSettings returns the curated settings rows for scope on docs,
// populating secret status synchronously when ctx allows.
func ListScopedSettings(ctx context.Context, docs *config.Documents, scope config.SettingScope) []settingsdialog.SettingEntry {
	rows := listSettings(docs, scope)
	for i := range rows {
		if rows[i].Kind == settingsdialog.KindSecret && rows[i].Key == braveAPIKeySetting {
			st, err := credentials.BraveAPIKeyStatus(ctx)
			rows[i].StatusText = describeBraveKey(st, err)
		}
	}
	return rows
}

// ApplyScopedSetting writes a single setting (or write-only secret) to scope on
// docs with optional optimistic version check ifVersion (0 skips check),
// returning the updated scope version.
func ApplyScopedSetting(ctx context.Context, docs *config.Documents, scope config.SettingScope, ifVersion uint64, key, value string) (uint64, error) {
	res, err := ApplyScopedSettingWithResult(ctx, docs, scope, ifVersion, key, value)
	if err != nil {
		return 0, err
	}
	return res.Version, nil
}

// ApplyScopedSettingWithResult writes a single setting (or write-only secret)
// to scope on docs with optional optimistic version check ifVersion, returning
// the updated version together with any migration notice or restart hint.
func ApplyScopedSettingWithResult(ctx context.Context, docs *config.Documents, scope config.SettingScope, ifVersion uint64, key, value string) (SettingWriteResult, error) {
	if key == braveAPIKeySetting {
		if err := credentials.SetBraveAPIKey(ctx, value); err != nil {
			return SettingWriteResult{}, err
		}
		if docs != nil {
			return SettingWriteResult{Version: docs.GlobalVersion()}, nil
		}
		return SettingWriteResult{}, nil
	}
	if docs == nil {
		return SettingWriteResult{}, fmt.Errorf("settings not loaded")
	}
	if key == config.GlobalDirSettingKey {
		if scope != config.ScopeGlobal {
			return SettingWriteResult{}, fmt.Errorf("setting %q is global-only and cannot be set in project settings", key)
		}
		return applyGlobalDirSetting(docs, ifVersion, value, false)
	}
	if key == config.ProjectDirSettingKey {
		return applyProjectDirSetting(docs, scope, ifVersion, value, false)
	}
	switch scope {
	case config.ScopeGlobal:
		if err := docs.MutateGlobalIfVersion(ifVersion, func(target *config.Settings) error {
			return applySettingValue(target, key, value)
		}); err != nil {
			return SettingWriteResult{}, err
		}
		return SettingWriteResult{Version: docs.GlobalVersion()}, nil
	case config.ScopeProject:
		if config.IsGlobalOnlySettingKey(key) {
			return SettingWriteResult{}, fmt.Errorf("setting %q is global-only and cannot be set in project settings", key)
		}
		if err := docs.MutateProjectIfVersion(ifVersion, func(project, _ *config.Settings) error {
			return applySettingValue(project, key, value)
		}); err != nil {
			return SettingWriteResult{}, err
		}
		return SettingWriteResult{Version: docs.ProjectVersion()}, nil
	default:
		return SettingWriteResult{}, fmt.Errorf("unknown setting scope %d", scope)
	}
}

// ClearScopedSetting clears a single setting from scope on docs (or deletes a
// write-only secret) with optional optimistic version check ifVersion.
func ClearScopedSetting(ctx context.Context, docs *config.Documents, scope config.SettingScope, ifVersion uint64, key string) (uint64, error) {
	res, err := ClearScopedSettingWithResult(ctx, docs, scope, ifVersion, key)
	if err != nil {
		return 0, err
	}
	return res.Version, nil
}

// ClearScopedSettingWithResult clears a single setting from scope on docs (or
// deletes a write-only secret) with optional optimistic version check ifVersion,
// returning the updated version together with any migration notice or restart hint.
func ClearScopedSettingWithResult(ctx context.Context, docs *config.Documents, scope config.SettingScope, ifVersion uint64, key string) (SettingWriteResult, error) {
	if key == braveAPIKeySetting {
		if err := credentials.DeleteBraveAPIKey(ctx); err != nil {
			return SettingWriteResult{}, err
		}
		if docs != nil {
			return SettingWriteResult{Version: docs.GlobalVersion()}, nil
		}
		return SettingWriteResult{}, nil
	}
	if docs == nil {
		return SettingWriteResult{}, fmt.Errorf("settings not loaded")
	}
	if key == config.GlobalDirSettingKey {
		if scope != config.ScopeGlobal {
			return SettingWriteResult{}, fmt.Errorf("setting %q is global-only and cannot be cleared in project settings", key)
		}
		return applyGlobalDirSetting(docs, ifVersion, "", true)
	}
	if key == config.ProjectDirSettingKey {
		return applyProjectDirSetting(docs, scope, ifVersion, "", true)
	}
	switch scope {
	case config.ScopeGlobal:
		if err := docs.MutateGlobalIfVersion(ifVersion, func(target *config.Settings) error {
			return clearSettingValue(target, key)
		}); err != nil {
			return SettingWriteResult{}, err
		}
		return SettingWriteResult{Version: docs.GlobalVersion()}, nil
	case config.ScopeProject:
		if config.IsGlobalOnlySettingKey(key) {
			return SettingWriteResult{}, fmt.Errorf("setting %q is global-only and cannot be cleared in project settings", key)
		}
		if err := docs.MutateProjectIfVersion(ifVersion, func(project, _ *config.Settings) error {
			return clearSettingValue(project, key)
		}); err != nil {
			return SettingWriteResult{}, err
		}
		return SettingWriteResult{Version: docs.ProjectVersion()}, nil
	default:
		return SettingWriteResult{}, fmt.Errorf("unknown setting scope %d", scope)
	}
}

// afterPathMigrateHookForTesting is an optional test seam invoked between
// on-disk directory migration and the subsequent optimistic-concurrency
// settings commit so unit tests can deterministically inject mid-flight version
// conflicts and verify compensating disk rollback.
var afterPathMigrateHookForTesting func()

func applyGlobalDirSetting(docs *config.Documents, ifVersion uint64, value string, clearing bool) (SettingWriteResult, error) {
	var targetRaw string
	if !clearing {
		clean, err := config.ValidateGlobalDirOverride(value)
		if err != nil {
			return SettingWriteResult{}, err
		}
		targetRaw = clean
	}

	if ifVersion != 0 && docs.GlobalVersion() != 0 && docs.GlobalVersion() != ifVersion {
		return SettingWriteResult{}, fmt.Errorf("%w: have %d, got ifVersion %d", config.ErrSettingsConflict, docs.GlobalVersion(), ifVersion)
	}

	prevLoaderPath := docs.GlobalPath()
	canonicalDir, canonErr := config.CanonicalSagittariusDir()

	migRes, err := config.MigrateGlobalDir(targetRaw)
	if err != nil {
		return SettingWriteResult{}, err
	}

	if migRes.Changed {
		docs.SetGlobalLoaderPath(filepath.Join(migRes.NewDir, "settings.json"))
	}

	if hook := afterPathMigrateHookForTesting; hook != nil {
		hook()
	}

	isCanonical := clearing || targetRaw == "" || (canonErr == nil && sameLocalDirPath(migRes.NewDir, canonicalDir))

	if err := docs.MutateGlobalIfVersion(ifVersion, func(target *config.Settings) error {
		if isCanonical {
			return target.ClearGlobalDir()
		}
		return target.SetGlobalDir(migRes.NewDir)
	}); err != nil {
		if migRes.Changed {
			rollbackTarget := migRes.OldDir
			if canonErr == nil && sameLocalDirPath(migRes.OldDir, canonicalDir) {
				rollbackTarget = ""
			}
			if _, rbErr := config.MigrateGlobalDir(rollbackTarget); rbErr != nil {
				slog.Error("rollback global dir migration after settings write failure",
					"oldDir", migRes.OldDir, "newDir", migRes.NewDir, "error", rbErr)
			} else if prevLoaderPath != "" {
				docs.SetGlobalLoaderPath(prevLoaderPath)
			} else {
				docs.SetGlobalLoaderPath(filepath.Join(migRes.OldDir, "settings.json"))
			}
		}
		return SettingWriteResult{}, err
	}

	var notice string
	if migRes.Changed {
		oldDisp := config.FormatGlobalDirDisplay(migRes.OldDir)
		newDisp := config.FormatGlobalDirDisplay(migRes.NewDir)
		if isCanonical {
			notice = fmt.Sprintf("Moved global Sagittarius files back from %s to %s. Restart Sagittarius (and the daemon) so the daemon socket and log file switch to the restored folder.", oldDisp, newDisp)
		} else {
			notice = fmt.Sprintf("Moved global Sagittarius files from %s to %s. Restart Sagittarius (and the daemon) so the daemon socket and log file switch to the new folder.", oldDisp, newDisp)
		}
	}

	return SettingWriteResult{
		Version:         docs.GlobalVersion(),
		Notice:          notice,
		RestartRequired: migRes.Changed,
	}, nil
}

func applyProjectDirSetting(docs *config.Documents, scope config.SettingScope, ifVersion uint64, value string, clearing bool) (SettingWriteResult, error) {
	var cleanVal string
	if !clearing {
		var err error
		cleanVal, err = config.ValidateProjectDirName(value)
		if err != nil {
			return SettingWriteResult{}, err
		}
	}

	switch scope {
	case config.ScopeProject:
		return applyProjectDirProjectScope(docs, ifVersion, cleanVal, clearing)
	case config.ScopeGlobal:
		return applyProjectDirGlobalScope(docs, ifVersion, cleanVal, clearing)
	default:
		return SettingWriteResult{}, fmt.Errorf("unknown setting scope %d", scope)
	}
}

func applyProjectDirProjectScope(docs *config.Documents, ifVersion uint64, cleanVal string, clearing bool) (SettingWriteResult, error) {
	if !docs.ProjectAvailable() {
		return SettingWriteResult{}, fmt.Errorf("save project settings: %w", config.ErrNoProjectScope)
	}
	if ifVersion != 0 && docs.ProjectVersion() != 0 && docs.ProjectVersion() != ifVersion {
		return SettingWriteResult{}, fmt.Errorf("%w: have %d, got ifVersion %d", config.ErrSettingsConflict, docs.ProjectVersion(), ifVersion)
	}

	wsKey := docs.WorkspaceKey()
	wsRoot := docs.WorkDir()
	pfs := docs.ProjectFS()
	globalSnap := docs.GlobalSnapshot()
	var prevOverride string
	var hadPrevOverride bool
	if globalSnap != nil {
		prevOverride, hadPrevOverride = globalSnap.ProjectDirOverride(wsKey)
	}

	oldDir := config.ResolveProjectDirName(globalSnap, wsKey)
	newDir := cleanVal
	if clearing || newDir == "" {
		newDir = effectiveGlobalProjectDir(globalSnap)
	}

	migRes, err := config.MigrateProjectDir(wsRoot, oldDir, newDir, pfs)
	if err != nil {
		return SettingWriteResult{}, err
	}
	rollbackProjectDisk := func() {
		if !migRes.Changed {
			return
		}
		if _, rbErr := config.MigrateProjectDir(wsRoot, newDir, oldDir, pfs); rbErr != nil {
			slog.Error("rollback project dir migration after settings write failure",
				"root", wsRoot, "oldDir", oldDir, "newDir", newDir, "error", rbErr)
		}
	}

	if hook := afterPathMigrateHookForTesting; hook != nil {
		hook()
	}

	if ifVersion != 0 && docs.ProjectVersion() != 0 && docs.ProjectVersion() != ifVersion {
		rollbackProjectDisk()
		return SettingWriteResult{}, fmt.Errorf("%w: have %d, got ifVersion %d", config.ErrSettingsConflict, docs.ProjectVersion(), ifVersion)
	}

	// Per-project directory overrides are stored in GlobalStore so the repo
	// never needs a lingering .sagittarius/ directory to record its own rename.
	if err := docs.MutateGlobal(func(g *config.Settings) error {
		if clearing || cleanVal == "" {
			return g.ClearProjectDirOverride(wsKey)
		}
		return g.SetProjectDirOverride(wsKey, cleanVal)
	}); err != nil {
		rollbackProjectDisk()
		return SettingWriteResult{}, err
	}

	if err := docs.RebindProjectDir(newDir); err != nil {
		_ = docs.MutateGlobal(func(g *config.Settings) error {
			if hadPrevOverride {
				return g.SetProjectDirOverride(wsKey, prevOverride)
			}
			return g.ClearProjectDirOverride(wsKey)
		})
		rollbackProjectDisk()
		_ = docs.RebindProjectDir(oldDir)
		return SettingWriteResult{}, err
	}

	var notice string
	switch {
	case migRes.Changed && (clearing || cleanVal == ""):
		notice = fmt.Sprintf("Moved project directory back from %s to %s.", oldDir, newDir)
	case migRes.Changed:
		notice = fmt.Sprintf("Moved project directory from %s to %s.", oldDir, newDir)
	case oldDir != newDir && (clearing || cleanVal == ""):
		notice = fmt.Sprintf("Restored project directory to %s.", newDir)
	case oldDir != newDir:
		notice = fmt.Sprintf("Project directory set to %s.", newDir)
	}

	return SettingWriteResult{
		Version: docs.ProjectVersion(),
		Notice:  notice,
	}, nil
}

func applyProjectDirGlobalScope(docs *config.Documents, ifVersion uint64, cleanVal string, clearing bool) (SettingWriteResult, error) {
	if ifVersion != 0 && docs.GlobalVersion() != 0 && docs.GlobalVersion() != ifVersion {
		return SettingWriteResult{}, fmt.Errorf("%w: have %d, got ifVersion %d", config.ErrSettingsConflict, docs.GlobalVersion(), ifVersion)
	}

	globalSnap := docs.GlobalSnapshot()
	var prevGlobalProjectDir string
	if globalSnap != nil {
		prevGlobalProjectDir = strings.TrimSpace(globalSnap.GetPaths().ProjectDir)
	}
	oldGlobalDir := effectiveGlobalProjectDir(globalSnap)
	newGlobalDir := cleanVal
	if clearing || newGlobalDir == "" {
		newGlobalDir = config.SagittariusDir
	}

	migratedCount := 0
	skippedCount := 0
	activeNeedsRebind := false
	activeMigrated := false
	activeRoot := ""
	var migratedRoots []string
	var rebound []ReboundProject

	if oldGlobalDir != newGlobalDir {
		if docs.ProjectAvailable() {
			wsKey := docs.WorkspaceKey()
			if _, hasOverride := globalSnap.ProjectDirOverride(wsKey); !hasOverride {
				migRes, err := config.MigrateProjectDir(docs.WorkDir(), oldGlobalDir, newGlobalDir, docs.ProjectFS())
				if err != nil {
					return SettingWriteResult{}, err
				}
				activeNeedsRebind = true
				activeRoot = filepath.Clean(docs.WorkDir())
				if migRes.Changed {
					activeMigrated = true
					migratedCount++
				}
			}
		}

		projects, listErr := storage.ListProjects()
		if listErr != nil {
			slog.Warn("list registered projects for global projectDir migration", "error", listErr)
		} else if len(projects) > 0 {
			keys := make([]string, 0, len(projects))
			for k := range projects {
				keys = append(keys, k)
			}
			slices.Sort(keys)

			for _, projKey := range keys {
				if storage.IsRemoteWorkspaceKey(projKey) {
					continue
				}
				root := filepath.Clean(projKey)
				if activeRoot != "" && sameLocalDirPath(root, activeRoot) {
					continue
				}
				if _, hasOverride := globalSnap.ProjectDirOverride(projKey); hasOverride {
					continue
				}
				oldPath := config.ProjectSagittariusDirFor(root, oldGlobalDir)
				info, statErr := os.Stat(oldPath)
				if statErr != nil {
					if errors.Is(statErr, fs.ErrNotExist) {
						rebound = append(rebound, ReboundProject{
							WorkspaceKey: projKey,
							WorkDir:      root,
							ProjectDir:   newGlobalDir,
						})
						continue
					}
					slog.Warn("skip registered project during global projectDir migration",
						"root", root, "path", oldPath, "error", statErr)
					skippedCount++
					continue
				}
				if !info.IsDir() {
					slog.Warn("skip registered project during global projectDir migration: source is not a directory",
						"root", root, "path", oldPath)
					skippedCount++
					continue
				}
				migRes, mErr := config.MigrateProjectDir(root, oldGlobalDir, newGlobalDir, nil)
				if mErr != nil {
					slog.Warn("skip registered project during global projectDir migration",
						"root", root, "oldDir", oldGlobalDir, "newDir", newGlobalDir, "error", mErr)
					skippedCount++
					continue
				}
				if migRes.Changed {
					migratedRoots = append(migratedRoots, root)
					migratedCount++
				}
				rebound = append(rebound, ReboundProject{
					WorkspaceKey: projKey,
					WorkDir:      root,
					ProjectDir:   newGlobalDir,
				})
			}
		}
	}

	rollbackProjectMigrations := func() {
		for i := len(migratedRoots) - 1; i >= 0; i-- {
			root := migratedRoots[i]
			if _, rbErr := config.MigrateProjectDir(root, newGlobalDir, oldGlobalDir, nil); rbErr != nil {
				slog.Error("rollback registered project dir migration after settings write failure",
					"root", root, "oldDir", oldGlobalDir, "newDir", newGlobalDir, "error", rbErr)
			}
		}
		if activeMigrated {
			if _, rbErr := config.MigrateProjectDir(docs.WorkDir(), newGlobalDir, oldGlobalDir, docs.ProjectFS()); rbErr != nil {
				slog.Error("rollback active project dir migration after settings write failure",
					"root", docs.WorkDir(), "oldDir", oldGlobalDir, "newDir", newGlobalDir, "error", rbErr)
			}
		}
	}

	if hook := afterPathMigrateHookForTesting; hook != nil {
		hook()
	}

	if err := docs.MutateGlobalIfVersion(ifVersion, func(g *config.Settings) error {
		if clearing || cleanVal == "" {
			return g.ClearProjectDir()
		}
		return g.SetProjectDir(cleanVal)
	}); err != nil {
		rollbackProjectMigrations()
		return SettingWriteResult{}, err
	}

	if activeNeedsRebind {
		if err := docs.RebindProjectDir(newGlobalDir); err != nil {
			_ = docs.MutateGlobal(func(g *config.Settings) error {
				if prevGlobalProjectDir == "" {
					return g.ClearProjectDir()
				}
				return g.SetProjectDir(prevGlobalProjectDir)
			})
			rollbackProjectMigrations()
			_ = docs.RebindProjectDir(oldGlobalDir)
			return SettingWriteResult{}, err
		}
	}

	notice := formatGlobalProjectDirNotice(oldGlobalDir, newGlobalDir, migratedCount, skippedCount, clearing || cleanVal == "")
	return SettingWriteResult{
		Version:         docs.GlobalVersion(),
		Notice:          notice,
		ReboundProjects: rebound,
	}, nil
}

func effectiveGlobalProjectDir(global *config.Settings) string {
	if global != nil {
		if pd := strings.TrimSpace(global.GetPaths().ProjectDir); pd != "" {
			if clean, err := config.ValidateProjectDirName(pd); err == nil && clean != "" {
				return clean
			}
		}
	}
	return config.SagittariusDir
}

func sameLocalDirPath(a, b string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	ca := filepath.Clean(a)
	cb := filepath.Clean(b)
	if ca == cb {
		return true
	}
	ai, errA := os.Stat(ca)
	bi, errB := os.Stat(cb)
	if errA == nil && errB == nil && os.SameFile(ai, bi) {
		return true
	}
	ra, errRA := filepath.EvalSymlinks(ca)
	rb, errRB := filepath.EvalSymlinks(cb)
	return errRA == nil && errRB == nil && ra == rb
}

func formatGlobalProjectDirNotice(oldDir, newDir string, migratedCount, skippedCount int, restoring bool) string {
	if oldDir == newDir {
		return ""
	}
	verb := fmt.Sprintf("Default project directory changed from %s to %s", oldDir, newDir)
	if restoring {
		verb = fmt.Sprintf("Restored default project directory from %s to %s", oldDir, newDir)
	}
	projWord := func(n int) string {
		if n == 1 {
			return "project"
		}
		return "projects"
	}
	switch {
	case migratedCount > 0 && skippedCount > 0:
		return fmt.Sprintf("%s (%d %s migrated, %d skipped).", verb, migratedCount, projWord(migratedCount), skippedCount)
	case migratedCount > 0:
		return fmt.Sprintf("%s (%d %s migrated).", verb, migratedCount, projWord(migratedCount))
	case skippedCount > 0:
		return fmt.Sprintf("%s (%d %s skipped due to conflicts or access errors).", verb, skippedCount, projWord(skippedCount))
	default:
		return verb + "."
	}
}
