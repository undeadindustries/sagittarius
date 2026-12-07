package fsservice

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

func cleanMutableRel(raw string, windowsHost bool, root string) (string, error) {
	rel, err := CleanRelPath(raw, false, windowsHost)
	if err != nil {
		return "", err
	}
	if IsProtectedMutationRel(rel) {
		return "", rpcErr(protocol.ErrCodeFSProtected, fmt.Sprintf("%s is a protected path and cannot be modified", rel))
	}
	abs := filepath.Join(root, filepath.FromSlash(rel))
	if tools.IsProtectedEditPath(root, abs, nil) {
		return "", rpcErr(protocol.ErrCodeFSProtected, fmt.Sprintf("%s is a protected path and cannot be modified", rel))
	}
	return rel, nil
}

func checkSourceAndDestDisjoint(op, fromRel, toRel string) error {
	if fromRel == toRel {
		return rpcErr(jsonrpc.ErrInvalidParams, fmt.Sprintf("%s: source and destination %q are identical", op, fromRel))
	}
	if strings.HasPrefix(toRel, fromRel+"/") {
		return rpcErr(jsonrpc.ErrInvalidParams, fmt.Sprintf("%s: cannot place %q inside itself (%q)", op, fromRel, toRel))
	}
	return nil
}

// ── LocalBackend Mutations ───────────────────────────────────────────────────

// Create creates a new empty file or directory (plus missing parent folders)
// inside b's confined *os.Root.
func (b *LocalBackend) Create(ctx context.Context, in protocol.FSCreateParams) (*protocol.FSCreateResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, mapFSError("create", in.Path, err)
	}
	kind := strings.ToLower(strings.TrimSpace(in.Kind))
	if kind != "file" && kind != "dir" {
		return nil, rpcErr(jsonrpc.ErrInvalidParams, "kind must be \"file\" or \"dir\"")
	}
	rel, targetRel, err := b.resolveMutableRel(in.Path, true)
	if err != nil {
		return nil, err
	}
	if _, lErr := b.osRoot.Lstat(toOSRel(rel)); lErr == nil {
		return nil, rpcErrWithKind(protocol.ErrCodeFSConflict, "exist", fmt.Sprintf("create %s: already exists", rel))
	} else if !errors.Is(lErr, fs.ErrNotExist) {
		return nil, mapFSError("create", rel, lErr)
	}
	osRel := toOSRel(targetRel)
	if targetRel != rel {
		if _, lErr := b.osRoot.Lstat(osRel); lErr == nil {
			return nil, rpcErrWithKind(protocol.ErrCodeFSConflict, "exist", fmt.Sprintf("create %s: already exists", rel))
		} else if !errors.Is(lErr, fs.ErrNotExist) {
			return nil, mapFSError("create", rel, lErr)
		}
	}

	if parent := path.Dir(targetRel); parent != "." && parent != "" {
		if mErr := b.osRoot.MkdirAll(toOSRel(parent), 0o755); mErr != nil {
			return nil, mapFSError("create", rel, mErr)
		}
	}

	if kind == "dir" {
		if mErr := b.osRoot.Mkdir(osRel, 0o755); mErr != nil {
			return nil, mapFSError("create", rel, mErr)
		}
	} else {
		f, oErr := b.osRoot.OpenFile(osRel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if oErr != nil {
			return nil, mapFSError("create", rel, oErr)
		}
		if cErr := f.Close(); cErr != nil {
			return nil, mapFSError("create", rel, cErr)
		}
	}

	st, err := b.Stat(ctx, protocol.FSStatParams{Ref: in.Ref, Path: rel})
	if err != nil {
		return nil, err
	}
	return &protocol.FSCreateResult{Entry: st.Entry}, nil
}

// Rename renames or moves in.From to in.To inside b's confined *os.Root.
func (b *LocalBackend) Rename(ctx context.Context, in protocol.FSRenameParams) (*protocol.FSRenameResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, mapFSError("rename", in.From, err)
	}
	fromRel, resolvedFrom, err := b.resolveMutableRel(in.From, false)
	if err != nil {
		return nil, err
	}
	toRel, resolvedTo, err := b.resolveMutableRel(in.To, false)
	if err != nil {
		return nil, err
	}
	if err := checkSourceAndDestDisjoint("rename", fromRel, toRel); err != nil {
		return nil, err
	}
	if err := checkSourceAndDestDisjoint("rename", resolvedFrom, resolvedTo); err != nil {
		return nil, err
	}

	fromOS := toOSRel(resolvedFrom)
	toOS := toOSRel(resolvedTo)
	fiFrom, err := b.osRoot.Lstat(fromOS)
	if err != nil {
		return nil, mapFSError("rename", fromRel, err)
	}

	if !in.Overwrite {
		if fiTo, lErr := b.osRoot.Lstat(toOS); lErr == nil {
			// Permit case-only renames of the exact same inode on case-insensitive APFS/NTFS.
			sameCaseFile := strings.EqualFold(resolvedFrom, resolvedTo) && os.SameFile(fiFrom, fiTo)
			if !sameCaseFile {
				return nil, rpcErrWithKind(protocol.ErrCodeFSConflict, "exist", fmt.Sprintf("rename %s -> %s: destination already exists", fromRel, toRel))
			}
		} else if !errors.Is(lErr, fs.ErrNotExist) {
			return nil, mapFSError("rename", toRel, lErr)
		}
	}

	if parent := path.Dir(resolvedTo); parent != "." && parent != "" {
		if mErr := b.osRoot.MkdirAll(toOSRel(parent), 0o755); mErr != nil {
			return nil, mapFSError("rename", toRel, mErr)
		}
	}

	if rErr := b.osRoot.Rename(fromOS, toOS); rErr != nil {
		return nil, mapFSError("rename", fromRel, rErr)
	}
	st, err := b.Stat(ctx, protocol.FSStatParams{Ref: in.Ref, Path: toRel})
	if err != nil {
		return nil, err
	}
	return &protocol.FSRenameResult{Entry: st.Entry}, nil
}

type copyPlanItem struct {
	srcRel     string
	dstRel     string
	kind       string // "file" | "dir" | "symlink"
	mode       fs.FileMode
	size       int64
	linkTarget string
}

// Copy recursively duplicates in.From to in.To within b's confined *os.Root,
// pre-validating entry and byte budgets before writing any destination files.
func (b *LocalBackend) Copy(ctx context.Context, in protocol.FSCopyParams) (*protocol.FSCopyResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, mapFSError("copy", in.From, err)
	}
	fromRel, resolvedFrom, err := b.resolveMutableRel(in.From, false)
	if err != nil {
		return nil, err
	}
	toRel, resolvedTo, err := b.resolveMutableRel(in.To, false)
	if err != nil {
		return nil, err
	}
	if err := checkSourceAndDestDisjoint("copy", fromRel, toRel); err != nil {
		return nil, err
	}
	if err := checkSourceAndDestDisjoint("copy", resolvedFrom, resolvedTo); err != nil {
		return nil, err
	}
	if _, lErr := b.osRoot.Lstat(toOSRel(resolvedTo)); lErr == nil {
		return nil, rpcErrWithKind(protocol.ErrCodeFSConflict, "exist", fmt.Sprintf("copy %s -> %s: destination already exists", fromRel, toRel))
	} else if !errors.Is(lErr, fs.ErrNotExist) {
		return nil, mapFSError("copy", toRel, lErr)
	}

	plan, totalBytes, err := b.planLocalCopy(ctx, resolvedFrom, resolvedTo)
	if err != nil {
		return nil, err
	}

	if parent := path.Dir(resolvedTo); parent != "." && parent != "" {
		if mErr := b.osRoot.MkdirAll(toOSRel(parent), 0o755); mErr != nil {
			return nil, mapFSError("copy", toRel, mErr)
		}
	}

	for _, item := range plan {
		if err := ctx.Err(); err != nil {
			return nil, mapFSError("copy", item.dstRel, err)
		}
		dstOS := toOSRel(item.dstRel)
		switch item.kind {
		case "dir":
			perm := item.mode.Perm()
			if perm == 0 {
				perm = 0o755
			}
			if mErr := b.osRoot.MkdirAll(dstOS, perm); mErr != nil {
				return nil, mapFSError("copy", item.dstRel, mErr)
			}
		case "symlink":
			if sErr := b.osRoot.Symlink(item.linkTarget, dstOS); sErr != nil {
				return nil, mapFSError("copy", item.dstRel, sErr)
			}
		case "file":
			if err := b.copyLocalRegularFile(toOSRel(item.srcRel), dstOS, item.mode.Perm()); err != nil {
				return nil, mapFSError("copy", item.dstRel, err)
			}
		}
	}

	st, err := b.Stat(ctx, protocol.FSStatParams{Ref: in.Ref, Path: toRel})
	if err != nil {
		return nil, err
	}
	return &protocol.FSCopyResult{
		Entry:  st.Entry,
		Copied: len(plan),
		Bytes:  totalBytes,
	}, nil
}

func (b *LocalBackend) planLocalCopy(ctx context.Context, fromRel, toRel string) ([]copyPlanItem, int64, error) {
	var plan []copyPlanItem
	var totalBytes int64

	var walk func(srcRel, dstRel string) error
	walk = func(srcRel, dstRel string) error {
		if err := ctx.Err(); err != nil {
			return mapFSError("copy", srcRel, err)
		}
		if len(plan) >= protocol.MaxFSCopyEntries {
			return rpcErr(protocol.ErrCodeFSTooLarge, fmt.Sprintf("copy exceeds maximum of %d entries", protocol.MaxFSCopyEntries))
		}
		srcOS := toOSRel(srcRel)
		lfi, err := b.osRoot.Lstat(srcOS)
		if err != nil {
			return mapFSError("copy", srcRel, err)
		}
		switch {
		case lfi.Mode()&fs.ModeSymlink != 0:
			target, rErr := b.osRoot.Readlink(srcOS)
			if rErr != nil {
				return mapFSError("copy", srcRel, rErr)
			}
			plan = append(plan, copyPlanItem{
				srcRel:     srcRel,
				dstRel:     dstRel,
				kind:       "symlink",
				linkTarget: target,
			})
			return nil
		case lfi.IsDir():
			plan = append(plan, copyPlanItem{
				srcRel: srcRel,
				dstRel: dstRel,
				kind:   "dir",
				mode:   lfi.Mode(),
			})
			f, oErr := b.osRoot.Open(srcOS)
			if oErr != nil {
				return mapFSError("copy", srcRel, oErr)
			}
			entries, dErr := f.ReadDir(-1)
			_ = f.Close()
			if dErr != nil {
				return mapFSError("copy", srcRel, dErr)
			}
			for _, de := range entries {
				if ShouldSkipListingEntry(srcRel, de.Name()) {
					continue
				}
				if err := walk(srcRel+"/"+de.Name(), dstRel+"/"+de.Name()); err != nil {
					return err
				}
			}
			return nil
		case lfi.Mode().IsRegular():
			if totalBytes+lfi.Size() > protocol.MaxFSCopyBytes {
				return rpcErr(protocol.ErrCodeFSTooLarge, "copy exceeds maximum size limit (4 GiB)")
			}
			totalBytes += lfi.Size()
			plan = append(plan, copyPlanItem{
				srcRel: srcRel,
				dstRel: dstRel,
				kind:   "file",
				mode:   lfi.Mode(),
				size:   lfi.Size(),
			})
			return nil
		default:
			return rpcErr(jsonrpc.ErrInvalidParams, fmt.Sprintf("copy %s: unsupported special file type", srcRel))
		}
	}

	if err := walk(fromRel, toRel); err != nil {
		return nil, 0, err
	}
	return plan, totalBytes, nil
}

func (b *LocalBackend) copyLocalRegularFile(srcOS, dstOS string, perm fs.FileMode) error {
	if perm == 0 {
		perm = 0o644
	}
	inFile, err := b.osRoot.Open(srcOS)
	if err != nil {
		return err
	}
	defer func() { _ = inFile.Close() }()

	outFile, err := b.osRoot.OpenFile(dstOS, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	_, copyErr := copyReader(outFile, inFile)
	syncErr := outFile.Sync()
	closeErr := outFile.Close()
	if copyErr != nil {
		_ = b.osRoot.Remove(dstOS)
		return copyErr
	}
	if syncErr != nil {
		_ = b.osRoot.Remove(dstOS)
		return syncErr
	}
	if closeErr != nil {
		_ = b.osRoot.Remove(dstOS)
		return closeErr
	}
	return nil
}

func copyReader(dst *os.File, src *os.File) (int64, error) {
	buf := make([]byte, 256*1024)
	var written int64
	for {
		nr, rErr := src.Read(buf)
		if nr > 0 {
			nw, wErr := dst.Write(buf[:nr])
			written += int64(nw)
			if wErr != nil {
				return written, wErr
			}
			if nw != nr {
				return written, fs.ErrInvalid
			}
		}
		if rErr != nil {
			if errors.Is(rErr, io.EOF) {
				return written, nil
			}
			return written, rErr
		}
	}
}

// ── HostBackend Mutations ────────────────────────────────────────────────────

// Create creates a new empty file or directory on the remote/host workspace.
func (b *HostBackend) Create(ctx context.Context, in protocol.FSCreateParams) (*protocol.FSCreateResult, error) {
	kind := strings.ToLower(strings.TrimSpace(in.Kind))
	if kind != "file" && kind != "dir" {
		return nil, rpcErr(jsonrpc.ErrInvalidParams, "kind must be \"file\" or \"dir\"")
	}
	rel, err := cleanMutableRel(in.Path, b.windows, b.ws.Root())
	if err != nil {
		return nil, err
	}
	return runHostOp(ctx, b, func() (*protocol.FSCreateResult, error) {
		abs, rErr := b.resolveNewTargetAbs(rel)
		if rErr != nil {
			return nil, rErr
		}
		if _, lErr := b.host.Lstat(abs); lErr == nil {
			return nil, rpcErrWithKind(protocol.ErrCodeFSConflict, "exist", fmt.Sprintf("create %s: already exists", rel))
		}
		if parent := path.Dir(rel); parent != "." && parent != "" {
			parentAbs, pErr := b.resolveNewTargetAbs(parent)
			if pErr != nil {
				return nil, pErr
			}
			if mErr := b.host.MkdirAll(parentAbs, 0o755); mErr != nil {
				return nil, mapFSError("create", rel, mErr)
			}
		}
		if kind == "dir" {
			if mErr := b.host.MkdirAll(abs, 0o755); mErr != nil {
				return nil, mapFSError("create", rel, mErr)
			}
		} else {
			if wErr := b.host.WriteFile(abs, []byte{}, 0o644); wErr != nil {
				return nil, mapFSError("create", rel, wErr)
			}
		}
		st, sErr := b.Stat(ctx, protocol.FSStatParams{Ref: in.Ref, Path: rel})
		if sErr != nil {
			return nil, sErr
		}
		return &protocol.FSCreateResult{Entry: st.Entry}, nil
	})
}

// Rename renames or moves in.From to in.To on the target Host.
func (b *HostBackend) Rename(ctx context.Context, in protocol.FSRenameParams) (*protocol.FSRenameResult, error) {
	fromRel, err := cleanMutableRel(in.From, b.windows, b.ws.Root())
	if err != nil {
		return nil, err
	}
	toRel, err := cleanMutableRel(in.To, b.windows, b.ws.Root())
	if err != nil {
		return nil, err
	}
	if err := checkSourceAndDestDisjoint("rename", fromRel, toRel); err != nil {
		return nil, err
	}

	return runHostOp(ctx, b, func() (*protocol.FSRenameResult, error) {
		fromAbs, fErr := b.resolveExistingLeafAbs(fromRel)
		if fErr != nil {
			return nil, fErr
		}
		fromFI, lErr := b.host.Lstat(fromAbs)
		if lErr != nil {
			return nil, mapFSError("rename", fromRel, lErr)
		}

		toAbs, tErr := b.resolveNewTargetAbs(toRel)
		if tErr != nil {
			return nil, tErr
		}
		if !in.Overwrite {
			if toFI, lErr := b.host.Lstat(toAbs); lErr == nil {
				sameCaseFile := fromRel == toRel ||
					(strings.EqualFold(fromRel, toRel) &&
						(os.SameFile(fromFI, toFI) || !b.hostExactPathExists(toRel)))
				if !sameCaseFile {
					return nil, rpcErrWithKind(protocol.ErrCodeFSConflict, "exist", fmt.Sprintf("rename %s -> %s: destination already exists", fromRel, toRel))
				}
			}
		}

		if parent := path.Dir(toRel); parent != "." && parent != "" {
			parentAbs, pErr := b.resolveNewTargetAbs(parent)
			if pErr != nil {
				return nil, pErr
			}
			if mErr := b.host.MkdirAll(parentAbs, 0o755); mErr != nil {
				return nil, mapFSError("rename", toRel, mErr)
			}
		}

		if rErr := b.host.Rename(fromAbs, toAbs); rErr != nil {
			return nil, mapFSError("rename", fromRel, rErr)
		}
		st, sErr := b.Stat(ctx, protocol.FSStatParams{Ref: in.Ref, Path: toRel})
		if sErr != nil {
			return nil, sErr
		}
		return &protocol.FSRenameResult{Entry: st.Entry}, nil
	})
}

// Copy recursively duplicates in.From to in.To on the target Host within entry
// and byte budgets.
func (b *HostBackend) Copy(ctx context.Context, in protocol.FSCopyParams) (*protocol.FSCopyResult, error) {
	fromRel, err := cleanMutableRel(in.From, b.windows, b.ws.Root())
	if err != nil {
		return nil, err
	}
	toRel, err := cleanMutableRel(in.To, b.windows, b.ws.Root())
	if err != nil {
		return nil, err
	}
	if err := checkSourceAndDestDisjoint("copy", fromRel, toRel); err != nil {
		return nil, err
	}

	return runHostOp(ctx, b, func() (*protocol.FSCopyResult, error) {
		toAbs, tErr := b.resolveNewTargetAbs(toRel)
		if tErr != nil {
			return nil, tErr
		}
		if _, lErr := b.host.Lstat(toAbs); lErr == nil {
			return nil, rpcErrWithKind(protocol.ErrCodeFSConflict, "exist", fmt.Sprintf("copy %s -> %s: destination already exists", fromRel, toRel))
		}

		plan, totalBytes, pErr := b.planHostCopy(ctx, fromRel, toRel)
		if pErr != nil {
			return nil, pErr
		}

		if parent := path.Dir(toRel); parent != "." && parent != "" {
			parentAbs, err := b.resolveNewTargetAbs(parent)
			if err != nil {
				return nil, err
			}
			if mErr := b.host.MkdirAll(parentAbs, 0o755); mErr != nil {
				return nil, mapFSError("copy", toRel, mErr)
			}
		}

		for _, item := range plan {
			if err := ctx.Err(); err != nil {
				return nil, mapFSError("copy", item.dstRel, err)
			}
			dstAbs, err := b.resolveNewTargetAbs(item.dstRel)
			if err != nil {
				return nil, err
			}
			switch item.kind {
			case "dir":
				perm := item.mode.Perm()
				if perm == 0 {
					perm = 0o755
				}
				if mErr := b.host.MkdirAll(dstAbs, perm); mErr != nil {
					return nil, mapFSError("copy", item.dstRel, mErr)
				}
			case "file":
				srcAbs, sErr := b.ws.ResolvePath(item.srcRel)
				if sErr != nil {
					return nil, mapFSError("copy", item.srcRel, sErr)
				}
				if pErr := b.checkReadableResolvedAbs(srcAbs); pErr != nil {
					return nil, pErr
				}
				data, rErr := b.host.ReadFile(srcAbs)
				if rErr != nil {
					return nil, mapFSError("copy", item.srcRel, rErr)
				}
				perm := item.mode.Perm()
				if perm == 0 {
					perm = 0o644
				}
				if wErr := b.host.WriteFile(dstAbs, data, perm); wErr != nil {
					return nil, mapFSError("copy", item.dstRel, wErr)
				}
			}
		}

		st, sErr := b.Stat(ctx, protocol.FSStatParams{Ref: in.Ref, Path: toRel})
		if sErr != nil {
			return nil, sErr
		}
		return &protocol.FSCopyResult{
			Entry:  st.Entry,
			Copied: len(plan),
			Bytes:  totalBytes,
		}, nil
	})
}

func (b *HostBackend) planHostCopy(ctx context.Context, fromRel, toRel string) ([]copyPlanItem, int64, error) {
	var plan []copyPlanItem
	var totalBytes int64

	var walk func(srcRel, dstRel string) error
	walk = func(srcRel, dstRel string) error {
		if err := ctx.Err(); err != nil {
			return mapFSError("copy", srcRel, err)
		}
		if len(plan) >= protocol.MaxFSCopyEntries {
			return rpcErr(protocol.ErrCodeFSTooLarge, fmt.Sprintf("copy exceeds maximum of %d entries", protocol.MaxFSCopyEntries))
		}
		leafAbs, err := b.resolveExistingLeafAbs(srcRel)
		if err != nil {
			return err
		}
		lfi, err := b.host.Lstat(leafAbs)
		if err != nil {
			return mapFSError("copy", srcRel, err)
		}
		switch {
		case lfi.Mode()&fs.ModeSymlink != 0:
			// Dereference in-workspace file symlinks safely; skip outside/broken links.
			if b.classifyHostSymlinkTarget(srcRel) == "file" {
				resolved, rErr := b.ws.ResolvePath(srcRel)
				if rErr == nil {
					if tfi, sErr := b.host.Stat(resolved); sErr == nil && tfi.Mode().IsRegular() {
						if totalBytes+tfi.Size() > protocol.MaxFSCopyBytes {
							return rpcErr(protocol.ErrCodeFSTooLarge, "copy exceeds maximum size limit (4 GiB)")
						}
						totalBytes += tfi.Size()
						plan = append(plan, copyPlanItem{
							srcRel: srcRel,
							dstRel: dstRel,
							kind:   "file",
							mode:   tfi.Mode(),
							size:   tfi.Size(),
						})
					}
				}
			}
			return nil
		case lfi.IsDir():
			plan = append(plan, copyPlanItem{
				srcRel: srcRel,
				dstRel: dstRel,
				kind:   "dir",
				mode:   lfi.Mode(),
			})
			entries, dErr := b.host.ReadDir(leafAbs)
			if dErr != nil {
				return mapFSError("copy", srcRel, dErr)
			}
			for _, de := range entries {
				if ShouldSkipListingEntry(srcRel, de.Name()) {
					continue
				}
				if err := walk(srcRel+"/"+de.Name(), dstRel+"/"+de.Name()); err != nil {
					return err
				}
			}
			return nil
		case lfi.Mode().IsRegular():
			if totalBytes+lfi.Size() > protocol.MaxFSCopyBytes {
				return rpcErr(protocol.ErrCodeFSTooLarge, "copy exceeds maximum size limit (4 GiB)")
			}
			totalBytes += lfi.Size()
			plan = append(plan, copyPlanItem{
				srcRel: srcRel,
				dstRel: dstRel,
				kind:   "file",
				mode:   lfi.Mode(),
				size:   lfi.Size(),
			})
			return nil
		default:
			return rpcErr(jsonrpc.ErrInvalidParams, fmt.Sprintf("copy %s: unsupported special file type", srcRel))
		}
	}

	if err := walk(fromRel, toRel); err != nil {
		return nil, 0, err
	}
	return plan, totalBytes, nil
}

func (b *HostBackend) resolveExistingLeafAbs(rel string) (string, error) {
	parent := path.Dir(rel)
	parentAbs := b.ws.Root()
	if parent != "." && parent != "" {
		var err error
		parentAbs, err = b.resolveConfinedDir(parent)
		if err != nil {
			return "", err
		}
	}
	abs := joinHostPath(b.windows, parentAbs, path.Base(rel))
	if err := b.checkMutableResolvedAbs(rel, abs); err != nil {
		return "", err
	}
	return abs, nil
}

func (b *HostBackend) resolveNewTargetAbs(rel string) (string, error) {
	// Walk deepest existing ancestor to ensure no intermediate symlink escapes root.
	parts := strings.Split(rel, "/")
	cur := b.ws.Root()
	idx := 0
	for idx < len(parts)-1 {
		subRel := strings.Join(parts[:idx+1], "/")
		resolved, err := b.ws.ResolvePath(subRel)
		if err != nil {
			lower := strings.ToLower(err.Error())
			if strings.Contains(lower, "outside the trusted workspace") || strings.Contains(lower, "escapes from parent") {
				return "", rpcErr(protocol.ErrCodePermissionDenied, fmt.Sprintf("%s escapes workspace root", rel))
			}
			break
		}
		fi, sErr := b.host.Stat(resolved)
		if sErr != nil {
			if errors.Is(sErr, fs.ErrNotExist) {
				break
			}
			return "", mapFSError("resolve", subRel, sErr)
		}
		if !fi.IsDir() {
			return "", rpcErr(jsonrpc.ErrInvalidParams, fmt.Sprintf("%s: ancestor %s is not a directory", rel, subRel))
		}
		cur = resolved
		idx++
	}
	for ; idx < len(parts); idx++ {
		cur = joinHostPath(b.windows, cur, parts[idx])
	}
	if err := b.checkMutableResolvedAbs(rel, cur); err != nil {
		return "", err
	}
	return cur, nil
}

// hostExactPathExists checks whether every path component of rel exists with
// exact byte-for-byte casing on b.host. On case-sensitive filesystems (e.g.
// Linux remotes) where both "Makefile" and "makefile" exist, this returns true
// so case-only renames do not silently clobber a distinct file; on
// case-insensitive filesystems where only "Makefile" exists, querying
// "makefile" returns false so a case-only rename of the same file succeeds.
func (b *HostBackend) hostExactPathExists(rel string) bool {
	parts := strings.Split(rel, "/")
	cur := b.ws.Root()
	for _, seg := range parts {
		entries, err := b.host.ReadDir(cur)
		if err != nil {
			// Fail closed: treat an unreadable directory as a potential conflict.
			return true
		}
		found := false
		for _, e := range entries {
			if e.Name() == seg {
				found = true
				break
			}
		}
		if !found {
			return false
		}
		cur = joinHostPath(b.windows, cur, seg)
	}
	return true
}
