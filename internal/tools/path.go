package tools

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
)

const (
	maxPathLength      = 4096
	maxComponentLength = 255
)

// SkillReadRoot grants read-only tool access (read_file, list_directory,
// grep_search) to skill companion resources stored outside the workspace root.
// Mutating tools (write_file, edit) never consult SkillReadRoot.
type SkillReadRoot struct {
	Dir              string
	Host             Host
	RequireSkillFile bool
}

// Workspace is the trusted root directory and execution host for path
// validation and tool I/O.
type Workspace struct {
	root            string
	host            Host
	posix           bool
	mu              sync.RWMutex
	projectDir      string
	plansDir        string
	plansDisplayDir string
	plansHost       Host
	plansFallback   bool
	plansSlug       string
	skillReadRoots  []SkillReadRoot
}

// NewWorkspace resolves and validates workDir as the trusted workspace root.
// workDir must be a non-empty absolute path so resolution never depends on the
// process working directory. An optional Host overrides LocalHost.
func NewWorkspace(workDir string, hosts ...Host) (*Workspace, error) {
	workDir = strings.TrimSpace(workDir)
	if workDir == "" {
		return nil, fmt.Errorf("workspace: work directory is required")
	}
	var h Host
	if len(hosts) > 0 && hosts[0] != nil {
		h = hosts[0]
	} else {
		h = LocalHost{}
	}
	posix := HostTargetOS(h) != targetOSWindows
	if posix {
		if !path.IsAbs(workDir) {
			return nil, fmt.Errorf("workspace: work directory %q must be an absolute path", workDir)
		}
	} else if !filepath.IsAbs(workDir) {
		return nil, fmt.Errorf("workspace: work directory %q must be an absolute path", workDir)
	}
	var clean string
	if posix {
		clean = path.Clean(workDir)
	} else {
		clean = filepath.Clean(workDir)
	}
	real, err := h.EvalSymlinks(clean)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("workspace: eval symlinks: %w", err)
		}
		real = clean
	}
	if posix {
		real = path.Clean(real)
	}
	info, err := h.Stat(real)
	if err != nil {
		return nil, fmt.Errorf("workspace: stat root: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("workspace: %s is not a directory", real)
	}
	return &Workspace{root: real, host: h, posix: posix, projectDir: SagittariusDirName}, nil
}

// Root returns the absolute trusted workspace path.
func (w *Workspace) Root() string {
	return w.root
}

// ProjectDirName returns the active per-project metadata directory name (such
// as ".sagittarius" or ".agent"), defaulting to SagittariusDirName when w is
// nil or unconfigured.
func (w *Workspace) ProjectDirName() string {
	if w == nil {
		return SagittariusDirName
	}
	w.mu.RLock()
	dir := w.projectDir
	w.mu.RUnlock()
	if dir == "" {
		return SagittariusDirName
	}
	return dir
}

// SetProjectDirName updates the workspace's active per-project metadata
// directory name so boundary guards, search exclusions, and workspace-fallback
// plan paths track project directory overrides without recreating the
// Workspace. A blank name resets to SagittariusDirName.
func (w *Workspace) SetProjectDirName(name string) {
	if w == nil {
		return
	}
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		trimmed = SagittariusDirName
	}
	w.mu.Lock()
	w.projectDir = trimmed
	if w.plansFallback || w.plansDir == "" {
		w.plansDir = joinForOS(w.posix, w.root, trimmed, PlansSubdirName)
		w.plansDisplayDir = trimmed + "/" + PlansSubdirName
		w.plansHost = w.host
		w.plansFallback = true
	}
	w.mu.Unlock()
}

// PlansConfig carries a workspace's resolved plan directory settings so
// Runtime, Runner, and cross-workspace helpers can share one configuration
// snapshot without re-probing global storage.
type PlansConfig struct {
	Dir        string
	DisplayDir string
	Slug       string
	Host       Host
	Fallback   bool
}

// ApplyPlansConfig applies cfg to w when cfg.Dir is non-empty.
func (w *Workspace) ApplyPlansConfig(cfg PlansConfig) {
	if w == nil || strings.TrimSpace(cfg.Dir) == "" {
		return
	}
	w.ConfigurePlansDir(cfg.Dir, cfg.DisplayDir, cfg.Slug, cfg.Host, cfg.Fallback)
}

// PlansConfig returns a snapshot of the workspace's active plans configuration.
func (w *Workspace) PlansConfig() PlansConfig {
	if w == nil {
		return PlansConfig{Fallback: true}
	}
	dir, display, h, fallback, slug, _ := w.plansSnapshot()
	return PlansConfig{
		Dir:        dir,
		DisplayDir: display,
		Slug:       slug,
		Host:       h,
		Fallback:   fallback,
	}
}

// ConfigurePlansDir sets the workspace's active plans directory, user-facing
// display prefix (e.g. "~/.sagittarius/plans/<slug>" or ".sagittarius/plans"),
// project slug, execution host, and whether the workspace-local fallback is in
// use. Safe for concurrent callers.
func (w *Workspace) ConfigurePlansDir(absDir, displayDir, slug string, host Host, fallback bool) {
	if w == nil {
		return
	}
	if host == nil {
		host = w.Host()
	}
	w.mu.Lock()
	w.plansDir = strings.TrimSpace(absDir)
	w.plansDisplayDir = strings.TrimRight(strings.TrimSpace(displayDir), "/")
	w.plansSlug = strings.TrimSpace(slug)
	w.plansHost = host
	w.plansFallback = fallback
	w.mu.Unlock()
}

// PlansDir returns the active absolute plans directory for this workspace,
// defaulting to <wsRoot>/<projectDir>/plans when ConfigurePlansDir was not called.
func (w *Workspace) PlansDir() string {
	if w == nil {
		return ""
	}
	dir, _, _, _, _, _ := w.plansSnapshot()
	return dir
}

// PlansDisplayDir returns the canonical display prefix for the active plans
// directory (for example "~/.sagittarius/plans/<slug>" or ".sagittarius/plans").
func (w *Workspace) PlansDisplayDir() string {
	if w == nil {
		return SagittariusDirName + "/" + PlansSubdirName
	}
	_, display, _, _, _, _ := w.plansSnapshot()
	return display
}

// PlansUsingFallback reports whether this workspace is currently using the
// in-workspace <projectDir>/plans fallback instead of global home storage.
func (w *Workspace) PlansUsingFallback() bool {
	if w == nil {
		return true
	}
	_, _, _, fallback, _, _ := w.plansSnapshot()
	return fallback
}

// PlansHost returns the execution host that owns the active plans directory.
func (w *Workspace) PlansHost() Host {
	if w == nil {
		return LocalHost{}
	}
	_, _, h, _, _, _ := w.plansSnapshot()
	return h
}

// SetSkillReadRoots replaces the read-only skill resource roots permitted for
// read_file, list_directory, and grep_search on this workspace.
func (w *Workspace) SetSkillReadRoots(roots []SkillReadRoot) {
	if w == nil {
		return
	}
	cloned := make([]SkillReadRoot, 0, len(roots))
	for _, r := range roots {
		if strings.TrimSpace(r.Dir) == "" {
			continue
		}
		if r.Host == nil {
			r.Host = LocalHost{}
		}
		cloned = append(cloned, r)
	}
	w.mu.Lock()
	w.skillReadRoots = cloned
	w.mu.Unlock()
}

// SkillReadRoots returns a copy of the workspace's read-only skill resource
// roots.
func (w *Workspace) SkillReadRoots() []SkillReadRoot {
	if w == nil {
		return nil
	}
	w.mu.RLock()
	out := make([]SkillReadRoot, len(w.skillReadRoots))
	copy(out, w.skillReadRoots)
	w.mu.RUnlock()
	return out
}

func (w *Workspace) plansSnapshot() (absDir, displayDir string, host Host, fallback bool, slug, projDir string) {
	w.mu.RLock()
	projDir = w.projectDir
	absDir = w.plansDir
	displayDir = w.plansDisplayDir
	host = w.plansHost
	fallback = w.plansFallback
	slug = w.plansSlug
	w.mu.RUnlock()

	if projDir == "" {
		projDir = SagittariusDirName
	}
	if absDir == "" {
		absDir = joinForOS(w.posix, w.root, projDir, PlansSubdirName)
		displayDir = projDir + "/" + PlansSubdirName
		host = w.Host()
		fallback = true
	}
	if host == nil {
		host = w.Host()
	}
	if displayDir == "" {
		if fallback {
			displayDir = projDir + "/" + PlansSubdirName
		} else {
			displayDir = absDir
		}
	}
	return absDir, displayDir, host, fallback, slug, projDir
}

func joinForOS(posix bool, elems ...string) string {
	if posix {
		return path.Join(elems...)
	}
	return filepath.Join(elems...)
}

// Host returns the workspace's execution host, defaulting to LocalHost when
// uninitialized.
func (w *Workspace) Host() Host {
	if w == nil || w.host == nil {
		return LocalHost{}
	}
	return w.host
}

// ResolvePath resolves a user-supplied path relative to the workspace root.
// Existing paths and existing ancestor directories of new paths are
// canonicalized with EvalSymlinks so symlink targets are verified against the
// workspace root and lease boundaries.
func (w *Workspace) ResolvePath(pathStr string) (string, error) {
	if err := validatePathString(pathStr); err != nil {
		return "", err
	}
	if !w.posix {
		if err := validateWindowsPath(pathStr); err != nil {
			return "", err
		}
	}

	abs := pathStr
	if w.posix {
		if !path.IsAbs(pathStr) {
			abs = path.Join(w.root, pathStr)
		}
		abs = path.Clean(abs)
	} else {
		if !filepath.IsAbs(pathStr) {
			abs = filepath.Join(w.root, pathStr)
		}
		abs = filepath.Clean(abs)
	}

	if !w.isWithinRoot(abs) {
		return "", fmt.Errorf("path %q is outside the trusted workspace", pathStr)
	}

	real, err := resolveExistingPrefixForOS(w.Host(), abs, w.posix)
	if err != nil {
		return "", fmt.Errorf("resolve symlinks: %w", err)
	}

	if !w.isWithinRoot(real) {
		return "", fmt.Errorf("path %q resolves outside the trusted workspace", pathStr)
	}

	return real, nil
}

// resolveExistingPrefixForOS canonicalizes all existing path components using
// EvalSymlinks. For paths where the target does not exist, it finds the deepest
// existing ancestor, resolves symlinks on that ancestor, appends the remaining
// non-existent components, and repeats until all existing symlink components
// have been fully resolved.
func resolveExistingPrefixForOS(h Host, abs string, posix bool) (string, error) {
	current := abs
	for range 255 {
		next, changed, err := resolveOneExistingPrefix(h, current, posix)
		if err != nil {
			return "", err
		}
		if !changed {
			return next, nil
		}
		current = next
	}
	return "", fmt.Errorf("excessive symlink hops or path resolution loop in %q", abs)
}

func resolveOneExistingPrefix(h Host, target string, posix bool) (string, bool, error) {
	cur := target
	var rest string
	for {
		if _, err := h.Lstat(cur); err == nil {
			realCur, err := h.EvalSymlinks(cur)
			if err != nil {
				return "", false, err
			}
			var next string
			if rest == "" {
				next = realCur
			} else if posix {
				next = path.Clean(path.Join(realCur, rest))
			} else {
				next = filepath.Clean(filepath.Join(realCur, rest))
			}
			return next, next != target, nil
		}
		var parent, base string
		if posix {
			parent = path.Dir(cur)
			base = path.Base(cur)
		} else {
			parent = filepath.Dir(cur)
			base = filepath.Base(cur)
		}
		if parent == cur {
			return target, false, nil
		}
		if rest == "" {
			rest = base
		} else if posix {
			rest = path.Join(base, rest)
		} else {
			rest = filepath.Join(base, rest)
		}
		cur = parent
	}
}

// RelativePath resolves a user-supplied path and returns it relative to the
// workspace root with slash separators. Anything outside the workspace is an
// error, so a caller matching against workspace-relative patterns never has to
// reason about absolute or traversing input.
func (w *Workspace) RelativePath(pathStr string) (string, error) {
	abs, err := w.ResolvePath(pathStr)
	if err != nil {
		return "", err
	}
	if w.posix {
		rel, ok := posixRelWithin(w.root, abs)
		if !ok {
			return "", fmt.Errorf("relativize %q: outside workspace root %q", pathStr, w.root)
		}
		return rel, nil
	}
	rel, err := filepath.Rel(w.root, abs)
	if err != nil {
		return "", fmt.Errorf("relativize %q: %w", pathStr, err)
	}
	return filepath.ToSlash(rel), nil
}

func (w *Workspace) isWithinRoot(pathToCheck string) bool {
	if w.posix {
		_, ok := posixRelWithin(w.root, pathToCheck)
		return ok
	}
	rel, err := filepath.Rel(w.root, pathToCheck)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) && !filepath.IsAbs(rel)
}

// posixRelWithin reports whether clean POSIX path p equals root or lies below
// it, returning the slash-separated path relative to root ("." when equal).
// It avoids filepath.* so POSIX remote workspaces behave identically when the
// daemon runs on Windows.
func posixRelWithin(root, p string) (string, bool) {
	root = path.Clean(root)
	p = path.Clean(p)
	if !path.IsAbs(root) || !path.IsAbs(p) {
		return "", false
	}
	if p == root {
		return ".", true
	}
	prefix := root
	if prefix != "/" {
		prefix += "/"
	}
	if !strings.HasPrefix(p, prefix) {
		return "", false
	}
	return strings.TrimPrefix(p, prefix), true
}

func validatePathString(pathStr string) error {
	pathStr = strings.TrimSpace(pathStr)
	if pathStr == "" {
		return fmt.Errorf("path must be a non-empty string")
	}
	if strings.ContainsAny(pathStr, "\n\r\x00\t") {
		return fmt.Errorf("path contains invalid characters (newlines or control characters)")
	}
	if hasLogMarker(pathStr) {
		return fmt.Errorf("path appears to be a misinterpreted log fragment")
	}
	if strings.Contains(pathStr, "\"") || strings.Contains(pathStr, "...") {
		if len(pathStr) > 20 {
			return fmt.Errorf("path contains suspicious characters and is too long to be a simple filename")
		}
	}
	if len(pathStr) > maxPathLength {
		return fmt.Errorf("path is too long (maximum %d characters)", maxPathLength)
	}
	if hasOversizedComponent(pathStr) {
		return fmt.Errorf("path component is too long (maximum %d characters)", maxComponentLength)
	}
	return nil
}

// hasLogMarker reports whether any slash- or backslash-delimited component of
// pathStr starts with a known test-runner log prefix, catching model tool calls
// that pass pasted log output as a path without running regular expressions.
func hasLogMarker(pathStr string) bool {
	for i := 0; i < len(pathStr); {
		seg := pathStr[i:]
		switch seg[0] {
		case 'A':
			if strings.HasPrefix(seg, "AssertionError:") {
				return true
			}
		case 'F':
			if strings.HasPrefix(seg, "FAIL ") {
				return true
			}
		case 'T':
			if strings.HasPrefix(seg, "TestingLibraryElementError:") {
				return true
			}
		case 0xe2: // UTF-8 lead byte of '✓'
			if strings.HasPrefix(seg, "✓ ") {
				return true
			}
		case 0xc3: // UTF-8 lead byte of '×'
			if strings.HasPrefix(seg, "× ") {
				return true
			}
		}
		next := strings.IndexAny(seg, `/\`)
		if next < 0 {
			break
		}
		i += next + 1
	}
	return false
}

// hasOversizedComponent scans path components delimited by '/' or '\\' in-place
// without allocating a normalized string or component slice.
func hasOversizedComponent(pathStr string) bool {
	start := 0
	for i := 0; i < len(pathStr); i++ {
		if pathStr[i] == '/' || pathStr[i] == '\\' {
			if i-start > maxComponentLength {
				return true
			}
			start = i + 1
		}
	}
	return len(pathStr)-start > maxComponentLength
}
