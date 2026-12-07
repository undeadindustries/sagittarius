package fsservice

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

const maxSymlinkHops = 40

// EncodeWriteBytes converts editor text into exact on-disk UTF-8 bytes honoring
// EOL ("crlf" vs "lf"), leading UTF-8 BOM, and absence/presence of a trailing newline.
func EncodeWriteBytes(text, eol string, bom bool) ([]byte, error) {
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	var body string
	if strings.EqualFold(strings.TrimSpace(eol), "crlf") {
		body = strings.ReplaceAll(normalized, "\n", "\r\n")
	} else {
		body = normalized
	}
	totalLen := len(body)
	if bom {
		totalLen += len(utf8BOM)
	}
	if totalLen > protocol.MaxFSWriteBytes {
		return nil, rpcErr(protocol.ErrCodeFSTooLarge, "file exceeds 4 MiB single-shot editor write limit")
	}
	out := make([]byte, 0, totalLen)
	if bom {
		out = append(out, utf8BOM...)
	}
	out = append(out, body...)
	return out, nil
}

func sha256HexBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func fsConflictErr(rel, currentHash string, mtimeNano int64) *jsonrpc.RPCError {
	return &jsonrpc.RPCError{
		Code:    protocol.ErrCodeFSConflict,
		Message: fmt.Sprintf("write %s: file changed on disk since last read", rel),
		Data: protocol.FSConflictData{
			CurrentHash: currentHash,
			MtimeNano:   mtimeNano,
		},
	}
}

// ── LocalBackend Write ───────────────────────────────────────────────────────

// Write atomically saves UTF-8 text to in.Path inside b's confined *os.Root,
// checking in.IfHash / in.CreateOnly and resolving trailing symlinks inside root.
func (b *LocalBackend) Write(ctx context.Context, in protocol.FSWriteParams) (*protocol.FSWriteResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, mapFSError("write", in.Path, err)
	}
	rel, err := cleanMutableRel(in.Path, runtime.GOOS == "windows", b.absRoot)
	if err != nil {
		return nil, err
	}
	payload, err := EncodeWriteBytes(in.Text, in.EOL, in.BOM)
	if err != nil {
		return nil, err
	}

	targetRel, err := b.resolveLocalWriteTargetRel(rel)
	if err != nil {
		return nil, err
	}
	// Re-check protected guard on symlink-resolved target!
	if IsProtectedMutationRel(targetRel) {
		return nil, rpcErr(protocol.ErrCodeFSProtected, fmt.Sprintf("%s points to a protected path", rel))
	}
	if _, cErr := cleanMutableRel(targetRel, runtime.GOOS == "windows", b.absRoot); cErr != nil {
		return nil, cErr
	}

	targetOS := toOSRel(targetRel)
	perm := fs.FileMode(0o644)
	existingInfo, statErr := b.osRoot.Lstat(targetOS)
	if statErr == nil {
		if existingInfo.IsDir() {
			return nil, rpcErr(jsonrpc.ErrInvalidParams, fmt.Sprintf("write %s: target is a directory", rel))
		}
		if p := existingInfo.Mode().Perm(); p != 0 {
			perm = p
		}
		if in.CreateOnly {
			return nil, fsConflictErr(rel, "", existingInfo.ModTime().UnixNano())
		}
		if in.IfHash != "" {
			curHash, hErr := b.hashLocalFileUnbounded(targetOS)
			if hErr != nil {
				return nil, mapFSError("write", rel, hErr)
			}
			if !strings.EqualFold(curHash, strings.TrimSpace(in.IfHash)) {
				return nil, fsConflictErr(rel, curHash, existingInfo.ModTime().UnixNano())
			}
		}
	} else if errors.Is(statErr, fs.ErrNotExist) {
		if in.IfHash != "" {
			return nil, fsConflictErr(rel, "", 0)
		}
	} else {
		return nil, mapFSError("write", rel, statErr)
	}

	parentRel := path.Dir(targetRel)
	if parentRel != "." && parentRel != "" {
		if mErr := b.osRoot.MkdirAll(toOSRel(parentRel), 0o755); mErr != nil {
			return nil, mapFSError("write", rel, mErr)
		}
	}

	if err := b.atomicWriteInOSRoot(parentRel, targetOS, payload, perm); err != nil {
		return nil, mapFSError("write", rel, err)
	}

	st, err := b.Stat(ctx, protocol.FSStatParams{Ref: in.Ref, Path: rel})
	if err != nil {
		return nil, err
	}
	return &protocol.FSWriteResult{
		Entry:   st.Entry,
		Hash:    sha256HexBytes(payload),
		AbsPath: filepath.Join(b.absRoot, filepath.FromSlash(targetRel)),
	}, nil
}

func (b *LocalBackend) resolveLocalWriteTargetRel(rel string) (string, error) {
	cur := rel
	for hop := 0; hop < maxSymlinkHops; hop++ {
		lfi, err := b.osRoot.Lstat(toOSRel(cur))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return cur, nil
			}
			return "", mapFSError("write", rel, err)
		}
		if lfi.Mode()&fs.ModeSymlink == 0 {
			return cur, nil
		}
		dest, rErr := b.osRoot.Readlink(toOSRel(cur))
		if rErr != nil {
			return "", mapFSError("write", rel, rErr)
		}
		destSlash := filepath.ToSlash(dest)
		if strings.HasPrefix(destSlash, "/") || (len(destSlash) >= 2 && isASCIIAlpha(destSlash[0]) && destSlash[1] == ':') {
			return "", rpcErr(protocol.ErrCodePermissionDenied, fmt.Sprintf("write %s: symlink escapes workspace root", rel))
		}
		joined := destSlash
		if parent := path.Dir(cur); parent != "." && parent != "" {
			joined = parent + "/" + destSlash
		}
		cleaned, cErr := CleanRelPath(joined, false, runtime.GOOS == "windows")
		if cErr != nil {
			return "", cErr
		}
		cur = cleaned
	}
	return "", rpcErr(jsonrpc.ErrInvalidParams, fmt.Sprintf("write %s: too many symlink hops", rel))
}

func (b *LocalBackend) hashLocalFileUnbounded(osRel string) (string, error) {
	f, err := b.osRoot.Open(osRel)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	buf := make([]byte, 128*1024)
	for {
		n, rErr := f.Read(buf)
		if n > 0 {
			_, _ = h.Write(buf[:n])
		}
		if rErr != nil {
			if errors.Is(rErr, io.EOF) {
				break
			}
			return "", rErr
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (b *LocalBackend) atomicWriteInOSRoot(parentRel, targetOS string, payload []byte, perm fs.FileMode) error {
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return err
	}
	tmpName := ".sag-tmp-" + hex.EncodeToString(rnd[:])
	tmpRel := tmpName
	if parentRel != "." && parentRel != "" {
		tmpRel = parentRel + "/" + tmpName
	}
	tmpOS := toOSRel(tmpRel)

	f, err := b.osRoot.OpenFile(tmpOS, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	_, wErr := f.Write(payload)
	sErr := f.Sync()
	cErr := f.Close()
	if wErr != nil {
		_ = b.osRoot.Remove(tmpOS)
		return wErr
	}
	if sErr != nil {
		_ = b.osRoot.Remove(tmpOS)
		return sErr
	}
	if cErr != nil {
		_ = b.osRoot.Remove(tmpOS)
		return cErr
	}
	if rErr := b.osRoot.Rename(tmpOS, targetOS); rErr != nil {
		_ = b.osRoot.Remove(tmpOS)
		return rErr
	}
	return nil
}

// ── HostBackend Write ────────────────────────────────────────────────────────

// Write atomically saves UTF-8 text to in.Path on the remote/host workspace,
// checking in.IfHash / in.CreateOnly before committing.
func (b *HostBackend) Write(ctx context.Context, in protocol.FSWriteParams) (*protocol.FSWriteResult, error) {
	rel, err := cleanMutableRel(in.Path, b.windows, b.ws.Root())
	if err != nil {
		return nil, err
	}
	payload, err := EncodeWriteBytes(in.Text, in.EOL, in.BOM)
	if err != nil {
		return nil, err
	}

	return runWithCtx(ctx, func() (*protocol.FSWriteResult, error) {
		targetAbs, tErr := b.resolveNewTargetAbs(rel)
		if tErr != nil {
			return nil, tErr
		}
		// If file or symlink already exists, resolve symlink inside workspace so we
		// check/preserve the real target's permissions and hash!
		perm := fs.FileMode(0o644)
		if lfi, lErr := b.host.Lstat(targetAbs); lErr == nil {
			resolvedAbs, rErr := b.ws.ResolvePath(rel)
			if rErr != nil {
				return nil, mapFSError("write", rel, rErr)
			}
			targetAbs = resolvedAbs
			fi, sErr := b.host.Stat(targetAbs)
			if sErr == nil {
				if fi.IsDir() {
					return nil, rpcErr(jsonrpc.ErrInvalidParams, fmt.Sprintf("write %s: target is a directory", rel))
				}
				if p := fi.Mode().Perm(); p != 0 {
					perm = p
				}
				if in.CreateOnly {
					return nil, fsConflictErr(rel, "", fi.ModTime().UnixNano())
				}
				if in.IfHash != "" {
					existingBytes, readErr := b.host.ReadFile(targetAbs)
					if readErr != nil {
						return nil, mapFSError("write", rel, readErr)
					}
					curHash := sha256HexBytes(existingBytes)
					if !strings.EqualFold(curHash, strings.TrimSpace(in.IfHash)) {
						return nil, fsConflictErr(rel, curHash, fi.ModTime().UnixNano())
					}
				}
			} else if errors.Is(sErr, fs.ErrNotExist) {
				if in.IfHash != "" {
					return nil, fsConflictErr(rel, "", lfi.ModTime().UnixNano())
				}
			} else {
				return nil, mapFSError("write", rel, sErr)
			}
		} else if errors.Is(lErr, fs.ErrNotExist) {
			if in.IfHash != "" {
				return nil, fsConflictErr(rel, "", 0)
			}
		} else {
			return nil, mapFSError("write", rel, lErr)
		}

		if parent := path.Dir(rel); parent != "." && parent != "" {
			parentAbs, pErr := b.resolveNewTargetAbs(parent)
			if pErr != nil {
				return nil, pErr
			}
			if mErr := b.host.MkdirAll(parentAbs, 0o755); mErr != nil {
				return nil, mapFSError("write", rel, mErr)
			}
		}

		if wErr := b.host.WriteFile(targetAbs, payload, perm); wErr != nil {
			return nil, mapFSError("write", rel, wErr)
		}
		st, sErr := b.Stat(ctx, protocol.FSStatParams{Ref: in.Ref, Path: rel})
		if sErr != nil {
			return nil, sErr
		}
		return &protocol.FSWriteResult{
			Entry:   st.Entry,
			Hash:    sha256HexBytes(payload),
			AbsPath: targetAbs,
		}, nil
	})
}
