package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
)

const (
	projectsFileName = "projects.json"
	projectRootFile  = ".project_root"

	lockTimeout    = 10 * time.Second
	lockRetryDelay = 100 * time.Millisecond
	lockStaleAfter = 30 * time.Second
)

var slugStripRe = regexp.MustCompile(`[^a-z0-9]+`)

// registryData is the on-disk projects.json shape: absolute path -> slug.
// Version records which one-time migrations have run; older binaries ignore
// and drop the field, which only makes the idempotent migration run again.
type registryData struct {
	Version  int               `json:"version,omitempty"`
	Projects map[string]string `json:"projects"`
}

// projectRegistry maps absolute project paths to short slugs and owns the
// tmp/<slug>, history/<slug>, and plans/<slug> ownership markers. Port of the
// fork ProjectRegistry (packages/core/src/config/projectRegistry.ts).
type projectRegistry struct {
	registryPath string
	tmpDir       string // ~/.sagittarius/tmp, parent of tmp/<slug>/chats
	plansDir     string // ~/.sagittarius/plans, parent of plans/<slug>
	baseDirs     []string
}

func newProjectRegistry() (*projectRegistry, error) {
	dir, err := config.ResolveSagittariusDir()
	if err != nil {
		return nil, fmt.Errorf("resolve sagittarius dir: %w", err)
	}
	tmp, err := TmpDir()
	if err != nil {
		return nil, err
	}
	history, err := HistoryDir()
	if err != nil {
		return nil, err
	}
	plans, err := PlansDir()
	if err != nil {
		return nil, err
	}
	return &projectRegistry{
		registryPath: filepath.Join(dir, projectsFileName),
		tmpDir:       tmp,
		plansDir:     plans,
		baseDirs:     []string{tmp, history, plans},
	}, nil
}

// shortID returns the slug for projectPath, generating and persisting one on
// first use. The update is guarded by a lock file for cross-process safety.
func (r *projectRegistry) shortID(projectPath string) (string, error) {
	normalized, err := r.normalizePath(projectPath)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(r.registryPath), 0o700); err != nil {
		return "", fmt.Errorf("create registry dir: %w", err)
	}

	release, err := r.acquireLock()
	if err != nil {
		return "", err
	}
	defer release()

	data := r.load()
	dirty := false
	if data.Version < registryVersionAliasesMerged {
		r.mergeAliasSlugs(&data)
		data.Version = registryVersionAliasesMerged
		dirty = true
	}

	if slug, ok := data.Projects[normalized]; ok {
		if r.verifySlugOwnership(slug, normalized) {
			if err := r.ensureOwnershipMarkers(slug, normalized); err != nil {
				return "", err
			}
			if dirty {
				if err := r.save(data); err != nil {
					return "", err
				}
			}
			return slug, nil
		}
		delete(data.Projects, normalized)
	}

	slug := r.findExistingSlugForPath(normalized)
	if slug == "" {
		slug, err = r.claimNewSlug(normalized, data.Projects)
		if err != nil {
			return "", err
		}
	}

	data.Projects[normalized] = slug
	if err := r.save(data); err != nil {
		return "", err
	}
	return slug, nil
}

// forget drops every registry key that canonicalizes to projectPath. It runs
// under the registry lock so it cannot race a concurrent shortID write.
func (r *projectRegistry) forget(projectPath string) (bool, error) {
	normalized, err := r.normalizePath(projectPath)
	if err != nil {
		return false, err
	}
	release, err := r.acquireLock()
	if err != nil {
		return false, err
	}
	defer release()

	data := r.load()
	removed := false
	for key := range data.Projects {
		canonical, cErr := r.normalizePath(key)
		if cErr != nil {
			canonical = key
		}
		if canonical == normalized || key == normalized {
			delete(data.Projects, key)
			removed = true
		}
	}
	if !removed {
		return false, nil
	}
	if err := r.save(data); err != nil {
		return false, err
	}
	return true, nil
}

func (r *projectRegistry) load() registryData {
	raw, err := os.ReadFile(r.registryPath)
	if err != nil {
		return registryData{Projects: map[string]string{}}
	}
	var data registryData
	if err := json.Unmarshal(raw, &data); err != nil || data.Projects == nil {
		return registryData{Projects: map[string]string{}}
	}
	return data
}

func (r *projectRegistry) save(data registryData) error {
	if data.Projects == nil {
		data.Projects = map[string]string{}
	}
	out, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal project registry: %w", err)
	}
	dir := filepath.Dir(r.registryPath)
	tmpFile, err := os.CreateTemp(dir, ".projects-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp project registry: %w", err)
	}
	tmp := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if err := tmpFile.Chmod(0o600); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("chmod project registry: %w", err)
	}
	if _, err := tmpFile.Write(out); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("write project registry: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("sync project registry: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("close project registry: %w", err)
	}
	if err := os.Rename(tmp, r.registryPath); err != nil {
		return fmt.Errorf("rename project registry: %w", err)
	}
	cleanup = false
	return nil
}

func (r *projectRegistry) verifySlugOwnership(slug, projectPath string) bool {
	for _, baseDir := range r.baseDirs {
		marker := filepath.Join(baseDir, slug, projectRootFile)
		raw, err := os.ReadFile(marker)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return false
		}
		ownerNorm, normErr := r.normalizePath(string(raw))
		if normErr != nil || ownerNorm != projectPath {
			return false
		}
	}
	return true
}

func (r *projectRegistry) findExistingSlugForPath(projectPath string) string {
	for _, baseDir := range r.baseDirs {
		entries, err := os.ReadDir(baseDir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			marker := filepath.Join(baseDir, entry.Name(), projectRootFile)
			raw, err := os.ReadFile(marker)
			if err != nil {
				continue
			}
			ownerNorm, normErr := r.normalizePath(string(raw))
			if normErr == nil && ownerNorm == projectPath {
				if err := r.ensureOwnershipMarkers(entry.Name(), projectPath); err == nil {
					return entry.Name()
				}
			}
		}
	}
	return ""
}

func (r *projectRegistry) claimNewSlug(projectPath string, existing map[string]string) (string, error) {
	slugSource := filepath.Base(projectPath)
	if ws, err := ParseWorkspace(projectPath); err == nil && ws.IsRemote() {
		slugSource = ws.SlugBase()
	}
	base := r.slugify(slugSource)
	taken := make(map[string]struct{}, len(existing))
	for _, v := range existing {
		taken[v] = struct{}{}
	}

	for counter := 0; ; counter++ {
		candidate := base
		if counter > 0 {
			candidate = fmt.Sprintf("%s-%d", base, counter)
		}
		if _, ok := taken[candidate]; ok {
			continue
		}
		if r.diskCollision(candidate, projectPath) {
			continue
		}
		if err := r.ensureOwnershipMarkers(candidate, projectPath); err != nil {
			if isCollision(err) {
				continue
			}
			return "", err
		}
		return candidate, nil
	}
}

func (r *projectRegistry) diskCollision(slug, projectPath string) bool {
	for _, baseDir := range r.baseDirs {
		marker := filepath.Join(baseDir, slug, projectRootFile)
		raw, err := os.ReadFile(marker)
		if err != nil {
			continue
		}
		ownerNorm, normErr := r.normalizePath(string(raw))
		if normErr != nil || ownerNorm != projectPath {
			return true
		}
	}
	return false
}

func (r *projectRegistry) ensureOwnershipMarkers(slug, projectPath string) error {
	for _, baseDir := range r.baseDirs {
		slugDir := filepath.Join(baseDir, slug)
		if err := os.MkdirAll(slugDir, 0o700); err != nil {
			return fmt.Errorf("create slug dir %q: %w", slugDir, err)
		}
		marker := filepath.Join(slugDir, projectRootFile)
		raw, err := os.ReadFile(marker)
		if err == nil {
			ownerNorm, normErr := r.normalizePath(string(raw))
			if normErr == nil && ownerNorm == projectPath {
				continue
			}
			return &collisionError{slug: slug, owner: strings.TrimSpace(string(raw))}
		}
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("read ownership marker %q: %w", marker, err)
		}
		if err := os.WriteFile(marker, []byte(projectPath), 0o600); err != nil {
			return fmt.Errorf("write ownership marker %q: %w", marker, err)
		}
	}
	return nil
}

func (r *projectRegistry) normalizePath(p string) (string, error) {
	if IsRemoteWorkspaceKey(p) {
		ws, err := ParseWorkspace(p)
		if err != nil {
			return "", fmt.Errorf("project registry: %w", err)
		}
		return ws.Key(), nil
	}
	canonical, err := CanonicalRoot(p)
	if err != nil {
		return "", fmt.Errorf("project registry: %w", err)
	}
	if runtime.GOOS == "windows" {
		canonical = strings.ToLower(canonical)
	}
	return canonical, nil
}

// CanonicalRoot returns the absolute, symlink-resolved form of a project root,
// or the normalized "ssh://<host>/<root>" key when p is a remote workspace key.
// Every per-project key (registry slug, chats, snapshots, spill, liveness lock,
// daemon session matching) must agree on one spelling of a directory, or a
// project reached through a symlink (macOS /var -> /private/var, a symlinked
// checkout) splits its state across two slugs. A root that does not exist yet
// falls back to its cleaned form so callers can still register it. Ownership
// markers written under an older, unresolved spelling resolve to the same key.
// When the old behavior had already split one directory across two slugs,
// mergeAliasSlugs links the stranded chats into the surviving slug.
func CanonicalRoot(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", errors.New("project path is required")
	}
	if IsRemoteWorkspaceKey(p) {
		ws, err := ParseWorkspace(p)
		if err != nil {
			return "", err
		}
		return ws.Key(), nil
	}
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("project path %q must be an absolute path", p)
	}
	clean := filepath.Clean(p)
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return clean, nil
		}
		return "", fmt.Errorf("resolve project path %q: %w", clean, err)
	}
	return resolved, nil
}

func (r *projectRegistry) slugify(text string) string {
	s := slugStripRe.ReplaceAllString(strings.ToLower(text), "-")
	s = strings.Trim(s, "-")
	if s == "" {
		return "project"
	}
	return s
}

// acquireLock takes an exclusive lock file next to the registry, breaking a
// stale lock older than lockStaleAfter. The returned func releases the lock.
func (r *projectRegistry) acquireLock() (func(), error) {
	lockPath := r.registryPath + ".lock"
	deadline := time.Now().Add(lockTimeout)
	for {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_ = f.Close()
			return func() { _ = os.Remove(lockPath) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("acquire registry lock: %w", err)
		}
		if info, statErr := os.Stat(lockPath); statErr == nil {
			if time.Since(info.ModTime()) > lockStaleAfter {
				_ = os.Remove(lockPath)
				continue
			}
		}
		if time.Now().After(deadline) {
			// Proceed without the lock rather than blocking startup forever;
			// writes are atomic renames, so the worst case is a benign reslug.
			return func() {}, nil
		}
		time.Sleep(lockRetryDelay)
	}
}

type collisionError struct {
	slug  string
	owner string
}

func (e *collisionError) Error() string {
	return fmt.Sprintf("slug %q already owned by %q", e.slug, e.owner)
}

func isCollision(err error) bool {
	_, ok := errors.AsType[*collisionError](err)
	return ok
}
