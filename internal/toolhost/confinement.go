package toolhost

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

const staleTempFileAge = time.Hour

// errorKind tags filesystem error classifications in RPCError.Data so
// RemoteHost maps wire errors back to fs.ErrNotExist / fs.ErrPermission /
// fs.ErrExist / fs.ErrInvalid accurately.
type errorData struct {
	Kind string `json:"kind,omitempty"`
}

func rpcPermDenied(msg string) *jsonrpc.RPCError {
	return &jsonrpc.RPCError{
		Code:    protocol.ErrCodePermissionDenied,
		Message: msg,
		Data:    errorData{Kind: "confinement"},
	}
}

func classifyFSError(op, p string, err error) error {
	if err == nil {
		return nil
	}
	if rpcErr, ok := errors.AsType[*jsonrpc.RPCError](err); ok {
		return rpcErr
	}
	// Go's os.Root surfaces path/symlink escapes with "path escapes from parent".
	if isRootEscapeError(err) {
		return rpcPermDenied(fmt.Sprintf("%s %s: path escapes confined workspace root", op, p))
	}
	switch {
	case errors.Is(err, fs.ErrPermission):
		return &jsonrpc.RPCError{
			Code:    protocol.ErrCodePermissionDenied,
			Message: err.Error(),
			Data:    errorData{Kind: "permission"},
		}
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		return &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInternal,
			Message: err.Error(),
			Data:    errorData{Kind: "not_exist"},
		}
	case errors.Is(err, fs.ErrExist):
		return &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInternal,
			Message: err.Error(),
			Data:    errorData{Kind: "exist"},
		}
	case errors.Is(err, fs.ErrInvalid):
		return &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInvalidParams,
			Message: err.Error(),
			Data:    errorData{Kind: "invalid"},
		}
	default:
		return &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInternal,
			Message: err.Error(),
		}
	}
}

func isRootEscapeError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "path escapes from parent") ||
		strings.Contains(msg, "invalid path")
}

// confinedMount pairs an absolute base directory with its kernel-confined
// *os.Root handle. aliases holds both the symlink-resolved path and the
// caller's cleaned logical path (for example /var/... vs /private/var/... on
// macOS or /home/... vs /mnt/home/... on cluster nodes).
type confinedMount struct {
	abs       string
	aliases   []string
	root      *os.Root
	readOnly  bool
	workspace bool
}

func mountAliases(logical, canonical string) []string {
	if logical == "" || logical == canonical {
		return []string{canonical}
	}
	return []string{canonical, logical}
}

// sandbox enforces workspace and scratch-directory confinement using os.Root.
type sandbox struct {
	wsRoot         string
	homeDir        string
	globalDir      string
	tempDir        string
	enforce        bool
	projectDir     string
	protectedGlobs []string
	mounts         []confinedMount
	sagHomeAbs     string
	sagHomeAliases []string
	sagHomeRoot    *os.Root
}

func openSandbox(wsRoot, homeDir string, enforce bool, extraAllowedRoots []string) (*sandbox, error) {
	logicalWS := filepath.Clean(wsRoot)
	cleanWS, err := filepath.EvalSymlinks(logicalWS)
	if err != nil {
		return nil, fmt.Errorf("toolhost: eval workspace root %q: %w", wsRoot, err)
	}
	info, err := os.Stat(cleanWS)
	if err != nil {
		return nil, fmt.Errorf("toolhost: stat workspace root %q: %w", cleanWS, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("toolhost: workspace root %q is not a directory", cleanWS)
	}

	wsOSRoot, err := os.OpenRoot(cleanWS)
	if err != nil {
		return nil, fmt.Errorf("toolhost: open os.Root %q: %w", cleanWS, err)
	}
	mounts := []confinedMount{{
		abs:       cleanWS,
		aliases:   mountAliases(logicalWS, cleanWS),
		root:      wsOSRoot,
		workspace: true,
	}}

	var sagHomeAbs string
	var sagHomeAliases []string
	var sagHomeRoot *os.Root
	var globalDir string
	var tempDir string

	closeMounts := func() {
		for _, m := range mounts {
			_ = m.root.Close()
		}
		if sagHomeRoot != nil {
			_ = sagHomeRoot.Close()
		}
	}

	if strings.TrimSpace(homeDir) != "" {
		logicalSagHome := resolveSandboxGlobalDir(homeDir)
		globalDir = logicalSagHome
		if err := os.MkdirAll(logicalSagHome, 0o700); err == nil {
			if realSagHome, rErr := filepath.EvalSymlinks(logicalSagHome); rErr == nil {
				if r, oErr := os.OpenRoot(realSagHome); oErr == nil {
					sagHomeAbs = realSagHome
					sagHomeAliases = mountAliases(logicalSagHome, realSagHome)
					sagHomeRoot = r
				}
			}
		}
		logicalTmp := filepath.Clean(filepath.Join(logicalSagHome, "tmp"))
		if err := os.MkdirAll(logicalTmp, 0o700); err == nil {
			if realTmp, rErr := filepath.EvalSymlinks(logicalTmp); rErr == nil {
				if r, oErr := os.OpenRoot(realTmp); oErr == nil {
					mounts = append(mounts, confinedMount{
						abs:     realTmp,
						aliases: mountAliases(logicalTmp, realTmp),
						root:    r,
					})
					tempDir = realTmp
				}
			}
		}
		logicalSkills := filepath.Clean(filepath.Join(logicalSagHome, "cache", "skills"))
		if err := os.MkdirAll(logicalSkills, 0o700); err == nil {
			if realSkills, rErr := filepath.EvalSymlinks(logicalSkills); rErr == nil {
				if r, oErr := os.OpenRoot(realSkills); oErr == nil {
					mounts = append(mounts, confinedMount{
						abs:     realSkills,
						aliases: mountAliases(logicalSkills, realSkills),
						root:    r,
					})
				}
			}
		}
	}

	// If <home>/.sagittarius/tmp could not be created (for example, service
	// accounts like www-data whose home is root-owned /var/www 0755), fall back
	// to a dedicated owner-only scratch subdirectory under os.TempDir().
	if tempDir == "" {
		if m, ok := openFallbackScratchMount(); ok {
			mounts = append(mounts, m)
			tempDir = m.abs
		}
	}

	for _, rawExtra := range extraAllowedRoots {
		if strings.TrimSpace(rawExtra) == "" {
			continue
		}
		logicalExtra := filepath.Clean(rawExtra)
		realExtra, rErr := filepath.EvalSymlinks(logicalExtra)
		if rErr != nil {
			continue
		}
		r, oErr := os.OpenRoot(realExtra)
		if oErr != nil {
			closeMounts()
			return nil, fmt.Errorf("toolhost: open allowed root %q: %w", realExtra, oErr)
		}
		mounts = append(mounts, confinedMount{
			abs:     realExtra,
			aliases: mountAliases(logicalExtra, realExtra),
			root:    r,
		})
	}

	return &sandbox{
		wsRoot:         cleanWS,
		homeDir:        strings.TrimSpace(homeDir),
		globalDir:      globalDir,
		tempDir:        tempDir,
		enforce:        enforce,
		projectDir:     tools.SagittariusDirName,
		mounts:         mounts,
		sagHomeAbs:     sagHomeAbs,
		sagHomeAliases: sagHomeAliases,
		sagHomeRoot:    sagHomeRoot,
	}, nil
}

// resolveSandboxGlobalDir resolves the active global Sagittarius directory for
// homeDir, following <homeDir>/.sagittarius/home.json (written by
// paths.globalDir) and falling back to <homeDir>/.sagittarius when unset or
// invalid.
func resolveSandboxGlobalDir(homeDir string) string {
	cleanHome := filepath.Clean(strings.TrimSpace(homeDir))
	canonical := filepath.Join(cleanHome, config.SagittariusDir)
	ptrPath := filepath.Join(canonical, config.HomePointerFileName)
	info, err := os.Lstat(ptrPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 64*1024 {
		return canonical
	}
	raw, err := os.ReadFile(ptrPath)
	if err != nil {
		return canonical
	}
	var ptr config.HomePointer
	if err := json.Unmarshal(raw, &ptr); err != nil {
		return canonical
	}
	target := strings.TrimSpace(ptr.GlobalDir)
	if target == "" {
		return canonical
	}
	if strings.HasPrefix(target, "~/") || strings.HasPrefix(target, `~\`) {
		target = filepath.Join(cleanHome, filepath.FromSlash(strings.ReplaceAll(target[2:], `\`, "/")))
	}
	if !filepath.IsAbs(target) {
		return canonical
	}
	cleanTarget := filepath.Clean(target)
	if filepath.Dir(cleanTarget) == cleanTarget || cleanTarget == cleanHome {
		return canonical
	}
	return cleanTarget
}

func (s *sandbox) projectDirName() string {
	return normalizeHostProjectDir(s.projectDir)
}

func (s *sandbox) Close() error {
	var first error
	for _, m := range s.mounts {
		if err := m.root.Close(); err != nil && first == nil {
			first = err
		}
	}
	if s.sagHomeRoot != nil {
		if err := s.sagHomeRoot.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func (s *sandbox) mountAbsForRoot(r *os.Root) string {
	for _, m := range s.mounts {
		if m.root == r {
			return m.abs
		}
	}
	if s.sagHomeRoot != nil && s.sagHomeRoot == r {
		return s.sagHomeAbs
	}
	return ""
}

// absForResolved maps a resolved (root, rel) pair back to an absolute host path
// for host APIs that require one (WalkFiles, symbol index, process cwd). A nil
// root indicates rel is already an absolute path (unconfined mode or ancestor
// AGENTS.md).
func (s *sandbox) absForResolved(r *os.Root, rel string) (string, error) {
	if r == nil {
		return rel, nil
	}
	base := s.mountAbsForRoot(r)
	if base == "" {
		return "", fmt.Errorf("toolhost: no mount for resolved root")
	}
	return filepath.Join(base, rel), nil
}

func (s *sandbox) directSagHomeChild(abs string) (string, bool) {
	dir := filepath.Clean(filepath.Dir(abs))
	base := filepath.Base(abs)
	if base == "" || base == "." || base == ".." || strings.ContainsAny(base, `/\`) {
		return "", false
	}
	for _, alias := range s.sagHomeAliases {
		if dir == alias {
			return base, true
		}
	}
	return "", false
}

// resolveMount maps targetPath onto an open (*os.Root, relPath) pair.
// When write is true, protected paths (.sagittarius/snapshots, .git/hooks,
// .git/config, and policy ProtectedGlobs) are always rejected.
func (s *sandbox) resolveMount(targetPath string, write bool) (*os.Root, string, error) {
	if strings.TrimSpace(targetPath) == "" || strings.ContainsRune(targetPath, 0) {
		return nil, "", rpcPermDenied("invalid empty or NUL-containing path")
	}
	abs := targetPath
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(s.wsRoot, abs)
	}
	abs = filepath.Clean(abs)

	projectDir := s.projectDirName()
	if write && isProtectedHostWriteFor(s.wsRoot, abs, projectDir, s.protectedGlobs) {
		return nil, "", rpcPermDenied(fmt.Sprintf("writing to protected path %q is not allowed", targetPath))
	}

	for _, m := range s.mounts {
		for _, alias := range m.aliases {
			rel, ok := relWithin(alias, abs)
			if !ok {
				continue
			}
			if write && m.readOnly {
				return nil, "", rpcPermDenied(fmt.Sprintf("path %q is read-only", targetPath))
			}
			if write && m.workspace && isProtectedHostWriteFor(m.abs, filepath.Join(m.abs, rel), projectDir, s.protectedGlobs) {
				return nil, "", rpcPermDenied(fmt.Sprintf("writing to protected path %q is not allowed", targetPath))
			}
			return m.root, rel, nil
		}
	}

	if !s.enforce {
		return nil, abs, nil
	}

	// Permit read-only access to exact ancestor AGENTS.md files between homeDir
	// and wsRoot so upward standards discovery works without exposing sibling
	// directories or dotfiles.
	if !write && filepath.Base(abs) == "AGENTS.md" && s.isAllowedAncestorDir(filepath.Dir(abs)) {
		return nil, abs, nil
	}

	// Permit read-only access to top-level regular Markdown files inside
	// ~/.sagittarius (such as ~/.sagittarius/AGENTS.md and host reference docs
	// referenced by it) without exposing sagittarius-credentials.json,
	// settings.json, subdirectories (history/, logs/, tls/), or symlinks.
	if !write && s.sagHomeRoot != nil {
		if base, ok := s.directSagHomeChild(abs); ok && strings.EqualFold(filepath.Ext(base), ".md") {
			fi, lErr := s.sagHomeRoot.Lstat(base)
			if errors.Is(lErr, fs.ErrNotExist) {
				return s.sagHomeRoot, base, nil
			}
			if lErr == nil && fi.Mode().IsRegular() {
				return s.sagHomeRoot, base, nil
			}
			return nil, "", rpcPermDenied(fmt.Sprintf("path %q is not a regular Markdown file", targetPath))
		}
	}

	return nil, "", rpcPermDenied(fmt.Sprintf("path %q is outside confined workspace root %q", targetPath, s.wsRoot))
}

func (s *sandbox) isAllowedAncestorDir(dir string) bool {
	cleanDir := filepath.Clean(dir)
	if realDir, err := filepath.EvalSymlinks(cleanDir); err == nil {
		cleanDir = realDir
	}
	if _, ok := relWithin(cleanDir, s.wsRoot); !ok {
		return false
	}
	if s.homeDir != "" {
		cleanHome := filepath.Clean(s.homeDir)
		if realHome, err := filepath.EvalSymlinks(cleanHome); err == nil {
			cleanHome = realHome
		}
		if _, ok := relWithin(cleanHome, cleanDir); !ok {
			return false
		}
	}
	return true
}

const maxHostProjectDirLen = 64

// normalizeHostProjectDir validates a client-supplied HostPolicy.ProjectDirName
// as a safe single-segment directory name, failing closed to ".sagittarius" on
// blank or suspicious inputs (such as ".git", "..", separators, colons, trailing
// dots, or control characters) so an untrusted policy can never widen host
// trash write exemptions.
func normalizeHostProjectDir(raw string) string {
	name := strings.TrimSpace(raw)
	if name == "" || len(name) > maxHostProjectDirLen {
		return tools.SagittariusDirName
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return tools.SagittariusDirName
		}
	}
	if name == "." || name == ".." || strings.ContainsAny(name, `/\:`) || strings.HasSuffix(name, ".") || strings.EqualFold(name, ".git") {
		return tools.SagittariusDirName
	}
	if filepath.Base(name) != name {
		return tools.SagittariusDirName
	}
	return name
}

func isProtectedHostWrite(wsRoot, absPath string, extraGlobs []string) bool {
	return isProtectedHostWriteFor(wsRoot, absPath, tools.SagittariusDirName, extraGlobs)
}

func isProtectedHostWriteFor(wsRoot, absPath, projectDir string, extraGlobs []string) bool {
	if isAllowedHostTrashWriteFor(wsRoot, absPath, projectDir) {
		return false
	}
	return tools.IsProtectedEditPathFor(wsRoot, absPath, projectDir, extraGlobs)
}

// isAllowedHostTrashWriteFor permits the daemon's fsservice HostBackend to
// manage well-formed entries inside <wsRoot>/<projectDir>/trash (.gitignore,
// .sag-tmp-*, and t-<32hex> trash buckets) and the <projectDir> directory
// itself while keeping <projectDir>/snapshots, .sagittarius/{trash,snapshots},
// .git/hooks, .git/config, and arbitrary paths blocked. Agent tools remain
// blocked from <projectDir>/trash by ProjectBoundaryAllow in the scheduler.
func isAllowedHostTrashWriteFor(wsRoot, absPath, projectDir string) bool {
	rel, ok := relWithin(wsRoot, absPath)
	if !ok {
		return false
	}
	dir := normalizeHostProjectDir(projectDir)
	slash := filepath.ToSlash(rel)
	trashRoot := dir + "/trash"
	if slash == dir || slash == trashRoot || slash == trashRoot+"/.gitignore" {
		return true
	}
	prefix := trashRoot + "/"
	if !strings.HasPrefix(slash, prefix) {
		return false
	}
	rest := strings.TrimPrefix(slash, prefix)
	seg := rest
	if idx := strings.IndexByte(rest, '/'); idx >= 0 {
		seg = rest[:idx]
	}
	if strings.HasPrefix(seg, ".sag-tmp-") {
		return true
	}
	return isHexTrashBucketID(seg)
}

func isHexTrashBucketID(s string) bool {
	if len(s) != 34 || !strings.HasPrefix(s, "t-") {
		return false
	}
	for i := 2; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func relWithin(base, target string) (string, bool) {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return "", false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", false
	}
	return rel, true
}

// sweepStaleTempFiles removes orphaned `.sag-tmp-*` staged write files inside
// root older than staleTempFileAge.
func sweepStaleTempFiles(r *os.Root) {
	if r == nil {
		return
	}
	cutoff := time.Now().Add(-staleTempFileAge)
	_ = fs.WalkDir(r.FS(), ".", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if p != "." && (d.Name() == ".git" || d.Name() == "node_modules" || d.Name() == "vendor") {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasPrefix(d.Name(), ".sag-tmp-") {
			return nil
		}
		info, err := r.Lstat(p)
		if err != nil || !info.Mode().IsRegular() || info.ModTime().After(cutoff) {
			return nil
		}
		_ = r.Remove(p)
		return nil
	})
}
