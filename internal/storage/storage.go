package storage

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
)

const (
	tmpDirName     = "tmp"
	historyDirName = "history"
	plansDirName   = "plans"
	generalDirName = "general"
)

// EnsureGlobalHome creates ~/.sagittarius (or $SAGITTARIUS_HOME/.sagittarius)
// with 0700 permissions when it does not yet exist. It is idempotent and writes
// no files beyond the directory itself.
func EnsureGlobalHome() (string, error) {
	dir, err := config.ResolveSagittariusDir()
	if err != nil {
		return "", fmt.Errorf("resolve sagittarius dir: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create sagittarius home %q: %w", dir, err)
	}
	return dir, nil
}

// TmpDir returns ~/.sagittarius/tmp.
func TmpDir() (string, error) {
	dir, err := config.ResolveSagittariusDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, tmpDirName), nil
}

// HistoryDir returns ~/.sagittarius/history.
func HistoryDir() (string, error) {
	dir, err := config.ResolveSagittariusDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, historyDirName), nil
}

// PlansDir returns ~/.sagittarius/plans (honoring SAGITTARIUS_DIR and
// paths.globalDir via config.ResolveSagittariusDir).
func PlansDir() (string, error) {
	dir, err := config.ResolveSagittariusDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, plansDirName), nil
}

// ProjectPlansDir returns <globalDir>/plans/<slug> for projectRoot without
// probing writability beyond slug registration.
func ProjectPlansDir(projectRoot string) (string, error) {
	slug, err := ProjectSlug(projectRoot)
	if err != nil {
		return "", err
	}
	base, err := PlansDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, slug), nil
}

// EnsureProjectPlansDir resolves <globalDir>/plans/<slug> for projectRoot,
// ensures the directory exists with 0700 permissions, and verifies writability
// with an atomic temporary probe file so callers can safely fall back to
// <wsRoot>/<projectDir>/plans/ when the global home is unavailable or read-only.
func EnsureProjectPlansDir(projectRoot string) (absDir, slug string, err error) {
	slug, err = ProjectSlug(projectRoot)
	if err != nil {
		return "", "", fmt.Errorf("resolve project slug: %w", err)
	}
	base, err := PlansDir()
	if err != nil {
		return "", "", fmt.Errorf("resolve plans dir: %w", err)
	}
	dir := filepath.Join(base, slug)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", fmt.Errorf("create project plans dir %q: %w", dir, err)
	}
	probe, err := os.CreateTemp(dir, ".sagittarius-plan-probe-*")
	if err != nil {
		return "", "", fmt.Errorf("probe project plans dir %q writable: %w", dir, err)
	}
	probeName := probe.Name()
	closeErr := probe.Close()
	removeErr := os.Remove(probeName)
	if closeErr != nil {
		return "", "", fmt.Errorf("close plan probe %q: %w", probeName, closeErr)
	}
	if removeErr != nil {
		return "", "", fmt.Errorf("remove plan probe %q: %w", probeName, removeErr)
	}
	return dir, slug, nil
}

// GeneralWorkspaceRoot returns the canonicalized managed scratch directory
// (~/.sagittarius/general) used for "No Project" (General) chats, creating it
// with 0700 permissions on first use.
func GeneralWorkspaceRoot() (string, error) {
	home, err := EnsureGlobalHome()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, generalDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create general workspace %q: %w", dir, err)
	}
	return CanonicalRoot(dir)
}

// IsGeneralWorkspace reports whether root points to the managed General
// workspace (~/.sagittarius/general) without creating the directory.
func IsGeneralWorkspace(root string) bool {
	trimmed := strings.TrimSpace(root)
	if trimmed == "" || IsRemoteWorkspaceKey(trimmed) {
		return false
	}
	sagDir, err := config.ResolveSagittariusDir()
	if err != nil {
		return false
	}
	generalPath := filepath.Join(sagDir, generalDirName)
	want := canonicalPathAllowMissingLeaf(generalPath)
	got := canonicalPathAllowMissingLeaf(trimmed)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(got, want)
	}
	return got == want
}

// canonicalPathAllowMissingLeaf resolves symlinks on path, falling back to
// resolving symlinks on its existing parent directory when the leaf does not
// exist yet (for example on macOS where /var -> /private/var).
func canonicalPathAllowMissingLeaf(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return filepath.Clean(resolved)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = filepath.Clean(path)
	}
	parent := filepath.Dir(abs)
	if resolvedParent, err := filepath.EvalSymlinks(parent); err == nil {
		return filepath.Join(filepath.Clean(resolvedParent), filepath.Base(abs))
	}
	return filepath.Clean(abs)
}

// ProjectSlug resolves the stable short identifier for projectRoot, creating
// projects.json and the tmp/history ownership markers on first use.
func ProjectSlug(projectRoot string) (string, error) {
	reg, err := newProjectRegistry()
	if err != nil {
		return "", err
	}
	return reg.shortID(projectRoot)
}

// ProjectTmpDir returns ~/.sagittarius/tmp/<slug> for projectRoot.
func ProjectTmpDir(projectRoot string) (string, error) {
	slug, err := ProjectSlug(projectRoot)
	if err != nil {
		return "", err
	}
	base, err := TmpDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, slug), nil
}

// ForgetProject removes projectRoot from projects.json so it stops appearing
// in project and session lists, and reports whether any entry was removed.
// Every spelling that canonicalizes to the same directory is dropped, or
// ListProjects would resurface the project under an alias. Nothing under
// tmp/<slug> or history/<slug> is touched: the ownership markers stay, so a
// later ProjectSlug for the same root rediscovers the old slug and its chats.
// That keeps "remove from list" reversible by simply opening the folder again.
func ForgetProject(projectRoot string) (bool, error) {
	reg, err := newProjectRegistry()
	if err != nil {
		return false, err
	}
	return reg.forget(projectRoot)
}

// ListProjects returns the registered projects as canonical projectRoot ->
// slug. projects.json can hold several spellings of one directory (entries
// written before roots were symlink-resolved), so keys are collapsed to their
// CanonicalRoot; callers listing projects then see each directory once. When
// two spellings carry different slugs, the entry stored under the canonical
// spelling wins because that is the slug ProjectSlug returns today.
func ListProjects() (map[string]string, error) {
	reg, err := newProjectRegistry()
	if err != nil {
		return nil, err
	}
	data := reg.load()
	out := make(map[string]string, len(data.Projects))
	exact := make(map[string]bool, len(data.Projects))
	for root, slug := range data.Projects {
		canonical, cErr := reg.normalizePath(root)
		if cErr != nil {
			canonical = root
		}
		isExact := canonical == root || (runtime.GOOS == "windows" && strings.EqualFold(canonical, root))
		if prev, ok := out[canonical]; ok && (exact[canonical] || (!isExact && prev < slug)) {
			continue
		}
		out[canonical] = slug
		exact[canonical] = isExact
	}
	return out, nil
}
