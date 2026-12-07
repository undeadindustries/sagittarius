package fsservice

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"

	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

// UploadSession streams sequential chunks to a temporary file inside a
// workspace Backend and atomically commits or aborts the staged upload.
type UploadSession interface {
	WriteChunk(ctx context.Context, offset int64, data []byte) error
	Commit(ctx context.Context) (*protocol.FSWriteCommitResult, error)
	Abort(ctx context.Context) error
}

// ── LocalBackend Staged Upload ───────────────────────────────────────────────

type localUploadSession struct {
	backend   *LocalBackend
	ref       protocol.FSRef
	rel       string
	targetRel string
	targetOS  string
	tmpOS     string
	overwrite bool
	file      *os.File
	written   int64
	closed    bool
}

// BeginUpload opens a confined .sag-tmp-* file inside b.osRoot for streaming
// chunked uploads without buffering full payloads in memory.
func (b *LocalBackend) BeginUpload(ctx context.Context, in protocol.FSWriteBeginParams) (UploadSession, error) {
	if err := ctx.Err(); err != nil {
		return nil, mapFSError("writeBegin", in.Path, err)
	}
	rel, targetRel, err := b.resolveMutableRel(in.Path, true)
	if err != nil {
		return nil, err
	}

	perm := fs.FileMode(in.Mode) & fs.ModePerm
	if perm == 0 {
		perm = 0o644
	}
	targetOS := toOSRel(targetRel)
	existingFI, statErr := b.osRoot.Lstat(targetOS)
	if statErr == nil {
		if existingFI.IsDir() {
			return nil, rpcErr(jsonrpc.ErrInvalidParams, fmt.Sprintf("writeBegin %s: target is a directory", rel))
		}
		if !in.Overwrite {
			return nil, fsConflictErr(rel, "", existingFI.ModTime().UnixNano())
		}
		if p := existingFI.Mode().Perm(); p != 0 {
			perm = p
		}
	} else if !errors.Is(statErr, fs.ErrNotExist) {
		return nil, mapFSError("writeBegin", rel, statErr)
	}

	parentRel := path.Dir(targetRel)
	if parentRel != "." && parentRel != "" {
		if mErr := b.osRoot.MkdirAll(toOSRel(parentRel), 0o755); mErr != nil {
			return nil, mapFSError("writeBegin", rel, mErr)
		}
	}

	var rnd [12]byte
	if _, rErr := rand.Read(rnd[:]); rErr != nil {
		return nil, mapFSError("writeBegin", rel, rErr)
	}
	tmpName := ".sag-tmp-" + hex.EncodeToString(rnd[:])
	tmpRel := tmpName
	if parentRel != "." && parentRel != "" {
		tmpRel = parentRel + "/" + tmpName
	}
	tmpOS := toOSRel(tmpRel)

	f, oErr := b.osRoot.OpenFile(tmpOS, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if oErr != nil {
		return nil, mapFSError("writeBegin", rel, oErr)
	}
	return &localUploadSession{
		backend:   b,
		ref:       in.Ref,
		rel:       rel,
		targetRel: targetRel,
		targetOS:  targetOS,
		tmpOS:     tmpOS,
		overwrite: in.Overwrite,
		file:      f,
	}, nil
}

func (u *localUploadSession) WriteChunk(ctx context.Context, offset int64, data []byte) error {
	if err := ctx.Err(); err != nil {
		return mapFSError("writeChunk", u.rel, err)
	}
	if u.closed || u.file == nil {
		return rpcErr(jsonrpc.ErrInvalidParams, "upload is already closed")
	}
	if len(data) > protocol.MaxFSWriteChunkBytes {
		return rpcErr(protocol.ErrCodeFSTooLarge, fmt.Sprintf("writeChunk exceeds %d byte chunk limit", protocol.MaxFSWriteChunkBytes))
	}
	if offset != u.written {
		return rpcErr(jsonrpc.ErrInvalidParams, fmt.Sprintf("writeChunk offset %d does not match expected %d", offset, u.written))
	}
	if len(data) == 0 {
		return nil
	}
	n, err := u.file.Write(data)
	u.written += int64(n)
	if err != nil {
		return mapFSError("writeChunk", u.rel, err)
	}
	return nil
}

func (u *localUploadSession) Commit(ctx context.Context) (*protocol.FSWriteCommitResult, error) {
	if err := ctx.Err(); err != nil {
		_ = u.Abort(context.Background())
		return nil, mapFSError("writeCommit", u.rel, err)
	}
	if u.closed || u.file == nil {
		return nil, rpcErr(jsonrpc.ErrInvalidParams, "upload is already closed")
	}
	u.closed = true
	sErr := u.file.Sync()
	cErr := u.file.Close()
	u.file = nil
	if sErr != nil {
		_ = u.backend.osRoot.Remove(u.tmpOS)
		return nil, mapFSError("writeCommit", u.rel, sErr)
	}
	if cErr != nil {
		_ = u.backend.osRoot.Remove(u.tmpOS)
		return nil, mapFSError("writeCommit", u.rel, cErr)
	}

	_, latestTargetRel, resolveErr := u.backend.resolveMutableRel(u.rel, true)
	if resolveErr != nil {
		_ = u.backend.osRoot.Remove(u.tmpOS)
		return nil, resolveErr
	}
	latestTargetOS := toOSRel(latestTargetRel)
	if !u.overwrite {
		if existingFI, lErr := u.backend.osRoot.Lstat(latestTargetOS); lErr == nil {
			_ = u.backend.osRoot.Remove(u.tmpOS)
			return nil, fsConflictErr(u.rel, "", existingFI.ModTime().UnixNano())
		}
	}
	if rErr := u.backend.osRoot.Rename(u.tmpOS, latestTargetOS); rErr != nil {
		_ = u.backend.osRoot.Remove(u.tmpOS)
		return nil, mapFSError("writeCommit", u.rel, rErr)
	}

	st, err := u.backend.Stat(ctx, protocol.FSStatParams{Ref: u.ref, Path: u.rel})
	if err != nil {
		return nil, err
	}
	return &protocol.FSWriteCommitResult{
		Entry:   st.Entry,
		AbsPath: filepath.Join(u.backend.absRoot, filepath.FromSlash(latestTargetRel)),
	}, nil
}

func (u *localUploadSession) Abort(_ context.Context) error {
	if u.closed {
		return nil
	}
	u.closed = true
	if u.file != nil {
		_ = u.file.Close()
		u.file = nil
	}
	if u.tmpOS != "" {
		_ = u.backend.osRoot.Remove(u.tmpOS)
	}
	return nil
}

// ── HostBackend Staged Upload ────────────────────────────────────────────────

type hostUploadSession struct {
	backend   *HostBackend
	ref       protocol.FSRef
	rel       string
	targetAbs string
	perm      fs.FileMode
	overwrite bool
	staged    tools.StagedUpload // non-nil when b.host implements tools.StagedWriter
	fallback  bytes.Buffer       // used only for test doubles without tools.StagedWriter
	written   int64
	closed    bool
}

// BeginUpload starts a chunked atomic file write on b.host, streaming directly
// through tools.StagedWriter when supported (such as remote SSH ToolHost).
func (b *HostBackend) BeginUpload(ctx context.Context, in protocol.FSWriteBeginParams) (UploadSession, error) {
	rel, err := cleanMutableRel(in.Path, b.windows, b.ws.Root())
	if err != nil {
		return nil, err
	}
	return runHostOp(ctx, b, func() (UploadSession, error) {
		targetAbs, tErr := b.resolveNewTargetAbs(rel)
		if tErr != nil {
			return nil, tErr
		}
		perm := fs.FileMode(in.Mode) & fs.ModePerm
		if perm == 0 {
			perm = 0o644
		}
		if _, lErr := b.host.Lstat(targetAbs); lErr == nil {
			resolvedAbs, rErr := b.ws.ResolvePath(rel)
			if rErr != nil {
				return nil, mapFSError("writeBegin", rel, rErr)
			}
			if pErr := b.checkMutableResolvedAbs(rel, resolvedAbs); pErr != nil {
				return nil, pErr
			}
			targetAbs = resolvedAbs
			fi, sErr := b.host.Stat(targetAbs)
			if sErr == nil {
				if fi.IsDir() {
					return nil, rpcErr(jsonrpc.ErrInvalidParams, fmt.Sprintf("writeBegin %s: target is a directory", rel))
				}
				if !in.Overwrite {
					return nil, fsConflictErr(rel, "", fi.ModTime().UnixNano())
				}
				if p := fi.Mode().Perm(); p != 0 {
					perm = p
				}
			} else if !errors.Is(sErr, fs.ErrNotExist) {
				return nil, mapFSError("writeBegin", rel, sErr)
			}
		} else if !errors.Is(lErr, fs.ErrNotExist) {
			return nil, mapFSError("writeBegin", rel, lErr)
		}

		if parent := path.Dir(rel); parent != "." && parent != "" {
			parentAbs, pErr := b.resolveNewTargetAbs(parent)
			if pErr != nil {
				return nil, pErr
			}
			if mErr := b.host.MkdirAll(parentAbs, 0o755); mErr != nil {
				return nil, mapFSError("writeBegin", rel, mErr)
			}
		}

		sess := &hostUploadSession{
			backend:   b,
			ref:       in.Ref,
			rel:       rel,
			targetAbs: targetAbs,
			perm:      perm,
			overwrite: in.Overwrite,
		}
		if sw, ok := b.host.(tools.StagedWriter); ok {
			staged, bErr := sw.BeginStagedWrite(ctx, targetAbs, perm)
			if bErr != nil {
				return nil, mapFSError("writeBegin", rel, bErr)
			}
			sess.staged = staged
		}
		return sess, nil
	})
}

func (u *hostUploadSession) WriteChunk(ctx context.Context, offset int64, data []byte) error {
	if u.closed {
		return rpcErr(jsonrpc.ErrInvalidParams, "upload is already closed")
	}
	if len(data) > protocol.MaxFSWriteChunkBytes {
		return rpcErr(protocol.ErrCodeFSTooLarge, fmt.Sprintf("writeChunk exceeds %d byte chunk limit", protocol.MaxFSWriteChunkBytes))
	}
	if offset != u.written {
		return rpcErr(jsonrpc.ErrInvalidParams, fmt.Sprintf("writeChunk offset %d does not match expected %d", offset, u.written))
	}
	if len(data) == 0 {
		return nil
	}
	if u.staged != nil {
		if err := u.backend.acquireOp(); err != nil {
			return err
		}
		defer u.backend.releaseOp()
		if err := u.staged.WriteChunk(ctx, data); err != nil {
			return mapFSError("writeChunk", u.rel, err)
		}
		u.written += int64(len(data))
		return nil
	}
	if u.written+int64(len(data)) > protocol.MaxFSCopyBytes {
		return rpcErr(protocol.ErrCodeFSTooLarge, "upload exceeds host memory fallback limit")
	}
	_, _ = u.fallback.Write(data)
	u.written += int64(len(data))
	return nil
}

func (u *hostUploadSession) Commit(ctx context.Context) (*protocol.FSWriteCommitResult, error) {
	if u.closed {
		return nil, rpcErr(jsonrpc.ErrInvalidParams, "upload is already closed")
	}
	u.closed = true
	return runHostOp(ctx, u.backend, func() (*protocol.FSWriteCommitResult, error) {
		if !u.overwrite {
			if fi, sErr := u.backend.host.Lstat(u.targetAbs); sErr == nil {
				if u.staged != nil {
					_ = u.staged.Abort(context.Background())
				}
				return nil, fsConflictErr(u.rel, "", fi.ModTime().UnixNano())
			}
		}
		if u.staged != nil {
			if err := u.staged.Commit(ctx); err != nil {
				_ = u.staged.Abort(context.Background())
				return nil, mapFSError("writeCommit", u.rel, err)
			}
		} else {
			if err := u.backend.host.WriteFile(u.targetAbs, u.fallback.Bytes(), u.perm); err != nil {
				return nil, mapFSError("writeCommit", u.rel, err)
			}
			u.fallback.Reset()
		}

		st, err := u.backend.Stat(ctx, protocol.FSStatParams{Ref: u.ref, Path: u.rel})
		if err != nil {
			return nil, err
		}
		return &protocol.FSWriteCommitResult{
			Entry:   st.Entry,
			AbsPath: u.targetAbs,
		}, nil
	})
}

func (u *hostUploadSession) Abort(ctx context.Context) error {
	if u.closed {
		return nil
	}
	u.closed = true
	u.fallback.Reset()
	if u.staged != nil {
		if u.backend.acquireOp() == nil {
			defer u.backend.releaseOp()
			_ = u.staged.Abort(ctx)
		}
	}
	return nil
}
