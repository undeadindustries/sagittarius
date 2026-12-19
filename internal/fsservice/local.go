package fsservice

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

const (
	gitIndexTimeout  = 10 * time.Second
	gitStatusTimeout = 5 * time.Second
	maxGitIndexBytes = 16 * 1024 * 1024
)

// LocalBackend serves workspace-confined fs/* calls over a kernel-enforced
// *os.Root handle on the local filesystem.
type LocalBackend struct {
	absRoot    string
	projectDir string
	osRoot     *os.Root
	gitEnv     []string
}

// OpenLocal opens canonicalized directory workDir under *os.Root confinement
// using the default ".sagittarius" project directory name.
func OpenLocal(workDir string, baseEnv []string) (*LocalBackend, error) {
	return openLocalWithDir(workDir, tools.SagittariusDirName, baseEnv)
}

// OpenLocalWithDir opens canonicalized directory root under *os.Root
// confinement using projectDir as the active project metadata directory name
// (defaulting to ".sagittarius" when blank).
func OpenLocalWithDir(root, projectDir string, baseEnv []string) (Backend, error) {
	b, err := openLocalWithDir(root, projectDir, baseEnv)
	if err != nil {
		return nil, err
	}
	return b, nil
}

func openLocalWithDir(workDir, projectDir string, baseEnv []string) (*LocalBackend, error) {
	trimmed := strings.TrimSpace(workDir)
	if trimmed == "" || !filepath.IsAbs(trimmed) {
		return nil, rpcErr(protocol.ErrCodeWorkspaceReq, "workspace root must be an absolute path")
	}
	clean := filepath.Clean(trimmed)
	real, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return nil, mapFSError("open workspace", trimmed, err)
	}
	fi, err := os.Stat(real)
	if err != nil {
		return nil, mapFSError("open workspace", real, err)
	}
	if !fi.IsDir() {
		return nil, rpcErr(protocol.ErrCodeWorkspaceReq, fmt.Sprintf("%s is not a directory", real))
	}
	r, err := os.OpenRoot(real)
	if err != nil {
		return nil, mapFSError("open root", real, err)
	}
	return &LocalBackend{
		absRoot:    real,
		projectDir: normalizeProjectDir(projectDir),
		osRoot:     r,
		gitEnv:     withGitNoLocks(baseEnv),
	}, nil
}

func (b *LocalBackend) projectDirName() string {
	return normalizeProjectDir(b.projectDir)
}

func (b *LocalBackend) trashRelDir() string {
	return path.Join(b.projectDirName(), "trash")
}

// Root returns the canonical absolute root path of b.
func (b *LocalBackend) Root() string { return b.absRoot }

// Close releases the underlying *os.Root descriptor.
func (b *LocalBackend) Close() error {
	if b == nil || b.osRoot == nil {
		return nil
	}
	return b.osRoot.Close()
}

// List returns one sorted page of directory entries under in.Path.
func (b *LocalBackend) List(ctx context.Context, in protocol.FSListParams) (*protocol.FSListResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, mapFSError("list", in.Path, err)
	}
	rel, err := CleanRelPathFor(in.Path, true, runtime.GOOS == "windows", b.projectDirName())
	if err != nil {
		return nil, err
	}
	resolvedDir, err := b.resolveReadableRel(rel, true)
	if err != nil {
		return nil, err
	}
	osRel := toOSRel(resolvedDir)
	f, err := b.osRoot.Open(osRel)
	if err != nil {
		return nil, mapFSError("list", rel, err)
	}
	defer func() { _ = f.Close() }()

	fi, err := f.Stat()
	if err != nil {
		return nil, mapFSError("list", rel, err)
	}
	if !fi.IsDir() {
		return nil, rpcErr(jsonrpc.ErrInvalidParams, fmt.Sprintf("list %s: not a directory", rel))
	}

	rawEntries, err := f.ReadDir(-1)
	if err != nil {
		return nil, mapFSError("list", rel, err)
	}

	entries := make([]protocol.FSEntry, 0, len(rawEntries))
	for _, de := range rawEntries {
		if err := ctx.Err(); err != nil {
			return nil, mapFSError("list", rel, err)
		}
		name := de.Name()
		if ShouldSkipListingEntryFor(rel, name, b.projectDirName()) {
			continue
		}
		childRel := name
		if rel != "" {
			childRel = rel + "/" + name
		}
		childOSRel := toOSRel(childRel)
		entry := protocol.FSEntry{
			Name: name,
			Path: childRel,
			Kind: classifyDirEntryKind(de.Type()),
		}
		if entry.Kind == "symlink" {
			entry.Target = b.classifySymlinkTarget(childRel, childOSRel)
			if linkDest, rlErr := b.osRoot.Readlink(childOSRel); rlErr == nil {
				entry.LinkTarget = filepath.ToSlash(linkDest)
			}
		}
		entries = append(entries, entry)
	}

	slices.SortFunc(entries, CompareFSEntries)
	total := len(entries)
	offset, limit := normalizeListPaging(in.Offset, in.Limit)
	if offset >= total {
		return &protocol.FSListResult{
			Path:      rel,
			Entries:   []protocol.FSEntry{},
			Total:     total,
			Truncated: total > 0 && offset > 0,
		}, nil
	}
	end := min(offset+limit, total)
	page := entries[offset:end]
	for i := range page {
		childOSRel := toOSRel(page[i].Path)
		if lfi, lErr := b.osRoot.Lstat(childOSRel); lErr == nil {
			page[i].Size = lfi.Size()
			page[i].Mode = uint32(lfi.Mode().Perm())
			page[i].MtimeNano = lfi.ModTime().UnixNano()
			if page[i].Kind == "symlink" && page[i].Target == "file" {
				if tfi, tErr := b.osRoot.Stat(childOSRel); tErr == nil {
					page[i].Size = tfi.Size()
					page[i].MtimeNano = tfi.ModTime().UnixNano()
				}
			}
		}
	}
	return &protocol.FSListResult{
		Path:      rel,
		Entries:   page,
		Total:     total,
		Truncated: end < total,
	}, nil
}

// Stat inspects one entry (or "" for the workspace root) without following a
// trailing symlink out of the root.
func (b *LocalBackend) Stat(ctx context.Context, in protocol.FSStatParams) (*protocol.FSStatResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, mapFSError("stat", in.Path, err)
	}
	rel, err := CleanRelPathFor(in.Path, true, runtime.GOOS == "windows", b.projectDirName())
	if err != nil {
		return nil, err
	}
	if rel == "" {
		fi, sErr := b.osRoot.Stat(".")
		if sErr != nil {
			return nil, mapFSError("stat", ".", sErr)
		}
		return &protocol.FSStatResult{
			Entry: protocol.FSEntry{
				Name:      filepath.Base(b.absRoot),
				Path:      "",
				Kind:      "dir",
				Size:      fi.Size(),
				Mode:      uint32(fi.Mode().Perm()),
				MtimeNano: fi.ModTime().UnixNano(),
			},
			AbsPath: b.absRoot,
		}, nil
	}
	// Verify ancestor directories stay within osRoot and do not traverse into
	// protected internal directories before Lstat on the leaf.
	resolvedLeafRel, err := b.resolveReadableRel(rel, false)
	if err != nil {
		return nil, err
	}
	if parent := path.Dir(resolvedLeafRel); parent != "." && parent != "" {
		pfi, pErr := b.osRoot.Stat(toOSRel(parent))
		if pErr != nil {
			return nil, mapFSError("stat", rel, pErr)
		}
		if !pfi.IsDir() {
			return nil, rpcErrWithKind(jsonrpc.ErrInvalidParams, "not_exist", fmt.Sprintf("stat %s: parent is not a directory", rel))
		}
	}
	osRel := toOSRel(resolvedLeafRel)
	lfi, err := b.osRoot.Lstat(osRel)
	if err != nil {
		return nil, mapFSError("stat", rel, err)
	}
	entry := b.entryFromLstat(rel, osRel, lfi)
	out := &protocol.FSStatResult{
		Entry:   entry,
		AbsPath: filepath.Join(b.absRoot, filepath.FromSlash(resolvedLeafRel)),
	}
	if in.IncludeHash && (entry.Kind == "file" || (entry.Kind == "symlink" && entry.Target == "file")) {
		if _, rErr := b.resolveReadableRel(rel, true); rErr == nil {
			if h, hErr := b.hashCappedFile(osRel); hErr == nil {
				out.Hash = h
			}
		}
	}
	return out, nil
}

// StatBatch stats up to protocol.MaxFSStatBatchPaths paths in one call.
func (b *LocalBackend) StatBatch(ctx context.Context, in protocol.FSStatBatchParams) (*protocol.FSStatBatchResult, error) {
	if len(in.Paths) > protocol.MaxFSStatBatchPaths {
		return nil, rpcErr(jsonrpc.ErrInvalidParams, fmt.Sprintf("statBatch accepts at most %d paths", protocol.MaxFSStatBatchPaths))
	}
	out := &protocol.FSStatBatchResult{
		Entries: make(map[string]protocol.FSEntry, len(in.Paths)),
	}
	for _, raw := range in.Paths {
		if err := ctx.Err(); err != nil {
			return nil, mapFSError("statBatch", raw, err)
		}
		if strings.TrimSpace(raw) == "" {
			continue
		}
		rel, err := CleanRelPathFor(raw, true, runtime.GOOS == "windows", b.projectDirName())
		if err != nil {
			return nil, err
		}
		st, err := b.Stat(ctx, protocol.FSStatParams{Ref: in.Ref, Path: rel})
		if err != nil {
			if rpc, ok := errors.AsType[*jsonrpc.RPCError](err); ok && rpc.Code == jsonrpc.ErrInvalidParams {
				out.Missing = append(out.Missing, rel)
				continue
			}
			return nil, err
		}
		out.Entries[rel] = st.Entry
	}
	return out, nil
}

// Read reads a bounded slice of a regular file (or in-root file symlink).
func (b *LocalBackend) Read(ctx context.Context, in protocol.FSReadParams) (*protocol.FSReadResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, mapFSError("read", in.Path, err)
	}
	if in.Offset < 0 {
		return nil, rpcErr(jsonrpc.ErrInvalidParams, "offset must be >= 0")
	}
	rel, err := CleanRelPathFor(in.Path, false, runtime.GOOS == "windows", b.projectDirName())
	if err != nil {
		return nil, err
	}
	resolvedRel, err := b.resolveReadableRel(rel, true)
	if err != nil {
		return nil, err
	}
	osRel := toOSRel(resolvedRel)
	f, err := b.osRoot.Open(osRel)
	if err != nil {
		return nil, mapFSError("read", rel, err)
	}
	defer func() { _ = f.Close() }()

	fi, err := f.Stat()
	if err != nil {
		return nil, mapFSError("read", rel, err)
	}
	if fi.IsDir() {
		return nil, rpcErr(jsonrpc.ErrInvalidParams, fmt.Sprintf("read %s: path is a directory", rel))
	}
	if !fi.Mode().IsRegular() {
		return nil, rpcErr(jsonrpc.ErrInvalidParams, fmt.Sprintf("read %s: not a regular file", rel))
	}

	maxLen := normalizeReadLength(in.Length)
	totalSize := fi.Size()
	if in.Offset > 0 {
		if _, err := f.Seek(in.Offset, io.SeekStart); err != nil {
			return nil, mapFSError("read", rel, err)
		}
	}

	var buf []byte
	if in.Offset < totalSize {
		want := int(min(int64(maxLen)+1, totalSize-in.Offset))
		buf = make([]byte, want)
		n, rErr := io.ReadFull(f, buf)
		if rErr != nil && !errors.Is(rErr, io.EOF) && !errors.Is(rErr, io.ErrUnexpectedEOF) {
			return nil, mapFSError("read", rel, rErr)
		}
		buf = buf[:n]
	}

	truncated := len(buf) > maxLen || in.Offset+int64(min(len(buf), maxLen)) < totalSize
	if len(buf) > maxLen {
		buf = buf[:maxLen]
	}

	hashHex := ""
	if in.Offset == 0 && !truncated {
		sum := sha256.Sum256(buf)
		hashHex = hex.EncodeToString(sum[:])
	}
	if in.Raw {
		return &protocol.FSReadResult{
			Path:      rel,
			Data:      buf,
			Encoding:  "raw",
			Size:      totalSize,
			MtimeNano: fi.ModTime().UnixNano(),
			Hash:      hashHex,
			Truncated: truncated,
		}, nil
	}
	dec := DecodeReadChunk(buf, in.Offset, truncated)
	return &protocol.FSReadResult{
		Path:      rel,
		Text:      dec.Text,
		Data:      dec.Data,
		Encoding:  dec.Encoding,
		EOL:       dec.EOL,
		BOM:       dec.BOM,
		Binary:    dec.Binary,
		Size:      totalSize,
		MtimeNano: fi.ModTime().UnixNano(),
		Hash:      hashHex,
		Truncated: truncated,
	}, nil
}

// Index lists non-ignored workspace file paths using git ls-files when inside a
// Git worktree, falling back to a bounded *os.Root walk.
func (b *LocalBackend) Index(ctx context.Context) (*protocol.FSIndexResult, error) {
	if paths, truncated, ok := b.gitIndex(ctx); ok {
		return &protocol.FSIndexResult{
			Paths:     paths,
			Truncated: truncated,
			Source:    "git",
		}, nil
	}
	paths := make([]string, 0, 256)
	truncated := false
	stopWalk := errors.New("index limit reached")

	err := fs.WalkDir(b.osRoot.FS(), ".", func(p string, d fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			return nil
		}
		if p == "." {
			return nil
		}
		slashP := filepath.ToSlash(p)
		parentRel := ""
		if dir := path.Dir(slashP); dir != "." {
			parentRel = dir
		}
		if ShouldSkipListingEntryFor(parentRel, d.Name(), b.projectDirName()) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if DefaultWalkSkipDirs[d.Name()] || slashP == "Library/CloudStorage" {
				return fs.SkipDir
			}
			return nil
		}
		if len(paths) >= protocol.MaxFSIndexPaths {
			truncated = true
			return stopWalk
		}
		paths = append(paths, slashP)
		return nil
	})
	if err != nil && !errors.Is(err, stopWalk) {
		return nil, mapFSError("index", "", err)
	}
	return &protocol.FSIndexResult{
		Paths:     paths,
		Truncated: truncated,
		Source:    "walk",
	}, nil
}

// GitStatus runs git status --porcelain=v2 -z --branch --ignored=matching on
// the workspace root, returning IsRepo: false when outside a Git worktree.
func (b *LocalBackend) GitStatus(ctx context.Context) (*protocol.FSGitStatusResult, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, gitStatusTimeout)
	defer cancel()

	out := &cappedBuffer{limit: protocol.MaxFSGitStatusBytes}
	cmd := exec.CommandContext(cmdCtx, "git", "status", "--porcelain=v2", "-z", "--branch", "--ignored=matching", "-unormal")
	cmd.Dir = b.absRoot
	cmd.Env = b.gitEnv
	cmd.Stdout = out
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, mapFSError("gitStatus", "", ctx.Err())
		}
		return &protocol.FSGitStatusResult{IsRepo: false}, nil
	}
	parsed := ParseGitStatusPorcelainV2For(out.buf.Bytes(), out.truncated, b.projectDirName())
	return &parsed, nil
}

func (b *LocalBackend) gitIndex(ctx context.Context) ([]string, bool, bool) {
	cmdCtx, cancel := context.WithTimeout(ctx, gitIndexTimeout)
	defer cancel()

	out := &cappedBuffer{limit: maxGitIndexBytes}
	cmd := exec.CommandContext(cmdCtx, "git", "ls-files", "-z", "-co", "--exclude-standard")
	cmd.Dir = b.absRoot
	cmd.Env = b.gitEnv
	cmd.Stdout = out
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return nil, false, false
	}
	return parseGitLsFilesNUL(out.buf.Bytes(), out.truncated, b.projectDirName())
}

func parseGitLsFilesNUL(raw []byte, byteTruncated bool, projectDir string) ([]string, bool, bool) {
	tokens := bytes.Split(raw, []byte{0})
	paths := make([]string, 0, len(tokens))
	truncated := byteTruncated
	for _, tok := range tokens {
		if len(tok) == 0 {
			continue
		}
		p := cleanGitRel(string(tok))
		if p == "" || IsProtectedInternalRelFor(p, projectDir) {
			continue
		}
		if len(paths) >= protocol.MaxFSIndexPaths {
			truncated = true
			break
		}
		paths = append(paths, p)
	}
	return paths, truncated, true
}

func (b *LocalBackend) classifySymlinkTarget(slashRel, osRel string) string {
	resolved, _, rErr := b.resolveInRoot(slashRel, true)
	if rErr != nil {
		if rpc, ok := errors.AsType[*jsonrpc.RPCError](rErr); ok && rpc.Code == protocol.ErrCodePermissionDenied {
			return "outside"
		}
		return "broken"
	}
	if IsProtectedInternalRelFor(resolved, b.projectDirName()) {
		return "outside"
	}
	fi, err := b.osRoot.Stat(toOSRel(resolved))
	if err == nil {
		if fi.IsDir() {
			return "dir"
		}
		return "file"
	}
	if strings.Contains(strings.ToLower(err.Error()), "escapes from parent") {
		return "outside"
	}
	if linkDest, lErr := b.osRoot.Readlink(osRel); lErr == nil && filepath.IsAbs(linkDest) {
		return "outside"
	}
	return "broken"
}

func (b *LocalBackend) entryFromLstat(rel, osRel string, lfi fs.FileInfo) protocol.FSEntry {
	kind := classifyDirEntryKind(lfi.Mode().Type())
	entry := protocol.FSEntry{
		Name:      path.Base(rel),
		Path:      rel,
		Kind:      kind,
		Size:      lfi.Size(),
		Mode:      uint32(lfi.Mode().Perm()),
		MtimeNano: lfi.ModTime().UnixNano(),
	}
	if kind == "symlink" {
		entry.Target = b.classifySymlinkTarget(rel, osRel)
		if linkDest, rlErr := b.osRoot.Readlink(osRel); rlErr == nil {
			entry.LinkTarget = filepath.ToSlash(linkDest)
		}
		if entry.Target == "file" {
			if tfi, tErr := b.osRoot.Stat(osRel); tErr == nil {
				entry.Size = tfi.Size()
				entry.MtimeNano = tfi.ModTime().UnixNano()
			}
		}
	}
	return entry
}

// resolveInRoot resolves intra-workspace symlinks component-by-component inside
// b.osRoot up to maxSymlinkHops, rejecting any escape outside b.absRoot.
// When followLeaf is false, ancestor directory symlinks are resolved while a
// trailing leaf symlink is preserved as the leaf entry itself.
func (b *LocalBackend) resolveInRoot(rel string, followLeaf bool) (string, bool, error) {
	if rel == "" || rel == "." {
		return "", false, nil
	}
	queue := strings.Split(rel, "/")
	cur := make([]string, 0, len(queue))
	hops := 0
	hadSymlink := false

	for len(queue) > 0 {
		seg := queue[0]
		queue = queue[1:]
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			if len(cur) == 0 {
				return "", hadSymlink, rpcErr(protocol.ErrCodePermissionDenied, fmt.Sprintf("%s: symlink escapes workspace root", rel))
			}
			cur = cur[:len(cur)-1]
			continue
		}

		isLeaf := len(queue) == 0
		candRel := seg
		if len(cur) > 0 {
			candRel = strings.Join(cur, "/") + "/" + seg
		}
		candOS := toOSRel(candRel)

		if isLeaf && !followLeaf {
			if _, lErr := b.osRoot.Lstat(candOS); lErr != nil && !errors.Is(lErr, fs.ErrNotExist) && !errors.Is(lErr, syscall.ENOTDIR) {
				return "", hadSymlink, mapFSError("resolve", rel, lErr)
			}
			cur = append(cur, seg)
			break
		}

		lfi, lErr := b.osRoot.Lstat(candOS)
		if lErr != nil {
			if errors.Is(lErr, fs.ErrNotExist) || errors.Is(lErr, syscall.ENOTDIR) {
				cur = append(cur, seg)
				for len(queue) > 0 {
					rem := queue[0]
					queue = queue[1:]
					if rem == "" || rem == "." {
						continue
					}
					if rem == ".." {
						if len(cur) == 0 {
							return "", hadSymlink, rpcErr(protocol.ErrCodePermissionDenied, fmt.Sprintf("%s: symlink escapes workspace root", rel))
						}
						cur = cur[:len(cur)-1]
						continue
					}
					cur = append(cur, rem)
				}
				break
			}
			return "", hadSymlink, mapFSError("resolve", rel, lErr)
		}

		if lfi.Mode()&fs.ModeSymlink != 0 {
			hadSymlink = true
			hops++
			if hops > maxSymlinkHops {
				return "", true, rpcErr(jsonrpc.ErrInvalidParams, fmt.Sprintf("%s: too many symlink hops", rel))
			}
			dest, rErr := b.osRoot.Readlink(candOS)
			if rErr != nil {
				return "", true, mapFSError("resolve", rel, rErr)
			}
			destSlash := filepath.ToSlash(dest)
			if strings.HasPrefix(destSlash, "/") || filepath.IsAbs(dest) || (len(destSlash) >= 2 && isASCIIAlpha(destSlash[0]) && destSlash[1] == ':') {
				return "", true, rpcErr(protocol.ErrCodePermissionDenied, fmt.Sprintf("%s: symlink escapes workspace root", rel))
			}
			queue = append(strings.Split(destSlash, "/"), queue...)
			continue
		}

		cur = append(cur, seg)
	}

	resolved := strings.Join(cur, "/")
	if runtime.GOOS == "windows" && resolved != "" {
		for _, part := range cur {
			if err := validateWindowsSegment(part); err != nil {
				return "", hadSymlink, err
			}
		}
	}
	return resolved, hadSymlink, nil
}

func (b *LocalBackend) resolveReadableRel(rel string, followLeaf bool) (string, error) {
	if rel == "" {
		return "", nil
	}
	resolved, _, err := b.resolveInRoot(rel, followLeaf)
	if err != nil {
		return "", err
	}
	if IsProtectedInternalRelFor(resolved, b.projectDirName()) {
		return "", rpcErr(protocol.ErrCodeFSProtected, "access to internal Sagittarius metadata is not allowed")
	}
	return resolved, nil
}

func (b *LocalBackend) resolveMutableRel(raw string, followLeaf bool) (rel, resolvedRel string, err error) {
	projectDir := b.projectDirName()
	rel, err = cleanMutableRelFor(raw, runtime.GOOS == "windows", b.absRoot, projectDir)
	if err != nil {
		return "", "", err
	}
	resolvedRel, _, err = b.resolveInRoot(rel, followLeaf)
	if err != nil {
		return "", "", err
	}
	if resolvedRel == "" || IsProtectedMutationRelFor(resolvedRel, projectDir) {
		return "", "", rpcErr(protocol.ErrCodeFSProtected, fmt.Sprintf("%s points to a protected path and cannot be modified", rel))
	}
	resolvedAbs := filepath.Join(b.absRoot, filepath.FromSlash(resolvedRel))
	if tools.IsProtectedEditPathFor(b.absRoot, resolvedAbs, projectDir, nil) {
		return "", "", rpcErr(protocol.ErrCodeFSProtected, fmt.Sprintf("%s points to a protected path and cannot be modified", rel))
	}
	return rel, resolvedRel, nil
}

func (b *LocalBackend) hashCappedFile(osRel string) (string, error) {
	f, err := b.osRoot.Open(osRel)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() || fi.Size() > protocol.MaxFSReadChunkBytes {
		return "", fmt.Errorf("skip hash")
	}
	h := sha256.New()
	if _, err := io.CopyN(h, f, fi.Size()); err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func classifyDirEntryKind(t fs.FileMode) string {
	switch {
	case t&fs.ModeSymlink != 0:
		return "symlink"
	case t.IsDir():
		return "dir"
	default:
		return "file"
	}
}

func toOSRel(slashRel string) string {
	if slashRel == "" {
		return "."
	}
	return filepath.FromSlash(slashRel)
}

func withGitNoLocks(base []string) []string {
	env := base
	if len(env) == 0 {
		env = os.Environ()
	}
	out := make([]string, 0, len(env)+2)
	for _, kv := range env {
		if strings.HasPrefix(kv, "GIT_OPTIONAL_LOCKS=") || strings.HasPrefix(kv, "GIT_TERMINAL_PROMPT=") {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
}
