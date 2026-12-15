package fsservice

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

const (
	trashPayloadName   = "payload"
	trashManifestName  = "manifest.json"
	trashGitignoreBody = "*\n"
	orphanGracePeriod  = 5 * time.Minute
	staleTempMaxAge    = time.Hour
	maxMeasureEntries  = 50000
)

type trashManifest struct {
	Version   int    `json:"version"`
	TrashID   string `json:"trashId"`
	OrigPath  string `json:"origPath"`
	Kind      string `json:"kind"`
	Bytes     int64  `json:"bytes"`
	DeletedAt string `json:"deletedAt"`
}

func newTrashID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate trash id: %w", err)
	}
	return "t-" + hex.EncodeToString(b[:]), nil
}

// IsValidTrashID validates that id matches the daemon-minted `t-<32 lowercase hex>` format.
func IsValidTrashID(id string) bool {
	if len(id) != 34 || !strings.HasPrefix(id, "t-") {
		return false
	}
	for i := 2; i < len(id); i++ {
		c := id[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func collapseRedundantRoots(rels []string) []string {
	deduped := make([]string, 0, len(rels))
	seen := make(map[string]bool, len(rels))
	for _, r := range rels {
		if !seen[r] {
			seen[r] = true
			deduped = append(deduped, r)
		}
	}
	slices.Sort(deduped)
	out := make([]string, 0, len(deduped))
	for _, r := range deduped {
		covered := false
		for _, anc := range out {
			if r == anc || strings.HasPrefix(r, anc+"/") {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, r)
		}
	}
	return out
}

// ── LocalBackend Trash ───────────────────────────────────────────────────────

func (b *LocalBackend) ensureLocalTrashDir() error {
	trashDir := b.trashRelDir()
	osTrash := toOSRel(trashDir)
	if err := b.osRoot.MkdirAll(osTrash, 0o700); err != nil {
		return mapFSError("init trash", trashDir, err)
	}
	gi := toOSRel(trashDir + "/.gitignore")
	if _, err := b.osRoot.Lstat(gi); errors.Is(err, fs.ErrNotExist) {
		_ = b.osRoot.WriteFile(gi, []byte(trashGitignoreBody), 0o644)
	}
	return nil
}

// Trash moves each path in in.Paths into <root>/<projectDir>/trash/<id>/payload
// (or permanently removes it when in.Permanent is true).
func (b *LocalBackend) Trash(ctx context.Context, in protocol.FSTrashParams) (*protocol.FSTrashResult, error) {
	if len(in.Paths) == 0 {
		return nil, rpcErr(jsonrpc.ErrInvalidParams, "paths must not be empty")
	}
	cleaned := make([]string, 0, len(in.Paths))
	resolvedMap := make(map[string]string, len(in.Paths))
	for _, raw := range in.Paths {
		rel, resolvedRel, err := b.resolveMutableRel(raw, false)
		if err != nil {
			return nil, err
		}
		cleaned = append(cleaned, rel)
		resolvedMap[rel] = resolvedRel
	}
	roots := collapseRedundantRoots(cleaned)

	if !in.Permanent {
		if err := b.ensureLocalTrashDir(); err != nil {
			return nil, err
		}
	}

	type trashPre struct {
		rel       string
		srcOS     string
		kind      string
		sizeBytes int64
	}
	planned := make([]trashPre, 0, len(roots))
	for _, rel := range roots {
		if err := ctx.Err(); err != nil {
			return nil, mapFSError("trash", rel, err)
		}
		srcOS := toOSRel(resolvedMap[rel])
		lfi, err := b.osRoot.Lstat(srcOS)
		if err != nil {
			return nil, mapFSError("trash", rel, err)
		}
		planned = append(planned, trashPre{
			rel:       rel,
			srcOS:     srcOS,
			kind:      classifyDirEntryKind(lfi.Mode().Type()),
			sizeBytes: b.measureLocalSizeBounded(srcOS, lfi),
		})
	}

	type movedLocal struct {
		srcOS     string
		bucketOS  string
		payloadOS string
	}
	var moved []movedLocal
	rollbackMoved := func() {
		for idx := len(moved) - 1; idx >= 0; idx-- {
			m := moved[idx]
			_ = b.osRoot.Rename(m.payloadOS, m.srcOS)
			_ = b.osRoot.RemoveAll(m.bucketOS)
		}
	}

	items := make([]protocol.FSTrashedItem, 0, len(planned))
	for _, p := range planned {
		if err := ctx.Err(); err != nil {
			if !in.Permanent {
				rollbackMoved()
			}
			return nil, mapFSError("trash", p.rel, err)
		}

		if in.Permanent {
			if rErr := b.osRoot.RemoveAll(p.srcOS); rErr != nil {
				return nil, mapFSError("delete", p.rel, rErr)
			}
			items = append(items, protocol.FSTrashedItem{
				Path:  p.rel,
				Kind:  p.kind,
				Bytes: p.sizeBytes,
			})
			continue
		}

		tid, err := newTrashID()
		if err != nil {
			rollbackMoved()
			return nil, rpcErr(jsonrpc.ErrInternal, err.Error())
		}
		bucketRel := b.trashRelDir() + "/" + tid
		bucketOS := toOSRel(bucketRel)
		if mErr := b.osRoot.MkdirAll(bucketOS, 0o700); mErr != nil {
			rollbackMoved()
			return nil, mapFSError("trash", p.rel, mErr)
		}

		manifest := trashManifest{
			Version:   1,
			TrashID:   tid,
			OrigPath:  p.rel,
			Kind:      p.kind,
			Bytes:     p.sizeBytes,
			DeletedAt: time.Now().UTC().Format(time.RFC3339Nano),
		}
		rawManifest, mErr := json.Marshal(manifest)
		if mErr != nil {
			_ = b.osRoot.RemoveAll(bucketOS)
			rollbackMoved()
			return nil, rpcErr(jsonrpc.ErrInternal, mErr.Error())
		}
		manifestOS := toOSRel(bucketRel + "/" + trashManifestName)
		if wErr := b.atomicWriteInOSRoot(bucketRel, manifestOS, rawManifest, 0o600); wErr != nil {
			_ = b.osRoot.RemoveAll(bucketOS)
			rollbackMoved()
			return nil, mapFSError("trash", p.rel, wErr)
		}

		payloadOS := toOSRel(bucketRel + "/" + trashPayloadName)
		if rErr := b.osRoot.Rename(p.srcOS, payloadOS); rErr != nil {
			_ = b.osRoot.RemoveAll(bucketOS)
			rollbackMoved()
			if isCrossDeviceErr(rErr) {
				return nil, rpcErr(protocol.ErrCodeFSTrashUnavailable, fmt.Sprintf("trash %s: item sits on a separate filesystem; confirm permanent delete", p.rel))
			}
			return nil, mapFSError("trash", p.rel, rErr)
		}

		moved = append(moved, movedLocal{
			srcOS:     p.srcOS,
			bucketOS:  bucketOS,
			payloadOS: payloadOS,
		})
		items = append(items, protocol.FSTrashedItem{
			TrashID: tid,
			Path:    p.rel,
			Kind:    p.kind,
			Bytes:   p.sizeBytes,
		})
	}
	return &protocol.FSTrashResult{Items: items}, nil
}

func (b *LocalBackend) measureLocalSizeBounded(osRel string, lfi fs.FileInfo) int64 {
	if lfi.Mode()&fs.ModeSymlink != 0 {
		return 0
	}
	if !lfi.IsDir() {
		return lfi.Size()
	}
	var total int64
	var seen int
	_ = fs.WalkDir(b.osRoot.FS(), filepath.ToSlash(osRel), func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		seen++
		if seen > maxMeasureEntries {
			return fs.SkipAll
		}
		if !d.IsDir() && d.Type()&fs.ModeSymlink == 0 {
			if info, iErr := d.Info(); iErr == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

// Restore moves trashed items back to their recorded workspace paths.
func (b *LocalBackend) Restore(ctx context.Context, in protocol.FSRestoreParams) (*protocol.FSRestoreResult, error) {
	if len(in.TrashIDs) == 0 {
		return nil, rpcErr(jsonrpc.ErrInvalidParams, "trashIds must not be empty")
	}
	out := &protocol.FSRestoreResult{
		Restored: []protocol.FSRestoredItem{},
	}
	for _, tid := range in.TrashIDs {
		if err := ctx.Err(); err != nil {
			return nil, mapFSError("restore", tid, err)
		}
		if !IsValidTrashID(tid) {
			return nil, rpcErr(jsonrpc.ErrInvalidParams, fmt.Sprintf("invalid trashId %q", tid))
		}
		bucketRel := b.trashRelDir() + "/" + tid
		manifestBytes, err := b.osRoot.ReadFile(toOSRel(bucketRel + "/" + trashManifestName))
		if err != nil {
			return nil, mapFSError("restore", tid, err)
		}
		var m trashManifest
		if uErr := json.Unmarshal(manifestBytes, &m); uErr != nil {
			return nil, rpcErr(jsonrpc.ErrInternal, fmt.Sprintf("corrupt trash manifest %s: %v", tid, uErr))
		}
		origRel, resolvedOrigRel, err := b.resolveMutableRel(m.OrigPath, false)
		if err != nil {
			return nil, err
		}
		origOS := toOSRel(resolvedOrigRel)
		payloadOS := toOSRel(bucketRel + "/" + trashPayloadName)
		if _, pErr := b.osRoot.Lstat(payloadOS); pErr != nil {
			return nil, mapFSError("restore", tid, pErr)
		}

		if _, lErr := b.osRoot.Lstat(origOS); lErr == nil {
			if !in.Overwrite {
				out.Conflicts = append(out.Conflicts, origRel)
				continue
			}
			if rErr := b.osRoot.RemoveAll(origOS); rErr != nil {
				return nil, mapFSError("restore", origRel, rErr)
			}
		}

		if parent := path.Dir(resolvedOrigRel); parent != "." && parent != "" {
			if mErr := b.osRoot.MkdirAll(toOSRel(parent), 0o755); mErr != nil {
				return nil, mapFSError("restore", origRel, mErr)
			}
		}
		if rErr := b.osRoot.Rename(payloadOS, origOS); rErr != nil {
			return nil, mapFSError("restore", origRel, rErr)
		}
		_ = b.osRoot.RemoveAll(toOSRel(bucketRel))
		out.Restored = append(out.Restored, protocol.FSRestoredItem{
			TrashID: tid,
			Path:    origRel,
		})
	}
	return out, nil
}

// TrashList lists recoverable items in <root>/<projectDir>/trash newest-first.
func (b *LocalBackend) TrashList(ctx context.Context) (*protocol.FSTrashListResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, mapFSError("trashList", "", err)
	}
	trashDir := b.trashRelDir()
	f, err := b.osRoot.Open(toOSRel(trashDir))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return &protocol.FSTrashListResult{Items: []protocol.FSTrashEntry{}}, nil
		}
		return nil, mapFSError("trashList", trashDir, err)
	}
	entries, err := f.ReadDir(-1)
	_ = f.Close()
	if err != nil {
		return nil, mapFSError("trashList", trashDir, err)
	}

	items := make([]protocol.FSTrashEntry, 0, len(entries))
	for _, de := range entries {
		if !de.IsDir() || !IsValidTrashID(de.Name()) {
			continue
		}
		tid := de.Name()
		bucketRel := trashDir + "/" + tid
		if _, pErr := b.osRoot.Lstat(toOSRel(bucketRel + "/" + trashPayloadName)); pErr != nil {
			continue
		}
		raw, rErr := b.osRoot.ReadFile(toOSRel(bucketRel + "/" + trashManifestName))
		if rErr != nil {
			continue
		}
		var m trashManifest
		if json.Unmarshal(raw, &m) != nil || m.OrigPath == "" {
			continue
		}
		items = append(items, protocol.FSTrashEntry{
			TrashID:   tid,
			Path:      m.OrigPath,
			Kind:      m.Kind,
			DeletedAt: m.DeletedAt,
			Bytes:     m.Bytes,
		})
	}
	slices.SortFunc(items, func(a, b protocol.FSTrashEntry) int {
		if a.DeletedAt != b.DeletedAt {
			if a.DeletedAt > b.DeletedAt {
				return -1
			}
			return 1
		}
		return strings.Compare(a.TrashID, b.TrashID)
	})
	return &protocol.FSTrashListResult{Items: items}, nil
}

// TrashPurge permanently removes specific trash entries from <root>/<projectDir>/trash.
func (b *LocalBackend) TrashPurge(ctx context.Context, in protocol.FSTrashPurgeParams) (*protocol.FSTrashPurgeResult, error) {
	if len(in.TrashIDs) == 0 {
		return nil, rpcErr(jsonrpc.ErrInvalidParams, "trashIds must not be empty")
	}
	trashDir := b.trashRelDir()
	purged := 0
	for _, tid := range in.TrashIDs {
		if err := ctx.Err(); err != nil {
			return nil, mapFSError("trashPurge", tid, err)
		}
		if !IsValidTrashID(tid) {
			return nil, rpcErr(jsonrpc.ErrInvalidParams, fmt.Sprintf("invalid trashId %q", tid))
		}
		bucketOS := toOSRel(trashDir + "/" + tid)
		if _, err := b.osRoot.Lstat(bucketOS); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err := b.osRoot.RemoveAll(bucketOS); err != nil {
			return nil, mapFSError("trashPurge", tid, err)
		}
		purged++
	}
	return &protocol.FSTrashPurgeResult{Purged: purged}, nil
}

// SweepTrash enforces retention and total-byte caps on <root>/<projectDir>/trash,
// hands expired local entries off to the OS trash, and cleans orphaned buckets
// and stale `.sag-tmp-*` files.
func (b *LocalBackend) SweepTrash(ctx context.Context, retention time.Duration, maxBytes int64) error {
	now := time.Now().UTC()
	b.sweepLocalStaleTemps(now)

	trashDir := b.trashRelDir()
	f, err := b.osRoot.Open(toOSRel(trashDir))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	entries, err := f.ReadDir(-1)
	_ = f.Close()
	if err != nil {
		return err
	}

	type liveBucket struct {
		tid       string
		origBase  string
		deletedAt time.Time
		bytes     int64
	}
	var live []liveBucket
	var totalBytes int64

	for _, de := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := de.Name()
		if name == ".gitignore" {
			continue
		}
		bucketRel := trashDir + "/" + name
		bucketOS := toOSRel(bucketRel)
		if !de.IsDir() || !IsValidTrashID(name) {
			if info, iErr := de.Info(); iErr == nil && now.Sub(info.ModTime()) > orphanGracePeriod {
				_ = b.osRoot.RemoveAll(bucketOS)
			}
			continue
		}

		payloadOS := toOSRel(bucketRel + "/" + trashPayloadName)
		manifestOS := toOSRel(bucketRel + "/" + trashManifestName)
		_, pErr := b.osRoot.Lstat(payloadOS)
		rawManifest, mErr := b.osRoot.ReadFile(manifestOS)
		if pErr != nil || mErr != nil {
			if info, iErr := de.Info(); iErr == nil && now.Sub(info.ModTime()) > orphanGracePeriod {
				_ = b.osRoot.RemoveAll(bucketOS)
			}
			continue
		}

		var m trashManifest
		if json.Unmarshal(rawManifest, &m) != nil {
			if info, iErr := de.Info(); iErr == nil && now.Sub(info.ModTime()) > orphanGracePeriod {
				_ = b.osRoot.RemoveAll(bucketOS)
			}
			continue
		}
		deletedTime, tErr := time.Parse(time.RFC3339Nano, m.DeletedAt)
		if tErr != nil {
			deletedTime = now
		}

		if retention > 0 && now.Sub(deletedTime) > retention {
			b.evictLocalBucketToOSTrash(ctx, name, path.Base(m.OrigPath))
			continue
		}
		live = append(live, liveBucket{
			tid:       name,
			origBase:  path.Base(m.OrigPath),
			deletedAt: deletedTime,
			bytes:     max(0, m.Bytes),
		})
		totalBytes += max(0, m.Bytes)
	}

	// Evict oldest buckets first until remaining bytes fit within maxBytes.
	if maxBytes > 0 && totalBytes > maxBytes {
		slices.SortFunc(live, func(a, b liveBucket) int {
			return a.deletedAt.Compare(b.deletedAt)
		})
		for _, item := range live {
			if totalBytes <= maxBytes {
				break
			}
			b.evictLocalBucketToOSTrash(ctx, item.tid, item.origBase)
			totalBytes -= item.bytes
		}
	}
	return nil
}

func (b *LocalBackend) evictLocalBucketToOSTrash(ctx context.Context, tid, origBase string) {
	bucketRel := b.trashRelDir() + "/" + tid
	bucketAbs := filepath.Join(b.absRoot, filepath.FromSlash(bucketRel))
	payloadAbs := filepath.Join(bucketAbs, trashPayloadName)

	targetAbs := payloadAbs
	cleanBase := strings.TrimSpace(origBase)
	if cleanBase != "" && cleanBase != "." && cleanBase != ".." && cleanBase != trashManifestName && !strings.ContainsAny(cleanBase, `/\`) {
		namedAbs := filepath.Join(bucketAbs, cleanBase)
		if os.Rename(payloadAbs, namedAbs) == nil {
			targetAbs = namedAbs
		}
	}
	// Hand payload to OS Trash (Finder / FreeDesktop / Recycle Bin) when available,
	// then remove the empty metadata bucket.
	_ = moveLocalPathToOSTrash(ctx, targetAbs)
	_ = b.osRoot.RemoveAll(toOSRel(bucketRel))
}

func (b *LocalBackend) sweepLocalStaleTemps(now time.Time) {
	cutoff := now.Add(-staleTempMaxAge)
	_ = fs.WalkDir(b.osRoot.FS(), ".", func(p string, d fs.DirEntry, walkErr error) error {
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
		if info, err := b.osRoot.Lstat(toOSRel(p)); err == nil && info.Mode().IsRegular() && info.ModTime().Before(cutoff) {
			_ = b.osRoot.Remove(toOSRel(p))
		}
		return nil
	})
}

// ── HostBackend Trash ────────────────────────────────────────────────────────

func (b *HostBackend) hostTrashDirAbs() string {
	projDir := joinHostPath(b.windows, b.ws.Root(), b.projectDirName())
	return joinHostPath(b.windows, projDir, "trash")
}

func (b *HostBackend) ensureHostTrashDir() (string, error) {
	trashAbs := b.hostTrashDirAbs()
	if err := b.host.MkdirAll(trashAbs, 0o700); err != nil {
		return "", mapFSError("init trash", b.trashRelDir(), err)
	}
	giAbs := joinHostPath(b.windows, trashAbs, ".gitignore")
	if _, err := b.host.Lstat(giAbs); errors.Is(err, fs.ErrNotExist) {
		_ = b.host.WriteFile(giAbs, []byte(trashGitignoreBody), 0o644)
	}
	return trashAbs, nil
}

// Trash moves each path in in.Paths into <root>/<projectDir>/trash/<id>/payload
// on the remote/host workspace via a single atomic Host.Rename per root.
func (b *HostBackend) Trash(ctx context.Context, in protocol.FSTrashParams) (*protocol.FSTrashResult, error) {
	if len(in.Paths) == 0 {
		return nil, rpcErr(jsonrpc.ErrInvalidParams, "paths must not be empty")
	}
	cleaned := make([]string, 0, len(in.Paths))
	for _, raw := range in.Paths {
		rel, err := cleanMutableRelFor(raw, b.windows, b.ws.Root(), b.projectDirName())
		if err != nil {
			return nil, err
		}
		cleaned = append(cleaned, rel)
	}
	roots := collapseRedundantRoots(cleaned)

	return runHostOp(ctx, b, func() (*protocol.FSTrashResult, error) {
		var trashAbs string
		if !in.Permanent {
			var err error
			trashAbs, err = b.ensureHostTrashDir()
			if err != nil {
				return nil, err
			}
		}

		type trashPreHost struct {
			rel       string
			srcAbs    string
			kind      string
			sizeBytes int64
		}
		planned := make([]trashPreHost, 0, len(roots))
		for _, rel := range roots {
			if err := ctx.Err(); err != nil {
				return nil, mapFSError("trash", rel, err)
			}
			srcAbs, err := b.resolveExistingLeafAbs(rel)
			if err != nil {
				return nil, err
			}
			lfi, err := b.host.Lstat(srcAbs)
			if err != nil {
				return nil, mapFSError("trash", rel, err)
			}
			planned = append(planned, trashPreHost{
				rel:       rel,
				srcAbs:    srcAbs,
				kind:      classifyDirEntryKind(lfi.Mode().Type()),
				sizeBytes: b.measureHostSizeBounded(ctx, srcAbs, lfi),
			})
		}

		type movedHost struct {
			srcAbs     string
			bucketAbs  string
			payloadAbs string
		}
		var moved []movedHost
		rollbackMoved := func() {
			for idx := len(moved) - 1; idx >= 0; idx-- {
				m := moved[idx]
				_ = b.host.Rename(m.payloadAbs, m.srcAbs)
				_ = b.removeHostTree(context.Background(), m.bucketAbs)
			}
		}

		items := make([]protocol.FSTrashedItem, 0, len(planned))
		for _, p := range planned {
			if err := ctx.Err(); err != nil {
				if !in.Permanent {
					rollbackMoved()
				}
				return nil, mapFSError("trash", p.rel, err)
			}

			if in.Permanent {
				if err := b.removeHostTree(ctx, p.srcAbs); err != nil {
					return nil, mapFSError("delete", p.rel, err)
				}
				items = append(items, protocol.FSTrashedItem{
					Path:  p.rel,
					Kind:  p.kind,
					Bytes: p.sizeBytes,
				})
				continue
			}

			tid, err := newTrashID()
			if err != nil {
				rollbackMoved()
				return nil, rpcErr(jsonrpc.ErrInternal, err.Error())
			}
			bucketAbs := joinHostPath(b.windows, trashAbs, tid)
			if mErr := b.host.MkdirAll(bucketAbs, 0o700); mErr != nil {
				rollbackMoved()
				return nil, mapFSError("trash", p.rel, mErr)
			}
			manifest := trashManifest{
				Version:   1,
				TrashID:   tid,
				OrigPath:  p.rel,
				Kind:      p.kind,
				Bytes:     p.sizeBytes,
				DeletedAt: time.Now().UTC().Format(time.RFC3339Nano),
			}
			rawManifest, mErr := json.Marshal(manifest)
			if mErr != nil {
				_ = b.removeHostTree(context.Background(), bucketAbs)
				rollbackMoved()
				return nil, rpcErr(jsonrpc.ErrInternal, mErr.Error())
			}
			if wErr := b.writeHostManifestAtomic(bucketAbs, rawManifest); wErr != nil {
				_ = b.removeHostTree(context.Background(), bucketAbs)
				rollbackMoved()
				return nil, mapFSError("trash", p.rel, wErr)
			}

			payloadAbs := joinHostPath(b.windows, bucketAbs, trashPayloadName)
			if rErr := b.host.Rename(p.srcAbs, payloadAbs); rErr != nil {
				_ = b.removeHostTree(context.Background(), bucketAbs)
				rollbackMoved()
				if isCrossDeviceErr(rErr) {
					return nil, rpcErr(protocol.ErrCodeFSTrashUnavailable, fmt.Sprintf("trash %s: item sits on a separate filesystem; confirm permanent delete", p.rel))
				}
				return nil, mapFSError("trash", p.rel, rErr)
			}

			moved = append(moved, movedHost{
				srcAbs:     p.srcAbs,
				bucketAbs:  bucketAbs,
				payloadAbs: payloadAbs,
			})
			items = append(items, protocol.FSTrashedItem{
				TrashID: tid,
				Path:    p.rel,
				Kind:    p.kind,
				Bytes:   p.sizeBytes,
			})
		}
		return &protocol.FSTrashResult{Items: items}, nil
	})
}

func (b *HostBackend) writeHostManifestAtomic(bucketAbs string, rawManifest []byte) error {
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return err
	}
	tmpAbs := joinHostPath(b.windows, bucketAbs, ".sag-tmp-manifest-"+hex.EncodeToString(rnd[:]))
	manifestAbs := joinHostPath(b.windows, bucketAbs, trashManifestName)
	if wErr := b.host.WriteFile(tmpAbs, rawManifest, 0o600); wErr != nil {
		_ = b.host.Remove(tmpAbs)
		return wErr
	}
	if rErr := b.host.Rename(tmpAbs, manifestAbs); rErr != nil {
		_ = b.host.Remove(tmpAbs)
		return rErr
	}
	return nil
}

// Restore restores trashed items on the target Host back to their recorded paths.
func (b *HostBackend) Restore(ctx context.Context, in protocol.FSRestoreParams) (*protocol.FSRestoreResult, error) {
	if len(in.TrashIDs) == 0 {
		return nil, rpcErr(jsonrpc.ErrInvalidParams, "trashIds must not be empty")
	}
	for _, tid := range in.TrashIDs {
		if !IsValidTrashID(tid) {
			return nil, rpcErr(jsonrpc.ErrInvalidParams, fmt.Sprintf("invalid trashId %q", tid))
		}
	}

	return runHostOp(ctx, b, func() (*protocol.FSRestoreResult, error) {
		trashAbs := b.hostTrashDirAbs()
		out := &protocol.FSRestoreResult{
			Restored: []protocol.FSRestoredItem{},
		}
		for _, tid := range in.TrashIDs {
			if err := ctx.Err(); err != nil {
				return nil, mapFSError("restore", tid, err)
			}
			bucketAbs := joinHostPath(b.windows, trashAbs, tid)
			manifestAbs := joinHostPath(b.windows, bucketAbs, trashManifestName)
			payloadAbs := joinHostPath(b.windows, bucketAbs, trashPayloadName)

			rawManifest, err := b.host.ReadFile(manifestAbs)
			if err != nil {
				return nil, mapFSError("restore", tid, err)
			}
			var m trashManifest
			if uErr := json.Unmarshal(rawManifest, &m); uErr != nil {
				return nil, rpcErr(jsonrpc.ErrInternal, fmt.Sprintf("corrupt trash manifest %s: %v", tid, uErr))
			}
			origRel, err := cleanMutableRelFor(m.OrigPath, b.windows, b.ws.Root(), b.projectDirName())
			if err != nil {
				return nil, err
			}
			if _, pErr := b.host.Lstat(payloadAbs); pErr != nil {
				return nil, mapFSError("restore", tid, pErr)
			}

			origAbs, err := b.resolveNewTargetAbs(origRel)
			if err != nil {
				return nil, err
			}
			if _, lErr := b.host.Lstat(origAbs); lErr == nil {
				if !in.Overwrite {
					out.Conflicts = append(out.Conflicts, origRel)
					continue
				}
				if rErr := b.removeHostTree(ctx, origAbs); rErr != nil {
					return nil, mapFSError("restore", origRel, rErr)
				}
			}

			if parent := path.Dir(origRel); parent != "." && parent != "" {
				parentAbs, pErr := b.resolveNewTargetAbs(parent)
				if pErr != nil {
					return nil, pErr
				}
				if mErr := b.host.MkdirAll(parentAbs, 0o755); mErr != nil {
					return nil, mapFSError("restore", origRel, mErr)
				}
			}
			if rErr := b.host.Rename(payloadAbs, origAbs); rErr != nil {
				return nil, mapFSError("restore", origRel, rErr)
			}
			_ = b.removeHostTree(ctx, bucketAbs)
			out.Restored = append(out.Restored, protocol.FSRestoredItem{
				TrashID: tid,
				Path:    origRel,
			})
		}
		return out, nil
	})
}

// TrashList lists recoverable items in <root>/<projectDir>/trash on the target Host.
func (b *HostBackend) TrashList(ctx context.Context) (*protocol.FSTrashListResult, error) {
	return runHostOp(ctx, b, func() (*protocol.FSTrashListResult, error) {
		trashAbs := b.hostTrashDirAbs()
		entries, err := b.host.ReadDir(trashAbs)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return &protocol.FSTrashListResult{Items: []protocol.FSTrashEntry{}}, nil
			}
			return nil, mapFSError("trashList", b.trashRelDir(), err)
		}
		items := make([]protocol.FSTrashEntry, 0, len(entries))
		for _, de := range entries {
			if !de.IsDir() || !IsValidTrashID(de.Name()) {
				continue
			}
			tid := de.Name()
			bucketAbs := joinHostPath(b.windows, trashAbs, tid)
			if _, pErr := b.host.Lstat(joinHostPath(b.windows, bucketAbs, trashPayloadName)); pErr != nil {
				continue
			}
			raw, rErr := b.host.ReadFile(joinHostPath(b.windows, bucketAbs, trashManifestName))
			if rErr != nil {
				continue
			}
			var m trashManifest
			if json.Unmarshal(raw, &m) != nil || m.OrigPath == "" {
				continue
			}
			items = append(items, protocol.FSTrashEntry{
				TrashID:   tid,
				Path:      m.OrigPath,
				Kind:      m.Kind,
				DeletedAt: m.DeletedAt,
				Bytes:     m.Bytes,
			})
		}
		slices.SortFunc(items, func(a, b protocol.FSTrashEntry) int {
			if a.DeletedAt != b.DeletedAt {
				if a.DeletedAt > b.DeletedAt {
					return -1
				}
				return 1
			}
			return strings.Compare(a.TrashID, b.TrashID)
		})
		return &protocol.FSTrashListResult{Items: items}, nil
	})
}

// TrashPurge permanently removes specific trash entries on the target Host.
func (b *HostBackend) TrashPurge(ctx context.Context, in protocol.FSTrashPurgeParams) (*protocol.FSTrashPurgeResult, error) {
	if len(in.TrashIDs) == 0 {
		return nil, rpcErr(jsonrpc.ErrInvalidParams, "trashIds must not be empty")
	}
	for _, tid := range in.TrashIDs {
		if !IsValidTrashID(tid) {
			return nil, rpcErr(jsonrpc.ErrInvalidParams, fmt.Sprintf("invalid trashId %q", tid))
		}
	}
	return runHostOp(ctx, b, func() (*protocol.FSTrashPurgeResult, error) {
		trashAbs := b.hostTrashDirAbs()
		purged := 0
		for _, tid := range in.TrashIDs {
			if err := ctx.Err(); err != nil {
				return nil, mapFSError("trashPurge", tid, err)
			}
			bucketAbs := joinHostPath(b.windows, trashAbs, tid)
			if _, lErr := b.host.Lstat(bucketAbs); errors.Is(lErr, fs.ErrNotExist) {
				continue
			}
			if err := b.removeHostTree(ctx, bucketAbs); err != nil {
				return nil, mapFSError("trashPurge", tid, err)
			}
			purged++
		}
		return &protocol.FSTrashPurgeResult{Purged: purged}, nil
	})
}

// SweepTrash purges expired, over-budget, and orphaned trash buckets on the
// remote/host workspace.
func (b *HostBackend) SweepTrash(ctx context.Context, retention time.Duration, maxBytes int64) error {
	_, err := runHostOp(ctx, b, func() (struct{}, error) {
		trashAbs := b.hostTrashDirAbs()
		entries, err := b.host.ReadDir(trashAbs)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return struct{}{}, nil
			}
			return struct{}{}, err
		}

		now := time.Now().UTC()
		type liveBucket struct {
			tid       string
			deletedAt time.Time
			bytes     int64
		}
		var live []liveBucket
		var totalBytes int64

		for _, de := range entries {
			if err := ctx.Err(); err != nil {
				return struct{}{}, err
			}
			name := de.Name()
			if name == ".gitignore" {
				continue
			}
			bucketAbs := joinHostPath(b.windows, trashAbs, name)
			if !de.IsDir() || !IsValidTrashID(name) {
				if info, iErr := de.Info(); iErr == nil && now.Sub(info.ModTime()) > orphanGracePeriod {
					_ = b.removeHostTree(ctx, bucketAbs)
				}
				continue
			}
			_, pErr := b.host.Lstat(joinHostPath(b.windows, bucketAbs, trashPayloadName))
			rawManifest, mErr := b.host.ReadFile(joinHostPath(b.windows, bucketAbs, trashManifestName))
			if pErr != nil || mErr != nil {
				if info, iErr := de.Info(); iErr == nil && now.Sub(info.ModTime()) > orphanGracePeriod {
					_ = b.removeHostTree(ctx, bucketAbs)
				}
				continue
			}
			var m trashManifest
			if json.Unmarshal(rawManifest, &m) != nil {
				if info, iErr := de.Info(); iErr == nil && now.Sub(info.ModTime()) > orphanGracePeriod {
					_ = b.removeHostTree(ctx, bucketAbs)
				}
				continue
			}
			deletedTime, tErr := time.Parse(time.RFC3339Nano, m.DeletedAt)
			if tErr != nil {
				deletedTime = now
			}
			if retention > 0 && now.Sub(deletedTime) > retention {
				_ = b.removeHostTree(ctx, bucketAbs)
				continue
			}
			live = append(live, liveBucket{
				tid:       name,
				deletedAt: deletedTime,
				bytes:     max(0, m.Bytes),
			})
			totalBytes += max(0, m.Bytes)
		}

		if maxBytes > 0 && totalBytes > maxBytes {
			slices.SortFunc(live, func(a, b liveBucket) int {
				return a.deletedAt.Compare(b.deletedAt)
			})
			for _, item := range live {
				if totalBytes <= maxBytes {
					break
				}
				_ = b.removeHostTree(ctx, joinHostPath(b.windows, trashAbs, item.tid))
				totalBytes -= item.bytes
			}
		}
		return struct{}{}, nil
	})
	return err
}

func (b *HostBackend) removeHostTree(ctx context.Context, targetAbs string) error {
	lfi, err := b.host.Lstat(targetAbs)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if !lfi.IsDir() || lfi.Mode()&fs.ModeSymlink != 0 {
		return b.host.Remove(targetAbs)
	}
	// Fast path on POSIX hosts for large directory trees (such as node_modules):
	// `rm -rf -- <targetAbs>` when `rm` is present, falling back to a post-order
	// Host.ReadDir + Host.Remove walk on Windows or fake test Hosts.
	if !b.windows {
		if env, eErr := b.host.Env(ctx); eErr == nil {
			if rmPath, lErr := b.host.LookPath(env, "rm"); lErr == nil && rmPath != "" {
				proc, cErr := b.host.Command(ctx, tools.ProcessSpec{
					Path:   rmPath,
					Args:   []string{"-rf", "--", targetAbs},
					Dir:    b.ws.Root(),
					Env:    env,
					Stdout: io.Discard,
					Stderr: io.Discard,
				})
				if cErr == nil && proc.Wait() == nil && proc.ExitCode() == 0 {
					return nil
				}
			}
		}
	}
	return b.removeHostDirWalk(ctx, targetAbs)
}

func (b *HostBackend) removeHostDirWalk(ctx context.Context, dirAbs string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	entries, err := b.host.ReadDir(dirAbs)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, de := range entries {
		childAbs := joinHostPath(b.windows, dirAbs, de.Name())
		if de.IsDir() && de.Type()&fs.ModeSymlink == 0 {
			if err := b.removeHostDirWalk(ctx, childAbs); err != nil {
				return err
			}
		} else {
			if err := b.host.Remove(childAbs); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
	}
	return b.host.Remove(dirAbs)
}

const (
	maxHostMeasureDirs    = 256
	maxHostMeasureEntries = 10000
)

func (b *HostBackend) measureHostSizeBounded(ctx context.Context, srcAbs string, lfi fs.FileInfo) int64 {
	if lfi.Mode()&fs.ModeSymlink != 0 {
		return 0
	}
	if !lfi.IsDir() {
		return lfi.Size()
	}
	var total int64
	dirsVisited := 0
	entriesSeen := 0
	queue := []string{srcAbs}

	for len(queue) > 0 && dirsVisited < maxHostMeasureDirs && entriesSeen < maxHostMeasureEntries {
		if ctx.Err() != nil {
			break
		}
		dir := queue[0]
		queue = queue[1:]
		dirsVisited++

		entries, err := b.host.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, de := range entries {
			entriesSeen++
			if entriesSeen > maxHostMeasureEntries {
				break
			}
			if de.Type()&fs.ModeSymlink != 0 {
				continue
			}
			if de.IsDir() {
				if len(queue)+dirsVisited < maxHostMeasureDirs {
					queue = append(queue, joinHostPath(b.windows, dir, de.Name()))
				}
				continue
			}
			if info, iErr := de.Info(); iErr == nil {
				total += info.Size()
			}
		}
	}
	return total
}
