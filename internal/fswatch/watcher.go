package fswatch

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

// Operational defaults and resource budgets for focused workspace watching.
const (
	DefaultDebounce            = 150 * time.Millisecond
	DefaultMaxWait             = 500 * time.Millisecond
	DefaultMaxDirs             = 128
	DefaultMaxFiles            = 64
	DefaultMaxBatchPaths       = 256
	DefaultDarwinMaxDirEntries = 512
)

// Config tunes a focused workspace Watcher.
type Config struct {
	Root          string
	IsWindows     bool
	Debounce      time.Duration
	MaxWait       time.Duration
	MaxDirs       int
	MaxFiles      int
	MaxBatchPaths int
	// MaxDirEntries skips adding any single directory whose entry count exceeds
	// this cap (preventing macOS CGO_ENABLED=0 kqueue EMFILE exhaustion on huge
	// directories). Zero uses the platform default (512 on darwin, unlimited
	// elsewhere); negative disables the check.
	MaxDirEntries int
	// ProjectDirName is the active per-project metadata directory name (for
	// example ".agent"). When empty, it defaults to ".sagittarius". Both
	// <ProjectDirName>/{trash,snapshots} and .sagittarius/{trash,snapshots}
	// are always suppressed.
	ProjectDirName string
}

// Batch is one debounced, deduplicated filesystem change notification.
type Batch struct {
	Paths      []string
	GitChanged bool
	Overflow   bool
}

// Status summarizes the active OS watch registration after SetTargets.
type Status struct {
	WatchedDirs int
	Partial     bool
}

// Watcher monitors an explicit, workspace-confined set of directories (plus
// optional .git state sentinels) and emits debounced, relative-path batches.
type Watcher struct {
	rootAbs       string
	isWindows     bool
	projectDir    string
	debounce      time.Duration
	maxWait       time.Duration
	maxDirs       int
	maxFiles      int
	maxBatchPaths int
	maxDirEntries int
	onBatch       func(Batch)

	fsw *fsnotify.Watcher

	mu        sync.Mutex
	watched   map[string]os.FileInfo // abs dir -> stat info at watch time
	closed    bool
	doneCh    chan struct{}
	closeOnce sync.Once
}

// New opens an OS filesystem watcher confined to cfg.Root and begins draining
// events onto onBatch.
func New(cfg Config, onBatch func(Batch)) (*Watcher, error) {
	if strings.TrimSpace(cfg.Root) == "" {
		return nil, errors.New("fswatch: workspace root is required")
	}
	absRoot, err := filepath.Abs(cfg.Root)
	if err != nil {
		return nil, fmt.Errorf("fswatch: abs root: %w", err)
	}
	resolvedRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return nil, fmt.Errorf("fswatch: resolve root %q: %w", absRoot, err)
	}
	info, err := os.Stat(resolvedRoot)
	if err != nil {
		return nil, fmt.Errorf("fswatch: stat root %q: %w", resolvedRoot, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("fswatch: root %q is not a directory", resolvedRoot)
	}

	debounce := cfg.Debounce
	if debounce <= 0 {
		debounce = DefaultDebounce
	}
	maxWait := cfg.MaxWait
	if maxWait <= 0 {
		maxWait = DefaultMaxWait
	}
	if maxWait < debounce {
		maxWait = debounce
	}
	maxDirs := cfg.MaxDirs
	if maxDirs <= 0 {
		maxDirs = DefaultMaxDirs
	}
	maxFiles := cfg.MaxFiles
	if maxFiles <= 0 {
		maxFiles = DefaultMaxFiles
	}
	maxBatch := cfg.MaxBatchPaths
	if maxBatch <= 0 {
		maxBatch = DefaultMaxBatchPaths
	}
	maxEntries := cfg.MaxDirEntries
	if maxEntries == 0 && runtime.GOOS == "darwin" {
		maxEntries = DefaultDarwinMaxDirEntries
	} else if maxEntries < 0 {
		maxEntries = 0
	}

	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, fmt.Errorf("fswatch: create fsnotify watcher: %w", err)
	}

	projectDir := normalizeWatchProjectDir(cfg.ProjectDirName)

	w := &Watcher{
		rootAbs:       filepath.Clean(resolvedRoot),
		isWindows:     cfg.IsWindows || runtime.GOOS == "windows",
		projectDir:    projectDir,
		debounce:      debounce,
		maxWait:       maxWait,
		maxDirs:       maxDirs,
		maxFiles:      maxFiles,
		maxBatchPaths: maxBatch,
		maxDirEntries: maxEntries,
		onBatch:       onBatch,
		fsw:           fsw,
		watched:       make(map[string]os.FileInfo),
		doneCh:        make(chan struct{}),
	}
	go w.loop()
	return w, nil
}

// SetTargets declaratively reconciles the OS watch set against dirs (expanded
// workspace-relative directories, "" for root), files (open workspace-relative
// files whose parent directories are watched so atomic rename saves are caught),
// and optional .git state sentinels.
func (w *Watcher) SetTargets(dirs []string, files []string, watchGit bool) (Status, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return Status{}, errors.New("fswatch: watcher closed")
	}

	// Reconcile w.watched against fsnotify's live watch table so directories
	// that were deleted or renamed (causing the kernel/fsnotify to auto-drop
	// their watch) are cleanly re-added if recreated.
	liveList := w.fsw.WatchList()
	liveSet := make(map[string]struct{}, len(liveList))
	for _, liveDir := range liveList {
		liveSet[filepath.Clean(liveDir)] = struct{}{}
	}
	for trackedDir, prevInfo := range w.watched {
		if _, alive := liveSet[trackedDir]; !alive {
			delete(w.watched, trackedDir)
			continue
		}
		// If the directory was deleted and recreated before fsnotify's loop
		// processed IN_IGNORED, liveSet still lists the stale path pointing to
		// the old inode. Detecting the inode change lets us drop and re-add.
		if curInfo, statErr := os.Stat(trackedDir); statErr != nil || (prevInfo != nil && !os.SameFile(prevInfo, curInfo)) {
			_ = w.fsw.Remove(trackedDir)
			delete(w.watched, trackedDir)
		}
	}

	desired := make(map[string]struct{})
	partial := false

	addDir := func(rel string) {
		if len(desired) >= w.maxDirs {
			partial = true
			return
		}
		cleanRel, ok := cleanRelPath(rel, true)
		if !ok || isBlockedRelPath(cleanRel, w.projectDir) {
			return
		}
		absDir, ok := w.resolveConfinedDir(cleanRel)
		if !ok || w.isBlockedResolvedDir(absDir) {
			return
		}
		if _, exists := desired[absDir]; exists {
			return
		}
		if w.maxDirEntries > 0 && dirExceedsEntries(absDir, w.maxDirEntries) {
			partial = true
			return
		}
		desired[absDir] = struct{}{}
	}

	// Watch explicitly requested expanded directories.
	for i, d := range dirs {
		if i >= w.maxDirs {
			partial = true
			break
		}
		addDir(d)
	}

	// Watch parent directories of open files so atomic temp+rename edits fire.
	for i, f := range files {
		if i >= w.maxFiles {
			partial = true
			break
		}
		cleanRel, ok := cleanRelPath(f, false)
		if !ok || isBlockedRelPath(cleanRel, w.projectDir) {
			continue
		}
		parent := path.Dir(cleanRel)
		if parent == "." {
			parent = ""
		}
		addDir(parent)
	}

	// Watch .git state sentinels (.git for HEAD/index/MERGE_HEAD + .git/refs/heads)
	// using at most 2 OS watches without walking .git/objects.
	if watchGit {
		if gitDir, ok := w.resolveConfinedDir(".git"); ok {
			desired[gitDir] = struct{}{}
			if refsHeads, ok := w.resolveConfinedDir(".git/refs/heads"); ok {
				desired[refsHeads] = struct{}{}
			}
		}
	}

	// Remove watches no longer needed before adding new ones to minimize peak FDs.
	for oldDir := range w.watched {
		if _, keep := desired[oldDir]; !keep {
			// Best-effort removal: the directory may already have been deleted
			// and automatically unwatched by the OS kernel.
			_ = w.fsw.Remove(oldDir)
			delete(w.watched, oldDir)
		}
	}

	// Add newly requested watches; fail-soft on FD/watch exhaustion.
	for newDir := range desired {
		if _, exists := w.watched[newDir]; exists {
			continue
		}
		if err := w.fsw.Add(newDir); err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				partial = true
				slog.Debug("fswatch: failed to watch directory", "dir", newDir, "error", err)
			}
			continue
		}
		info, _ := os.Stat(newDir)
		w.watched[newDir] = info
	}

	return Status{
		WatchedDirs: len(w.watched),
		Partial:     partial,
	}, nil
}

// Close stops the watcher and waits for its event goroutine to exit.
func (w *Watcher) Close() error {
	var closeErr error
	w.closeOnce.Do(func() {
		w.mu.Lock()
		w.closed = true
		w.watched = make(map[string]os.FileInfo)
		w.mu.Unlock()
		closeErr = w.fsw.Close()
		<-w.doneCh
	})
	return closeErr
}

func (w *Watcher) loop() {
	defer close(w.doneCh)

	var (
		pendingPaths = make(map[string]struct{})
		gitChanged   bool
		overflow     bool
		dirty        bool
		firstDirtyAt time.Time
		debounceT    *time.Timer
		debounceCh   <-chan time.Time
	)

	stopTimer := func() {
		if debounceT != nil {
			if !debounceT.Stop() {
				select {
				case <-debounceT.C:
				default:
				}
			}
			debounceCh = nil
		}
	}

	flush := func() {
		stopTimer()
		if !dirty {
			return
		}
		paths := make([]string, 0, len(pendingPaths))
		for p := range pendingPaths {
			paths = append(paths, p)
		}
		sort.Strings(paths)
		batch := Batch{
			Paths:      paths,
			GitChanged: gitChanged,
			Overflow:   overflow,
		}
		clear(pendingPaths)
		gitChanged = false
		overflow = false
		dirty = false
		firstDirtyAt = time.Time{}

		if w.onBatch != nil && (len(batch.Paths) > 0 || batch.GitChanged || batch.Overflow) {
			w.onBatch(batch)
		}
	}

	scheduleFlush := func() {
		now := time.Now()
		if !dirty {
			dirty = true
			firstDirtyAt = now
		}
		if now.Sub(firstDirtyAt) >= w.maxWait {
			flush()
			return
		}
		remaining := w.maxWait - now.Sub(firstDirtyAt)
		wait := min(w.debounce, remaining)
		if debounceT == nil {
			debounceT = time.NewTimer(wait)
		} else {
			if !debounceT.Stop() {
				select {
				case <-debounceT.C:
				default:
				}
			}
			debounceT.Reset(wait)
		}
		debounceCh = debounceT.C
	}

	defer stopTimer()

	for {
		select {
		case ev, ok := <-w.fsw.Events:
			if !ok {
				// Exit cleanly without invoking onBatch during Close().
				return
			}
			// Ignore pure Chmod noise (Spotlight/indexer/atime touches on macOS).
			if ev.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Remove|fsnotify.Rename) == 0 {
				continue
			}
			rel, ok := w.relPathForEvent(ev.Name)
			if !ok {
				continue
			}
			if isGitSentinelPath(rel) {
				gitChanged = true
				scheduleFlush()
				continue
			}
			if isIgnoredEventPath(rel, w.projectDir) {
				continue
			}
			if len(pendingPaths) < w.maxBatchPaths {
				pendingPaths[rel] = struct{}{}
			} else if _, exists := pendingPaths[rel]; !exists {
				overflow = true
			}
			scheduleFlush()

		case err, ok := <-w.fsw.Errors:
			if !ok {
				return
			}
			if err != nil {
				slog.Debug("fswatch: fsnotify error", "error", err)
				overflow = true
				scheduleFlush()
			}

		case <-debounceCh:
			flush()
		}
	}
}

func (w *Watcher) resolveConfinedDir(cleanRel string) (string, bool) {
	candidate := w.rootAbs
	if cleanRel != "" {
		candidate = filepath.Join(w.rootAbs, filepath.FromSlash(cleanRel))
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", false
	}
	resolved = filepath.Clean(resolved)
	if !isWithinRoot(w.rootAbs, resolved, w.isWindows) {
		return "", false
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", false
	}
	return resolved, true
}

// isBlockedResolvedDir re-applies the blocked-subtree policy to a directory
// after symlink resolution. The lexical isBlockedRelPath check on the request
// alone is not enough: an in-workspace symlink such as `link ->
// .sagittarius/trash` passes the lexical check yet resolves into a subtree the
// watcher must never spend OS watches on (trash/snapshot churn, cloud-storage
// mounts). The workspace root itself is never blocked.
func (w *Watcher) isBlockedResolvedDir(absDir string) bool {
	resolvedRel, ok := w.relPathForEvent(absDir)
	if !ok {
		return false
	}
	return isBlockedRelPath(resolvedRel, w.projectDir)
}

func (w *Watcher) relPathForEvent(evName string) (string, bool) {
	if evName == "" {
		return "", false
	}
	cleaned := filepath.Clean(evName)
	if !isWithinRoot(w.rootAbs, cleaned, w.isWindows) {
		return "", false
	}
	rel, err := filepath.Rel(w.rootAbs, cleaned)
	if err != nil {
		return "", false
	}
	if rel == "." {
		return "", false
	}
	slashRel := filepath.ToSlash(rel)
	if slashRel == ".." || strings.HasPrefix(slashRel, "../") {
		return "", false
	}
	return slashRel, true
}

func cleanRelPath(raw string, allowRoot bool) (string, bool) {
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return "", false
		}
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "." {
		return "", allowRoot
	}
	if strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "\\") || strings.HasPrefix(trimmed, "~") {
		return "", false
	}
	if len(trimmed) >= 2 && isASCIIAlpha(trimmed[0]) && trimmed[1] == ':' {
		return "", false
	}
	normalized := strings.ReplaceAll(trimmed, "\\", "/")
	parts := strings.Split(normalized, "/")
	out := make([]string, 0, len(parts))
	for _, seg := range parts {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			return "", false
		}
		out = append(out, seg)
	}
	if len(out) == 0 {
		return "", allowRoot
	}
	return strings.Join(out, "/"), true
}

const defaultWatchProjectDir = ".sagittarius"

func normalizeWatchProjectDir(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || trimmed == "." || trimmed == ".." || strings.ContainsAny(trimmed, `/\:`) {
		return defaultWatchProjectDir
	}
	return trimmed
}

func isBlockedRelPath(rel, projectDir string) bool {
	if rel == "" {
		return false
	}
	lower := strings.ToLower(rel)
	if hasBlockedInternalSubtree(lower, defaultWatchProjectDir) {
		return true
	}
	pdir := strings.ToLower(normalizeWatchProjectDir(projectDir))
	if pdir != defaultWatchProjectDir && hasBlockedInternalSubtree(lower, pdir) {
		return true
	}
	if lower == "library/cloudstorage" || strings.HasPrefix(lower, "library/cloudstorage/") {
		return true
	}
	return false
}

func hasBlockedInternalSubtree(lowerRel, lowerDir string) bool {
	trash := lowerDir + "/trash"
	if lowerRel == trash || strings.HasPrefix(lowerRel, trash+"/") {
		return true
	}
	snaps := lowerDir + "/snapshots"
	return lowerRel == snaps || strings.HasPrefix(lowerRel, snaps+"/")
}

func isGitSentinelPath(rel string) bool {
	switch rel {
	case ".git/HEAD", ".git/index", ".git/MERGE_HEAD", ".git/REBASE_HEAD", ".git/FETCH_HEAD", ".git/CHERRY_PICK_HEAD", ".git/ORIG_HEAD", ".git/packed-refs":
		return true
	}
	if strings.HasPrefix(rel, ".git/refs/heads/") && !strings.HasSuffix(rel, ".lock") {
		return true
	}
	return false
}

func isIgnoredEventPath(rel, projectDir string) bool {
	if isBlockedRelPath(rel, projectDir) {
		return true
	}
	if rel == ".git" || strings.HasPrefix(rel, ".git/") {
		// Non-sentinel .git paths (.git/index.lock, .git/objects, .git/logs) are noise.
		return true
	}
	base := path.Base(rel)
	if base == ".DS_Store" || strings.HasSuffix(base, ".swp") || strings.HasSuffix(base, ".swx") || strings.HasSuffix(base, "~") {
		return true
	}
	return false
}

func isWithinRoot(rootAbs, targetAbs string, caseInsensitive bool) bool {
	if caseInsensitive {
		r := strings.ToLower(rootAbs)
		t := strings.ToLower(targetAbs)
		if t == r {
			return true
		}
		sep := string(filepath.Separator)
		if !strings.HasSuffix(r, sep) {
			r += sep
		}
		return strings.HasPrefix(t, r)
	}
	if targetAbs == rootAbs {
		return true
	}
	sep := string(filepath.Separator)
	prefix := rootAbs
	if !strings.HasSuffix(prefix, sep) {
		prefix += sep
	}
	return strings.HasPrefix(targetAbs, prefix)
}

func dirExceedsEntries(absDir string, limit int) bool {
	f, err := os.Open(absDir)
	if err != nil {
		return false
	}
	// Read-only directory handle; close error cannot affect entry count check.
	defer func() { _ = f.Close() }()
	// ReadDir(limit + 1) stops as soon as we prove the directory exceeds limit.
	entries, err := f.ReadDir(limit + 1)
	if err != nil {
		return false
	}
	return len(entries) > limit
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}
