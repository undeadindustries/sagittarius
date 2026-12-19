package fsservice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

// HostBackend serves workspace-confined fs/* calls over a tools.Host (such as a
// remote SSH `sagittarius proxy` lease) without requiring any new ToolHost RPCs.
type HostBackend struct {
	ws         *tools.Workspace
	host       tools.Host
	projectDir string
	windows    bool

	mu       sync.Mutex
	inFlight int
	closed   bool
	release  func()
}

// OpenHost constructs a HostBackend over host rooted at workDir using the
// default ".sagittarius" project directory name. When release is non-nil, Close
// invokes it once.
func OpenHost(ctx context.Context, workDir string, host tools.Host, release func()) (*HostBackend, error) {
	return openHostWithDir(ctx, workDir, tools.SagittariusDirName, host, release)
}

// OpenHostWithDir constructs a HostBackend over host rooted at root using
// projectDir as the active project metadata directory name (defaulting to
// ".sagittarius" when blank). When onClose is non-nil, Close invokes it once.
func OpenHostWithDir(ctx context.Context, root, projectDir string, host tools.Host, onClose func()) (Backend, error) {
	b, err := openHostWithDir(ctx, root, projectDir, host, onClose)
	if err != nil {
		return nil, err
	}
	return b, nil
}

func openHostWithDir(ctx context.Context, workDir, projectDir string, host tools.Host, release func()) (*HostBackend, error) {
	if host == nil {
		if release != nil {
			release()
		}
		return nil, rpcErr(jsonrpc.ErrInternal, "host backend requires a non-nil Host")
	}
	info, _ := host.Info(ctx)
	isWin := strings.EqualFold(info.OS, "windows")

	ws, err := runWithCtx(ctx, func() (*tools.Workspace, error) {
		return tools.NewWorkspace(workDir, host)
	})
	if err != nil {
		if release != nil {
			release()
		}
		return nil, mapFSError("open remote workspace", workDir, err)
	}
	dir := normalizeProjectDir(projectDir)
	ws.SetProjectDirName(dir)
	return &HostBackend{
		ws:         ws,
		host:       host,
		projectDir: dir,
		windows:    isWin,
		release:    release,
	}, nil
}

func (b *HostBackend) projectDirName() string {
	return normalizeProjectDir(b.projectDir)
}

func (b *HostBackend) trashRelDir() string {
	return path.Join(b.projectDirName(), "trash")
}

// Root returns the canonical workspace root resolved on the target host.
func (b *HostBackend) Root() string { return b.ws.Root() }

// Close marks b closed and releases any underlying remote pool lease and
// concurrency slot once all in-flight worker goroutines have exited.
func (b *HostBackend) Close() error {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	b.closed = true
	var rel func()
	if b.inFlight == 0 && b.release != nil {
		rel = b.release
		b.release = nil
	}
	b.mu.Unlock()
	if rel != nil {
		rel()
	}
	return nil
}

func (b *HostBackend) acquireOp() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return rpcErr(jsonrpc.ErrInternal, "host backend is closed")
	}
	b.inFlight++
	return nil
}

func (b *HostBackend) releaseOp() {
	b.mu.Lock()
	b.inFlight--
	var rel func()
	if b.closed && b.inFlight == 0 && b.release != nil {
		rel = b.release
		b.release = nil
	}
	b.mu.Unlock()
	if rel != nil {
		rel()
	}
}

func runHostOp[T any](ctx context.Context, b *HostBackend, fn func() (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if err := b.acquireOp(); err != nil {
		return zero, err
	}
	type res struct {
		val T
		err error
	}
	ch := make(chan res, 1)
	go func() {
		defer b.releaseOp()
		v, err := fn()
		ch <- res{val: v, err: err}
	}()
	select {
	case r := <-ch:
		return r.val, r.err
	case <-ctx.Done():
		return zero, ctx.Err()
	}
}

// List returns one sorted page of directory entries on the target host.
func (b *HostBackend) List(ctx context.Context, in protocol.FSListParams) (*protocol.FSListResult, error) {
	rel, err := CleanRelPathFor(in.Path, true, b.windows, b.projectDirName())
	if err != nil {
		return nil, err
	}
	return runHostOp(ctx, b, func() (*protocol.FSListResult, error) {
		dirAbs, rErr := b.resolveConfinedDir(rel)
		if rErr != nil {
			return nil, rErr
		}
		fi, sErr := b.host.Stat(dirAbs)
		if sErr != nil {
			return nil, mapFSError("list", rel, sErr)
		}
		if !fi.IsDir() {
			return nil, rpcErr(jsonrpc.ErrInvalidParams, fmt.Sprintf("list %s: not a directory", rel))
		}
		rawEntries, dErr := b.host.ReadDir(dirAbs)
		if dErr != nil {
			return nil, mapFSError("list", rel, dErr)
		}

		entries := make([]protocol.FSEntry, 0, len(rawEntries))
		for _, de := range rawEntries {
			name := de.Name()
			if ShouldSkipListingEntryFor(rel, name, b.projectDirName()) {
				continue
			}
			childRel := name
			if rel != "" {
				childRel = rel + "/" + name
			}
			entry := protocol.FSEntry{
				Name: name,
				Path: childRel,
				Kind: classifyDirEntryKind(de.Type()),
			}
			if info, iErr := de.Info(); iErr == nil {
				entry.Size = info.Size()
				entry.Mode = uint32(info.Mode().Perm())
				entry.MtimeNano = info.ModTime().UnixNano()
			}
			if entry.Kind == "symlink" {
				var targetFI fs.FileInfo
				entry.Target, entry.LinkTarget, targetFI = b.classifyHostSymlinkInfo(childRel)
				if entry.Target == "file" && targetFI != nil {
					entry.Size = targetFI.Size()
					entry.MtimeNano = targetFI.ModTime().UnixNano()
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
		return &protocol.FSListResult{
			Path:      rel,
			Entries:   entries[offset:end],
			Total:     total,
			Truncated: end < total,
		}, nil
	})
}

// Stat inspects one entry on the target host without following a trailing
// symlink outside the workspace root.
func (b *HostBackend) Stat(ctx context.Context, in protocol.FSStatParams) (*protocol.FSStatResult, error) {
	rel, err := CleanRelPathFor(in.Path, true, b.windows, b.projectDirName())
	if err != nil {
		return nil, err
	}
	return runHostOp(ctx, b, func() (*protocol.FSStatResult, error) {
		if rel == "" {
			fi, sErr := b.host.Stat(b.ws.Root())
			if sErr != nil {
				return nil, mapFSError("stat", ".", sErr)
			}
			return &protocol.FSStatResult{
				Entry: protocol.FSEntry{
					Name:      hostBaseName(b.ws.Root(), b.windows),
					Path:      "",
					Kind:      "dir",
					Size:      fi.Size(),
					Mode:      uint32(fi.Mode().Perm()),
					MtimeNano: fi.ModTime().UnixNano(),
				},
				AbsPath: b.ws.Root(),
			}, nil
		}
		parentRel := ""
		if p := path.Dir(rel); p != "." {
			parentRel = p
		}
		parentAbs, pErr := b.resolveConfinedDir(parentRel)
		if pErr != nil {
			return nil, pErr
		}
		leafAbs := joinHostPath(b.windows, parentAbs, path.Base(rel))
		lfi, lErr := b.host.Lstat(leafAbs)
		if lErr != nil {
			return nil, mapFSError("stat", rel, lErr)
		}
		kind := classifyDirEntryKind(lfi.Mode().Type())
		entry := protocol.FSEntry{
			Name:      path.Base(rel),
			Path:      rel,
			Kind:      kind,
			Size:      lfi.Size(),
			Mode:      uint32(lfi.Mode().Perm()),
			MtimeNano: lfi.ModTime().UnixNano(),
		}
		var targetFI fs.FileInfo
		if kind == "symlink" {
			entry.Target, entry.LinkTarget, targetFI = b.classifyHostSymlinkInfo(rel)
			if entry.Target == "file" && targetFI != nil {
				entry.Size = targetFI.Size()
				entry.MtimeNano = targetFI.ModTime().UnixNano()
			}
		}
		out := &protocol.FSStatResult{
			Entry:   entry,
			AbsPath: leafAbs,
		}
		if in.IncludeHash && (kind == "file" || (kind == "symlink" && entry.Target == "file")) && entry.Size <= protocol.MaxFSReadChunkBytes {
			if resolved, rErr := b.ws.ResolvePath(rel); rErr == nil && b.checkReadableResolvedAbs(resolved) == nil {
				if data, readErr := b.host.ReadFile(resolved); readErr == nil {
					sum := sha256.Sum256(data)
					out.Hash = hex.EncodeToString(sum[:])
				}
			}
		}
		return out, nil
	})
}

// StatBatch stats up to protocol.MaxFSStatBatchPaths paths on the target host.
func (b *HostBackend) StatBatch(ctx context.Context, in protocol.FSStatBatchParams) (*protocol.FSStatBatchResult, error) {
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
		rel, err := CleanRelPathFor(raw, true, b.windows, b.projectDirName())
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

// Read reads a bounded slice of a regular file on the target host, using
// tools.RangeReader when supported so oversized files never stream in full.
func (b *HostBackend) Read(ctx context.Context, in protocol.FSReadParams) (*protocol.FSReadResult, error) {
	if in.Offset < 0 {
		return nil, rpcErr(jsonrpc.ErrInvalidParams, "offset must be >= 0")
	}
	rel, err := CleanRelPathFor(in.Path, false, b.windows, b.projectDirName())
	if err != nil {
		return nil, err
	}
	return runHostOp(ctx, b, func() (*protocol.FSReadResult, error) {
		abs, rErr := b.ws.ResolvePath(rel)
		if rErr != nil {
			return nil, mapFSError("read", rel, rErr)
		}
		if pErr := b.checkReadableResolvedAbs(abs); pErr != nil {
			return nil, pErr
		}
		fi, sErr := b.host.Stat(abs)
		if sErr != nil {
			return nil, mapFSError("read", rel, sErr)
		}
		if fi.IsDir() {
			return nil, rpcErr(jsonrpc.ErrInvalidParams, fmt.Sprintf("read %s: path is a directory", rel))
		}
		if !fi.Mode().IsRegular() {
			return nil, rpcErr(jsonrpc.ErrInvalidParams, fmt.Sprintf("read %s: not a regular file", rel))
		}

		maxLen := normalizeReadLength(in.Length)
		totalSize := fi.Size()
		var buf []byte
		if in.Offset < totalSize {
			want := int(min(int64(maxLen)+1, totalSize-in.Offset))
			if rr, ok := b.host.(tools.RangeReader); ok {
				chunk, cErr := rr.ReadFileRange(abs, in.Offset, want)
				if cErr != nil {
					return nil, mapFSError("read", rel, cErr)
				}
				buf = chunk
			} else {
				if totalSize > int64(protocol.MaxFSReadChunkBytes) {
					return nil, rpcErr(protocol.ErrCodeFSTooLarge, fmt.Sprintf("read %s: file exceeds chunk budget without RangeReader", rel))
				}
				full, fErr := b.host.ReadFile(abs)
				if fErr != nil {
					return nil, mapFSError("read", rel, fErr)
				}
				if in.Offset < int64(len(full)) {
					end := min(int(in.Offset)+want, len(full))
					buf = full[in.Offset:end]
				}
			}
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
	})
}

// Index lists non-ignored workspace file paths via git ls-files on the target
// host, falling back to tools.Walker or a bounded ReadDir walk.
func (b *HostBackend) Index(ctx context.Context) (*protocol.FSIndexResult, error) {
	if err := b.acquireOp(); err != nil {
		return nil, err
	}
	defer b.releaseOp()
	if paths, truncated, ok := b.hostGitIndex(ctx); ok {
		return &protocol.FSIndexResult{
			Paths:     paths,
			Truncated: truncated,
			Source:    "git",
		}, nil
	}
	if walker, ok := b.host.(tools.Walker); ok {
		raw, err := walker.WalkFiles(ctx, b.ws.Root(), DefaultWalkSkipDirs, protocol.MaxFSIndexPaths+1)
		if err != nil {
			return nil, mapFSError("index", "", err)
		}
		paths := make([]string, 0, len(raw))
		truncated := false
		for _, item := range raw {
			rel, rErr := b.toHostRel(item)
			if rErr != nil || rel == "" || IsProtectedInternalRelFor(rel, b.projectDirName()) {
				continue
			}
			if len(paths) >= protocol.MaxFSIndexPaths {
				truncated = true
				break
			}
			paths = append(paths, rel)
		}
		return &protocol.FSIndexResult{
			Paths:     paths,
			Truncated: truncated,
			Source:    "walk",
		}, nil
	}
	return b.walkHostReadDir(ctx)
}

// GitStatus runs git status --porcelain=v2 -z --branch --ignored=matching on
// the target host.
func (b *HostBackend) GitStatus(ctx context.Context) (*protocol.FSGitStatusResult, error) {
	if err := b.acquireOp(); err != nil {
		return nil, err
	}
	defer b.releaseOp()
	cmdCtx, cancel := context.WithTimeout(ctx, gitStatusTimeout)
	defer cancel()

	hostEnv, _ := b.host.Env(cmdCtx)
	out := &cappedBuffer{limit: protocol.MaxFSGitStatusBytes}
	proc, err := b.host.Command(cmdCtx, tools.ProcessSpec{
		Path:   "git",
		Args:   []string{"status", "--porcelain=v2", "-z", "--branch", "--ignored=matching", "-unormal"},
		Dir:    b.ws.Root(),
		Env:    withGitNoLocks(hostEnv),
		Stdout: out,
		Stderr: io.Discard,
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, mapFSError("gitStatus", "", ctx.Err())
		}
		return &protocol.FSGitStatusResult{IsRepo: false}, nil
	}
	if wErr := proc.Wait(); wErr != nil || proc.ExitCode() != 0 {
		if ctx.Err() != nil {
			return nil, mapFSError("gitStatus", "", ctx.Err())
		}
		return &protocol.FSGitStatusResult{IsRepo: false}, nil
	}
	parsed := ParseGitStatusPorcelainV2For(out.buf.Bytes(), out.truncated, b.projectDirName())
	return &parsed, nil
}

func (b *HostBackend) hostGitIndex(ctx context.Context) ([]string, bool, bool) {
	cmdCtx, cancel := context.WithTimeout(ctx, gitIndexTimeout)
	defer cancel()

	hostEnv, _ := b.host.Env(cmdCtx)
	out := &cappedBuffer{limit: maxGitIndexBytes}
	proc, err := b.host.Command(cmdCtx, tools.ProcessSpec{
		Path:   "git",
		Args:   []string{"ls-files", "-z", "-co", "--exclude-standard"},
		Dir:    b.ws.Root(),
		Env:    withGitNoLocks(hostEnv),
		Stdout: out,
		Stderr: io.Discard,
	})
	if err != nil {
		return nil, false, false
	}
	if wErr := proc.Wait(); wErr != nil || proc.ExitCode() != 0 {
		return nil, false, false
	}
	return parseGitLsFilesNUL(out.buf.Bytes(), out.truncated, b.projectDirName())
}

func (b *HostBackend) walkHostReadDir(ctx context.Context) (*protocol.FSIndexResult, error) {
	paths := make([]string, 0, 256)
	queue := []string{""}

	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, mapFSError("index", "", err)
		}
		cur := queue[0]
		queue = queue[1:]
		dirAbs, err := b.resolveConfinedDir(cur)
		if err != nil {
			continue
		}
		entries, err := b.host.ReadDir(dirAbs)
		if err != nil {
			continue
		}
		for _, de := range entries {
			name := de.Name()
			if ShouldSkipListingEntryFor(cur, name, b.projectDirName()) {
				continue
			}
			childRel := name
			if cur != "" {
				childRel = cur + "/" + name
			}
			if de.IsDir() {
				if !DefaultWalkSkipDirs[name] {
					queue = append(queue, childRel)
				}
				continue
			}
			if de.Type()&fs.ModeSymlink != 0 {
				continue
			}
			if len(paths) >= protocol.MaxFSIndexPaths {
				return &protocol.FSIndexResult{Paths: paths, Truncated: true, Source: "walk"}, nil
			}
			paths = append(paths, childRel)
		}
	}
	return &protocol.FSIndexResult{Paths: paths, Source: "walk"}, nil
}

func (b *HostBackend) resolveConfinedDir(rel string) (string, error) {
	if rel == "" {
		return b.ws.Root(), nil
	}
	abs, err := b.ws.ResolvePath(rel)
	if err != nil {
		return "", mapFSError("resolve", rel, err)
	}
	if pErr := b.checkReadableResolvedAbs(abs); pErr != nil {
		return "", pErr
	}
	fi, err := b.host.Stat(abs)
	if err != nil {
		return "", mapFSError("resolve", rel, err)
	}
	if !fi.IsDir() {
		return "", rpcErrWithKind(jsonrpc.ErrInvalidParams, "not_exist", fmt.Sprintf("%s is not a directory", rel))
	}
	return abs, nil
}

func (b *HostBackend) checkReadableResolvedAbs(abs string) error {
	resolvedRel, err := b.toHostRel(abs)
	if err != nil {
		return err
	}
	if IsProtectedInternalRelFor(resolvedRel, b.projectDirName()) {
		return rpcErr(protocol.ErrCodeFSProtected, "access to internal Sagittarius metadata is not allowed")
	}
	return nil
}

func (b *HostBackend) checkMutableResolvedAbs(origRel, abs string) error {
	resolvedRel, err := b.toHostRel(abs)
	if err != nil {
		return err
	}
	projectDir := b.projectDirName()
	if resolvedRel == "" || IsProtectedMutationRelFor(resolvedRel, projectDir) || tools.IsProtectedEditPathFor(b.ws.Root(), abs, projectDir, nil) {
		return rpcErr(protocol.ErrCodeFSProtected, fmt.Sprintf("%s points to a protected path and cannot be modified", origRel))
	}
	return nil
}

func (b *HostBackend) classifyHostSymlinkTarget(rel string) string {
	kind, _, _ := b.classifyHostSymlinkInfo(rel)
	return kind
}

func (b *HostBackend) classifyHostSymlinkInfo(rel string) (targetKind, linkTarget string, targetFI fs.FileInfo) {
	resolved, err := b.ws.ResolvePath(rel)
	if err != nil {
		lower := strings.ToLower(err.Error())
		if strings.Contains(lower, "outside the trusted workspace") || strings.Contains(lower, "resolves outside the trusted workspace") || strings.Contains(lower, "escapes from parent") {
			return "outside", "", nil
		}
		return "broken", "", nil
	}
	resolvedRel, rErr := b.toHostRel(resolved)
	if rErr != nil || IsProtectedInternalRelFor(resolvedRel, b.projectDirName()) {
		return "outside", "", nil
	}
	fromDir := "."
	if d := path.Dir(rel); d != "." && d != "" {
		fromDir = filepath.FromSlash(d)
	}
	if relTarget, relErr := filepath.Rel(fromDir, filepath.FromSlash(resolvedRel)); relErr == nil {
		linkTarget = filepath.ToSlash(relTarget)
	}
	fi, sErr := b.host.Stat(resolved)
	if sErr != nil {
		return "broken", linkTarget, nil
	}
	if fi.IsDir() {
		return "dir", linkTarget, fi
	}
	return "file", linkTarget, fi
}

func (b *HostBackend) toHostRel(item string) (string, error) {
	slash := filepath.ToSlash(item)
	rootSlash := strings.TrimSuffix(filepath.ToSlash(b.ws.Root()), "/")
	if strings.HasPrefix(slash, rootSlash+"/") {
		return strings.TrimPrefix(slash, rootSlash+"/"), nil
	}
	return CleanRelPathFor(slash, false, b.windows, b.projectDirName())
}

func joinHostPath(windows bool, dir, base string) string {
	if windows {
		return strings.TrimRight(dir, `\/`) + `\` + base
	}
	return strings.TrimRight(dir, "/") + "/" + base
}

func hostBaseName(p string, windows bool) string {
	if windows {
		trimmed := strings.TrimRight(p, `\/`)
		if idx := strings.LastIndexAny(trimmed, `\/`); idx >= 0 {
			return trimmed[idx+1:]
		}
		return trimmed
	}
	return path.Base(p)
}

func runWithCtx[T any](ctx context.Context, fn func() (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	type res struct {
		val T
		err error
	}
	ch := make(chan res, 1)
	go func() {
		v, err := fn()
		ch <- res{val: v, err: err}
	}()
	select {
	case r := <-ch:
		return r.val, r.err
	case <-ctx.Done():
		return zero, ctx.Err()
	}
}
