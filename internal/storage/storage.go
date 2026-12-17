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
