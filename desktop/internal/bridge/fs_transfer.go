package bridge

import (
	"archive/zip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

const (
	dropTokenInitialTTL    = 60 * time.Second
	dropTokenPreparedTTL   = 5 * time.Minute
	maxActiveDropTokens    = 32
	MaxDropUploadEntries   = 10000
	LargeDropConfirmBytes  = int64(500) * 1024 * 1024
	maxDownloadZipEntries  = 50000
	uploadProgressInterval = 100 * time.Millisecond
)

var rawUTF8BOM = []byte{0xEF, 0xBB, 0xBF}

type dropTokenEntry struct {
	token           string
	paths           []string
	names           []string
	entryCount      int
	totalBytes      int64
	skippedSymlinks int
	tooManyEntries  bool
	expiresAt       time.Time
}

// FilesDroppedEvent is emitted on EventFilesDropped when the user drops native
// OS files onto a `[data-file-drop-target]` element with `data-fs-path`. Raw
// host paths stay inside Go and are never sent to WebView JavaScript (AD-255).
type FilesDroppedEvent struct {
	Token           string   `json:"token"`
	TargetRel       string   `json:"targetRel"`
	Names           []string `json:"names"`
	EntryCount      int      `json:"entryCount"`
	TotalBytes      int64    `json:"totalBytes"`
	SkippedSymlinks int      `json:"skippedSymlinks,omitempty"`
	TooManyEntries  bool     `json:"tooManyEntries,omitempty"`
}

// UploadProgressEvent is emitted on EventUploadProgress while streaming drops.
type UploadProgressEvent struct {
	JobID       string `json:"jobId"`
	CurrentPath string `json:"currentPath"`
	FilesDone   int    `json:"filesDone"`
	TotalFiles  int    `json:"totalFiles"`
	BytesSent   int64  `json:"bytesSent"`
	TotalBytes  int64  `json:"totalBytes"`
}

// FsPrepareDropParams checks an active drop token against a destination workspace
// directory before prompting for conflicts or starting staged uploads.
type FsPrepareDropParams struct {
	Token     string         `json:"token"`
	Ref       protocol.FSRef `json:"ref"`
	TargetRel string         `json:"targetRel"`
}

// FsPrepareDropResult lists existing destination paths that conflict with the
// dropped top-level items.
type FsPrepareDropResult struct {
	Conflicts       []string `json:"conflicts,omitempty"`
	EntryCount      int      `json:"entryCount"`
	TotalBytes      int64    `json:"totalBytes"`
	SkippedSymlinks int      `json:"skippedSymlinks,omitempty"`
	TooManyEntries  bool     `json:"tooManyEntries,omitempty"`
}

// FsUploadDroppedParams executes a one-time staged upload for Token into Ref.
type FsUploadDroppedParams struct {
	Token         string            `json:"token"`
	JobID         string            `json:"jobId,omitempty"`
	Ref           protocol.FSRef    `json:"ref"`
	TargetRel     string            `json:"targetRel"`
	DefaultPolicy string            `json:"defaultPolicy,omitempty"` // "replace" | "keepBoth" | "skip" | "ask"
	Resolutions   map[string]string `json:"resolutions,omitempty"`   // destRel -> "replace" | "keepBoth" | "skip"
}

// FsUploadReplacedItem records a pre-existing workspace entry moved to project
// trash by a "replace" upload so the entire drop can be undone in one step.
type FsUploadReplacedItem struct {
	Path    string `json:"path"`
	TrashID string `json:"trashId"`
}

// FsUploadDroppedResult summarizes completed top-level uploads and any trashed
// replacements for undo/redo tracking.
type FsUploadDroppedResult struct {
	UploadedTopPaths []string               `json:"uploadedTopPaths"`
	Replaced         []FsUploadReplacedItem `json:"replaced,omitempty"`
	UploadedFiles    int                    `json:"uploadedFiles"`
	UploadedBytes    int64                  `json:"uploadedBytes"`
	Skipped          int                    `json:"skipped,omitempty"`
}

// FsDownloadParams requests downloading one or more workspace-relative paths
// to a destination chosen via the native OS Save dialog.
type FsDownloadParams struct {
	Ref   protocol.FSRef `json:"ref"`
	Paths []string       `json:"paths"`
}

// FsDownloadResult reports whether the user cancelled or completed the save.
type FsDownloadResult struct {
	Cancelled bool   `json:"cancelled,omitempty"`
	SavedName string `json:"savedName,omitempty"`
	Bytes     int64  `json:"bytes,omitempty"`
}

// FsLocalOpenParams identifies a local workspace entry to reveal or open.
type FsLocalOpenParams struct {
	Ref  protocol.FSRef `json:"ref"`
	Path string         `json:"path"`
}

func (s *Service) cancelAllUploads() {
	s.transferMu.Lock()
	cancels := make([]context.CancelFunc, 0, len(s.uploadJobs))
	for id, fn := range s.uploadJobs {
		cancels = append(cancels, fn)
		delete(s.uploadJobs, id)
	}
	clear(s.dropTokens)
	s.transferMu.Unlock()
	for _, fn := range cancels {
		fn()
	}
}

// FsCancelUpload cancels an in-flight FsUploadDropped job by JobID.
func (s *Service) FsCancelUpload(jobID string) {
	id := strings.TrimSpace(jobID)
	if id == "" {
		return
	}
	s.transferMu.Lock()
	fn, ok := s.uploadJobs[id]
	s.transferMu.Unlock()
	if ok && fn != nil {
		fn()
	}
}

// FsDiscardDrop invalidates an unused drop token immediately.
func (s *Service) FsDiscardDrop(token string) {
	s.transferMu.Lock()
	delete(s.dropTokens, strings.TrimSpace(token))
	s.transferMu.Unlock()
}

func (s *Service) handleFilesDropped(rawPaths []string, targetRel string) string {
	return s.handleFilesDroppedForWindow(DefaultWindowName, rawPaths, targetRel)
}

func (s *Service) handleFilesDroppedForWindow(winName string, rawPaths []string, targetRel string) string {
	cleanPaths := make([]string, 0, len(rawPaths))
	seen := make(map[string]bool, len(rawPaths))
	for _, p := range rawPaths {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" || !filepath.IsAbs(trimmed) {
			continue
		}
		cleaned := filepath.Clean(trimmed)
		if seen[cleaned] {
			continue
		}
		seen[cleaned] = true
		cleanPaths = append(cleanPaths, cleaned)
	}
	if len(cleanPaths) == 0 {
		return ""
	}

	stats := inspectDroppedRoots(cleanPaths)
	if len(stats.validRoots) == 0 && stats.skippedSymlinks == 0 {
		return ""
	}

	var rnd [16]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return ""
	}
	token := "dt-" + hex.EncodeToString(rnd[:])
	now := s.now()

	entry := &dropTokenEntry{
		token:           token,
		paths:           stats.validRoots,
		names:           stats.names,
		entryCount:      stats.entryCount,
		totalBytes:      stats.totalBytes,
		skippedSymlinks: stats.skippedSymlinks,
		tooManyEntries:  stats.tooManyEntries,
		expiresAt:       now.Add(dropTokenInitialTTL),
	}

	s.transferMu.Lock()
	s.sweepExpiredDropTokensLocked(now)
	if s.dropTokens == nil {
		s.dropTokens = make(map[string]*dropTokenEntry)
	}
	if len(s.dropTokens) >= maxActiveDropTokens {
		var oldestKey string
		var oldestExp time.Time
		for k, v := range s.dropTokens {
			if oldestKey == "" || v.expiresAt.Before(oldestExp) {
				oldestKey = k
				oldestExp = v.expiresAt
			}
		}
		if oldestKey != "" {
			delete(s.dropTokens, oldestKey)
		}
	}
	s.dropTokens[token] = entry
	s.transferMu.Unlock()

	normTarget := normalizeSlashRel(targetRel)
	s.emitToWindow(winName, EventFilesDropped, FilesDroppedEvent{
		Token:           token,
		TargetRel:       normTarget,
		Names:           stats.names,
		EntryCount:      stats.entryCount,
		TotalBytes:      stats.totalBytes,
		SkippedSymlinks: stats.skippedSymlinks,
		TooManyEntries:  stats.tooManyEntries,
	})
	return token
}

type droppedInspectStats struct {
	validRoots      []string
	names           []string
	entryCount      int
	totalBytes      int64
	skippedSymlinks int
	tooManyEntries  bool
}

func inspectDroppedRoots(paths []string) droppedInspectStats {
	var out droppedInspectStats
	walkDir := func(dir string) {
		var visit func(cur string)
		visit = func(cur string) {
			if out.tooManyEntries {
				return
			}
			entries, err := os.ReadDir(cur)
			if err != nil {
				return
			}
			for _, de := range entries {
				if de.Type()&fs.ModeSymlink != 0 {
					out.skippedSymlinks++
					continue
				}
				out.entryCount++
				if out.entryCount > MaxDropUploadEntries {
					out.tooManyEntries = true
					return
				}
				childAbs := filepath.Join(cur, de.Name())
				if de.IsDir() {
					visit(childAbs)
					continue
				}
				if info, iErr := de.Info(); iErr == nil && info.Mode().IsRegular() {
					out.totalBytes += info.Size()
				}
			}
		}
		visit(dir)
	}

	for _, root := range paths {
		lfi, err := os.Lstat(root)
		if err != nil {
			continue
		}
		if lfi.Mode()&fs.ModeSymlink != 0 {
			out.skippedSymlinks++
			continue
		}
		if !lfi.IsDir() && !lfi.Mode().IsRegular() {
			continue
		}
		out.validRoots = append(out.validRoots, root)
		out.names = append(out.names, filepath.Base(root))
		out.entryCount++
		if out.entryCount > MaxDropUploadEntries {
			out.tooManyEntries = true
			break
		}
		if lfi.IsDir() {
			walkDir(root)
			if out.tooManyEntries {
				break
			}
		} else {
			out.totalBytes += lfi.Size()
		}
	}
	return out
}

func (s *Service) sweepExpiredDropTokensLocked(now time.Time) {
	for k, v := range s.dropTokens {
		if !now.Before(v.expiresAt) {
			delete(s.dropTokens, k)
		}
	}
}

// FsPrepareDrop validates Token within its 60s window, extends its prompt lease
// while conflict dialogs are open, and batch-stats destination paths in one RPC.
func (s *Service) FsPrepareDrop(ctx context.Context, in FsPrepareDropParams) (*FsPrepareDropResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	tok := strings.TrimSpace(in.Token)
	now := s.now()

	s.transferMu.Lock()
	s.sweepExpiredDropTokensLocked(now)
	entry, ok := s.dropTokens[tok]
	if ok {
		entry.expiresAt = now.Add(dropTokenPreparedTTL)
	}
	s.transferMu.Unlock()
	if !ok {
		return nil, errors.New("drop token expired or invalid; please drag the files again")
	}
	if entry.tooManyEntries {
		return &FsPrepareDropResult{
			EntryCount:      entry.entryCount,
			TotalBytes:      entry.totalBytes,
			SkippedSymlinks: entry.skippedSymlinks,
			TooManyEntries:  true,
		}, nil
	}

	targetDir := normalizeSlashRel(in.TargetRel)
	destPaths := make([]string, 0, len(entry.paths))
	for _, p := range entry.paths {
		destPaths = append(destPaths, joinSlashRel(targetDir, filepath.Base(p)))
	}

	var conflicts []string
	for start := 0; start < len(destPaths); start += protocol.MaxFSStatBatchPaths {
		end := min(start+protocol.MaxFSStatBatchPaths, len(destPaths))
		batchRes, bErr := cli.FSStatBatch(ctx, protocol.FSStatBatchParams{
			Ref:   in.Ref,
			Paths: destPaths[start:end],
		})
		if bErr != nil {
			return nil, bErr
		}
		for _, dp := range destPaths[start:end] {
			if _, exists := batchRes.Entries[dp]; exists {
				conflicts = append(conflicts, dp)
			}
		}
	}

	return &FsPrepareDropResult{
		Conflicts:       conflicts,
		EntryCount:      entry.entryCount,
		TotalBytes:      entry.totalBytes,
		SkippedSymlinks: entry.skippedSymlinks,
	}, nil
}

// FsUploadDropped consumes a validated drop token once and streams all dropped
// regular files and folders into Ref via chunked fs/writeBegin|Chunk|Commit RPCs.
func (s *Service) FsUploadDropped(ctx context.Context, in FsUploadDroppedParams) (*FsUploadDroppedResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	tok := strings.TrimSpace(in.Token)
	now := s.now()

	s.transferMu.Lock()
	s.sweepExpiredDropTokensLocked(now)
	entry, ok := s.dropTokens[tok]
	if ok {
		delete(s.dropTokens, tok)
	}
	s.transferMu.Unlock()
	if !ok {
		return nil, errors.New("drop token expired or already used; please drag the files again")
	}
	if entry.tooManyEntries {
		return nil, fmt.Errorf("drop exceeds %d entry limit", MaxDropUploadEntries)
	}
	if len(entry.paths) == 0 {
		return &FsUploadDroppedResult{}, nil
	}

	uploadCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	jobID := strings.TrimSpace(in.JobID)
	if jobID != "" {
		s.transferMu.Lock()
		if s.uploadJobs == nil {
			s.uploadJobs = make(map[string]context.CancelFunc)
		}
		s.uploadJobs[jobID] = cancel
		s.transferMu.Unlock()
		defer func() {
			s.transferMu.Lock()
			delete(s.uploadJobs, jobID)
			s.transferMu.Unlock()
		}()
	}

	targetDir := normalizeSlashRel(in.TargetRel)
	topDests := make([]string, len(entry.paths))
	for i, src := range entry.paths {
		topDests[i] = joinSlashRel(targetDir, filepath.Base(src))
	}

	existing := make(map[string]protocol.FSEntry)
	for start := 0; start < len(topDests); start += protocol.MaxFSStatBatchPaths {
		end := min(start+protocol.MaxFSStatBatchPaths, len(topDests))
		batchRes, bErr := cli.FSStatBatch(uploadCtx, protocol.FSStatBatchParams{
			Ref:   in.Ref,
			Paths: topDests[start:end],
		})
		if bErr != nil {
			return nil, bErr
		}
		for k, v := range batchRes.Entries {
			existing[k] = v
		}
	}

	var siblingTaken map[string]bool
	loadSiblings := func() (map[string]bool, error) {
		if siblingTaken != nil {
			return siblingTaken, nil
		}
		siblingTaken = make(map[string]bool)
		offset := 0
		for {
			listRes, lErr := cli.FSList(uploadCtx, protocol.FSListParams{
				Ref:    in.Ref,
				Path:   targetDir,
				Offset: offset,
				Limit:  protocol.MaxFSListEntries,
			})
			if lErr != nil {
				return nil, lErr
			}
			for _, e := range listRes.Entries {
				siblingTaken[strings.ToLower(e.Name)] = true
			}
			offset += len(listRes.Entries)
			if !listRes.Truncated || len(listRes.Entries) == 0 {
				break
			}
		}
		return siblingTaken, nil
	}

	prog := &uploadProgressTracker{
		svc:        s,
		jobID:      jobID,
		totalBytes: entry.totalBytes,
		totalFiles: countRegularFiles(entry.paths),
	}

	type completedUploadStep struct {
		destRel  string
		trashIDs []string
	}
	var completedSteps []completedUploadStep
	rollbackSteps := func(extraDest string, extraTrashIDs []string) {
		rbCtx, rbCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer rbCancel()
		if extraDest != "" {
			_, _ = cli.FSTrash(rbCtx, protocol.FSTrashParams{
				Ref:       in.Ref,
				Paths:     []string{extraDest},
				Permanent: true,
			})
		}
		if len(extraTrashIDs) > 0 {
			_, _ = cli.FSRestore(rbCtx, protocol.FSRestoreParams{
				Ref:       in.Ref,
				TrashIDs:  extraTrashIDs,
				Overwrite: true,
			})
		}
		for idx := len(completedSteps) - 1; idx >= 0; idx-- {
			step := completedSteps[idx]
			_, _ = cli.FSTrash(rbCtx, protocol.FSTrashParams{
				Ref:       in.Ref,
				Paths:     []string{step.destRel},
				Permanent: true,
			})
			if len(step.trashIDs) > 0 {
				_, _ = cli.FSRestore(rbCtx, protocol.FSRestoreParams{
					Ref:       in.Ref,
					TrashIDs:  step.trashIDs,
					Overwrite: true,
				})
			}
		}
	}

	res := &FsUploadDroppedResult{}
	for i, srcAbs := range entry.paths {
		if err := uploadCtx.Err(); err != nil {
			rollbackSteps("", nil)
			return nil, err
		}
		lfi, lErr := os.Lstat(srcAbs)
		if lErr != nil || lfi.Mode()&fs.ModeSymlink != 0 {
			res.Skipped++
			continue
		}
		destRel := topDests[i]
		var itemReplaced []FsUploadReplacedItem
		var itemTrashIDs []string
		if _, hasConflict := existing[destRel]; hasConflict {
			policy := strings.TrimSpace(in.Resolutions[destRel])
			if policy == "" {
				policy = strings.TrimSpace(in.DefaultPolicy)
			}
			switch policy {
			case "skip":
				res.Skipped++
				continue
			case "keepBoth":
				taken, tErr := loadSiblings()
				if tErr != nil {
					rollbackSteps("", nil)
					return nil, tErr
				}
				newName := pickUniqueCopyName(filepath.Base(srcAbs), lfi.IsDir(), taken)
				taken[strings.ToLower(newName)] = true
				destRel = joinSlashRel(targetDir, newName)
			case "replace":
				tr, tErr := cli.FSTrash(uploadCtx, protocol.FSTrashParams{
					Ref:   in.Ref,
					Paths: []string{destRel},
				})
				if tErr != nil {
					rollbackSteps("", nil)
					return nil, tErr
				}
				for _, it := range tr.Items {
					if it.TrashID != "" {
						itemTrashIDs = append(itemTrashIDs, it.TrashID)
						itemReplaced = append(itemReplaced, FsUploadReplacedItem{
							Path:    it.Path,
							TrashID: it.TrashID,
						})
					}
				}
			default:
				rollbackSteps("", nil)
				return nil, fmt.Errorf("destination %q already exists", destRel)
			}
		}

		if lfi.IsDir() {
			createdRoot, err := s.uploadDirectoryTree(uploadCtx, cli, in.Ref, srcAbs, destRel, prog, res)
			if err != nil {
				extraDest := ""
				if createdRoot {
					extraDest = destRel
				}
				rollbackSteps(extraDest, itemTrashIDs)
				return nil, err
			}
		} else if lfi.Mode().IsRegular() {
			if err := s.uploadSingleFile(uploadCtx, cli, in.Ref, srcAbs, destRel, lfi.Mode().Perm(), prog, res); err != nil {
				// uploadSingleFile writes to a staging temp file and only atomically
				// commits to destRel on success, so destRel was never created by us.
				rollbackSteps("", itemTrashIDs)
				return nil, err
			}
		} else {
			if len(itemTrashIDs) > 0 {
				rollbackSteps("", itemTrashIDs)
			}
			res.Skipped++
			continue
		}
		res.Replaced = append(res.Replaced, itemReplaced...)
		res.UploadedTopPaths = append(res.UploadedTopPaths, destRel)
		completedSteps = append(completedSteps, completedUploadStep{
			destRel:  destRel,
			trashIDs: itemTrashIDs,
		})
	}

	prog.emitForce("")
	return res, nil
}

type uploadProgressTracker struct {
	svc        *Service
	jobID      string
	totalFiles int
	filesDone  int
	totalBytes int64
	bytesSent  int64
	lastEmit   time.Time
}

func (p *uploadProgressTracker) emitMaybe(currentPath string) {
	if p.jobID == "" {
		return
	}
	now := p.svc.now()
	if !p.lastEmit.IsZero() && now.Sub(p.lastEmit) < uploadProgressInterval {
		return
	}
	p.lastEmit = now
	p.emit(currentPath)
}

func (p *uploadProgressTracker) emitForce(currentPath string) {
	if p.jobID == "" {
		return
	}
	p.lastEmit = p.svc.now()
	p.emit(currentPath)
}

func (p *uploadProgressTracker) emit(currentPath string) {
	p.svc.mu.Lock()
	h := p.svc.host
	p.svc.mu.Unlock()
	if h == nil {
		return
	}
	h.EmitEvent(EventUploadProgress, UploadProgressEvent{
		JobID:       p.jobID,
		CurrentPath: currentPath,
		FilesDone:   p.filesDone,
		TotalFiles:  p.totalFiles,
		BytesSent:   p.bytesSent,
		TotalBytes:  p.totalBytes,
	})
}

func (s *Service) uploadDirectoryTree(
	ctx context.Context,
	cli *client.Client,
	ref protocol.FSRef,
	srcDir, destDirRel string,
	prog *uploadProgressTracker,
	res *FsUploadDroppedResult,
) (bool, error) {
	if _, err := cli.FSCreate(ctx, protocol.FSCreateParams{
		Ref:  ref,
		Path: destDirRel,
		Kind: "dir",
	}); err != nil {
		return false, err
	}
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return true, fmt.Errorf("read dropped folder %s: %w", filepath.Base(srcDir), err)
	}
	for _, de := range entries {
		if err := ctx.Err(); err != nil {
			return true, err
		}
		if de.Type()&fs.ModeSymlink != 0 {
			res.Skipped++
			continue
		}
		childSrc := filepath.Join(srcDir, de.Name())
		childDest := joinSlashRel(destDirRel, de.Name())
		if de.IsDir() {
			if _, err := s.uploadDirectoryTree(ctx, cli, ref, childSrc, childDest, prog, res); err != nil {
				return true, err
			}
			continue
		}
		info, iErr := de.Info()
		if iErr != nil || !info.Mode().IsRegular() {
			res.Skipped++
			continue
		}
		if err := s.uploadSingleFile(ctx, cli, ref, childSrc, childDest, info.Mode().Perm(), prog, res); err != nil {
			return true, err
		}
	}
	return true, nil
}

func (s *Service) uploadSingleFile(
	ctx context.Context,
	cli *client.Client,
	ref protocol.FSRef,
	srcFile, destRel string,
	perm fs.FileMode,
	prog *uploadProgressTracker,
	res *FsUploadDroppedResult,
) error {
	f, err := os.Open(srcFile)
	if err != nil {
		return fmt.Errorf("open dropped file %s: %w", filepath.Base(srcFile), err)
	}
	defer func() { _ = f.Close() }()

	beginRes, err := cli.FSWriteBegin(ctx, protocol.FSWriteBeginParams{
		Ref:       ref,
		Path:      destRel,
		Mode:      uint32(perm),
		Overwrite: false,
	})
	if err != nil {
		return err
	}

	abortUpload := func() {
		abortCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = cli.FSWriteAbort(abortCtx, protocol.FSWriteAbortParams{
			Ref:      ref,
			UploadID: beginRes.UploadID,
		})
	}

	buf := make([]byte, protocol.MaxFSWriteChunkBytes)
	var offset int64
	prog.emitMaybe(destRel)
	for {
		if err := ctx.Err(); err != nil {
			abortUpload()
			return err
		}
		n, rErr := f.Read(buf)
		if n > 0 {
			if cErr := cli.FSWriteChunk(ctx, protocol.FSWriteChunkParams{
				Ref:      ref,
				UploadID: beginRes.UploadID,
				Offset:   offset,
				Data:     buf[:n],
			}); cErr != nil {
				abortUpload()
				return cErr
			}
			offset += int64(n)
			prog.bytesSent += int64(n)
			res.UploadedBytes += int64(n)
			prog.emitMaybe(destRel)
		}
		if rErr != nil {
			if errors.Is(rErr, io.EOF) {
				break
			}
			abortUpload()
			return fmt.Errorf("read dropped file %s: %w", filepath.Base(srcFile), rErr)
		}
	}

	if _, cErr := cli.FSWriteCommit(ctx, protocol.FSWriteCommitParams{
		Ref:      ref,
		UploadID: beginRes.UploadID,
	}); cErr != nil {
		abortUpload()
		return cErr
	}
	prog.filesDone++
	res.UploadedFiles++
	prog.emitMaybe(destRel)
	return nil
}

// FsDownload saves one workspace file directly or archives folders / multiple
// entries into a .zip chosen via the native OS Save dialog. Symlinks are stored
// as symlink headers and are never followed (AD-255).
func (s *Service) FsDownload(ctx context.Context, in FsDownloadParams) (*FsDownloadResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	cleanPaths := make([]string, 0, len(in.Paths))
	seen := make(map[string]bool, len(in.Paths))
	for _, raw := range in.Paths {
		rel := normalizeSlashRel(raw)
		if rel == "" || seen[rel] {
			continue
		}
		seen[rel] = true
		cleanPaths = append(cleanPaths, rel)
	}
	if len(cleanPaths) == 0 {
		return nil, errors.New("at least one path is required to download")
	}

	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host == nil {
		return nil, errors.New("desktop host is not initialized")
	}

	topEntries := make([]protocol.FSEntry, 0, len(cleanPaths))
	for _, rel := range cleanPaths {
		st, sErr := cli.FSStat(ctx, protocol.FSStatParams{
			Ref:  in.Ref,
			Path: rel,
		})
		if sErr != nil {
			return nil, sErr
		}
		topEntries = append(topEntries, st.Entry)
	}

	if len(topEntries) == 1 && topEntries[0].Kind == "file" {
		entry := topEntries[0]
		dest, dErr := host.SaveFileDialog("Download File", entry.Name)
		if dErr != nil {
			return nil, dErr
		}
		if dest == "" {
			return &FsDownloadResult{Cancelled: true}, nil
		}
		written, wErr := downloadSingleFileAtomically(ctx, cli, in.Ref, entry.Path, dest)
		if wErr != nil {
			return nil, wErr
		}
		return &FsDownloadResult{
			SavedName: filepath.Base(dest),
			Bytes:     written,
		}, nil
	}

	suggestedZip := "workspace-files.zip"
	if len(topEntries) == 1 {
		suggestedZip = topEntries[0].Name + ".zip"
	} else if rootBase := path.Base(strings.TrimRight(filepath.ToSlash(in.Ref.Root), "/")); rootBase != "" && rootBase != "." && rootBase != "/" {
		suggestedZip = rootBase + "-files.zip"
	}
	dest, dErr := host.SaveFileDialog("Download Archive", suggestedZip)
	if dErr != nil {
		return nil, dErr
	}
	if dest == "" {
		return &FsDownloadResult{Cancelled: true}, nil
	}
	written, zErr := downloadZipAtomically(ctx, cli, in.Ref, topEntries, dest)
	if zErr != nil {
		return nil, zErr
	}
	return &FsDownloadResult{
		SavedName: filepath.Base(dest),
		Bytes:     written,
	}, nil
}

func downloadSingleFileAtomically(ctx context.Context, cli *client.Client, ref protocol.FSRef, relPath, destAbs string) (int64, error) {
	tmpFile, tmpPath, err := openSiblingTempFile(destAbs)
	if err != nil {
		return 0, err
	}
	cleanup := func() {
		if tmpFile != nil {
			_ = tmpFile.Close()
		}
		_ = os.Remove(tmpPath)
	}

	written, err := streamRemoteFileToWriter(ctx, cli, ref, relPath, tmpFile)
	if err != nil {
		cleanup()
		return 0, err
	}
	if err := tmpFile.Sync(); err != nil {
		cleanup()
		return 0, err
	}
	if err := tmpFile.Close(); err != nil {
		tmpFile = nil
		cleanup()
		return 0, err
	}
	tmpFile = nil
	if err := os.Rename(tmpPath, destAbs); err != nil {
		cleanup()
		return 0, err
	}
	return written, nil
}

func downloadZipAtomically(ctx context.Context, cli *client.Client, ref protocol.FSRef, roots []protocol.FSEntry, destAbs string) (int64, error) {
	tmpFile, tmpPath, err := openSiblingTempFile(destAbs)
	if err != nil {
		return 0, err
	}
	cleanup := func() {
		if tmpFile != nil {
			_ = tmpFile.Close()
		}
		_ = os.Remove(tmpPath)
	}

	zw := zip.NewWriter(tmpFile)
	entryCount := 0

	var writeEntry func(entry protocol.FSEntry, archiveRel string) error
	writeEntry = func(entry protocol.FSEntry, archiveRel string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		entryCount++
		if entryCount > maxDownloadZipEntries {
			return fmt.Errorf("archive exceeds %d entry limit", maxDownloadZipEntries)
		}

		switch entry.Kind {
		case "symlink":
			// Never follow symlinks: store only the link target string with
			// ModeSymlink so outside symlinks cannot exfiltrate host files and
			// directory symlink cycles cannot recurse infinitely.
			fh := &zip.FileHeader{
				Name:   archiveRel,
				Method: zip.Store,
			}
			fh.SetMode(os.ModeSymlink | 0o777)
			if entry.MtimeNano > 0 {
				fh.Modified = time.Unix(0, entry.MtimeNano)
			}
			w, cErr := zw.CreateHeader(fh)
			if cErr != nil {
				return cErr
			}
			linkBody := entry.LinkTarget
			if linkBody == "" {
				linkBody = entry.Name
			}
			_, wErr := io.WriteString(w, linkBody)
			return wErr

		case "dir":
			var children []protocol.FSEntry
			offset := 0
			for {
				listRes, lErr := cli.FSList(ctx, protocol.FSListParams{
					Ref:    ref,
					Path:   entry.Path,
					Offset: offset,
					Limit:  protocol.MaxFSListEntries,
				})
				if lErr != nil {
					return lErr
				}
				children = append(children, listRes.Entries...)
				offset += len(listRes.Entries)
				if !listRes.Truncated || len(listRes.Entries) == 0 {
					break
				}
			}
			if len(children) == 0 {
				fh := &zip.FileHeader{
					Name:   strings.TrimSuffix(archiveRel, "/") + "/",
					Method: zip.Store,
				}
				fh.SetMode(os.ModeDir | 0o755)
				if entry.MtimeNano > 0 {
					fh.Modified = time.Unix(0, entry.MtimeNano)
				}
				_, cErr := zw.CreateHeader(fh)
				return cErr
			}
			for _, child := range children {
				if err := writeEntry(child, archiveRel+"/"+child.Name); err != nil {
					return err
				}
			}
			return nil

		case "file":
			perm := fs.FileMode(entry.Mode) & fs.ModePerm
			if perm == 0 {
				perm = 0o644
			}
			fh := &zip.FileHeader{
				Name:   archiveRel,
				Method: zip.Deflate,
			}
			fh.SetMode(perm)
			if entry.MtimeNano > 0 {
				fh.Modified = time.Unix(0, entry.MtimeNano)
			}
			w, cErr := zw.CreateHeader(fh)
			if cErr != nil {
				return cErr
			}
			_, rErr := streamRemoteFileToWriter(ctx, cli, ref, entry.Path, w)
			return rErr

		default:
			return nil
		}
	}

	usedRootNames := make(map[string]bool, len(roots))
	for _, rootEntry := range roots {
		arcName := rootEntry.Name
		if usedRootNames[strings.ToLower(arcName)] {
			arcName = pickUniqueCopyName(arcName, rootEntry.Kind == "dir", usedRootNames)
		}
		usedRootNames[strings.ToLower(arcName)] = true
		if err := writeEntry(rootEntry, arcName); err != nil {
			_ = zw.Close()
			cleanup()
			return 0, err
		}
	}

	if err := zw.Close(); err != nil {
		cleanup()
		return 0, err
	}
	fi, err := tmpFile.Stat()
	if err != nil {
		cleanup()
		return 0, err
	}
	size := fi.Size()
	if err := tmpFile.Sync(); err != nil {
		cleanup()
		return 0, err
	}
	if err := tmpFile.Close(); err != nil {
		tmpFile = nil
		cleanup()
		return 0, err
	}
	tmpFile = nil
	if err := os.Rename(tmpPath, destAbs); err != nil {
		cleanup()
		return 0, err
	}
	return size, nil
}

func streamRemoteFileToWriter(ctx context.Context, cli *client.Client, ref protocol.FSRef, relPath string, dst io.Writer) (int64, error) {
	var offset int64
	for {
		res, err := cli.FSRead(ctx, protocol.FSReadParams{
			Ref:    ref,
			Path:   relPath,
			Offset: offset,
			Length: protocol.MaxFSReadChunkBytes,
			Raw:    true,
		})
		if err != nil {
			return offset, err
		}
		var chunk []byte
		switch {
		case res.Encoding == "raw" || res.Data != nil:
			chunk = res.Data
		case res.Text != "" || res.BOM:
			if offset == 0 && res.BOM {
				chunk = append(chunk, rawUTF8BOM...)
			}
			chunk = append(chunk, res.Text...)
		}
		if len(chunk) > 0 {
			n, wErr := dst.Write(chunk)
			offset += int64(n)
			if wErr != nil {
				return offset, wErr
			}
		}
		if !res.Truncated || len(chunk) == 0 {
			break
		}
	}
	return offset, nil
}

func openSiblingTempFile(destAbs string) (*os.File, string, error) {
	dir := filepath.Dir(destAbs)
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return nil, "", err
	}
	tmpPath := filepath.Join(dir, ".sag-dl-tmp-"+hex.EncodeToString(rnd[:]))
	f, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return nil, "", err
	}
	return f, tmpPath, nil
}

// FsReveal highlights a local workspace entry in Finder / File Explorer after
// resolving its confined absolute path through fs/stat.
func (s *Service) FsReveal(ctx context.Context, in FsLocalOpenParams) error {
	if isRemoteFSRef(in.Ref) {
		return errors.New("reveal in file manager is only available for local workspaces")
	}
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host == nil {
		return errors.New("desktop host is not initialized")
	}
	st, err := cli.FSStat(ctx, protocol.FSStatParams{
		Ref:  in.Ref,
		Path: normalizeSlashRel(in.Path),
	})
	if err != nil {
		return err
	}
	if strings.TrimSpace(st.AbsPath) == "" {
		return errors.New("workspace stat did not return a local path")
	}
	return host.RevealInFileManager(st.AbsPath)
}

// FsOpenDefault opens a local workspace file in the OS default application
// after resolving its confined absolute path through fs/stat.
func (s *Service) FsOpenDefault(ctx context.Context, in FsLocalOpenParams) error {
	if isRemoteFSRef(in.Ref) {
		return errors.New("opening in default app is only available for local workspaces")
	}
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host == nil {
		return errors.New("desktop host is not initialized")
	}
	st, err := cli.FSStat(ctx, protocol.FSStatParams{
		Ref:  in.Ref,
		Path: normalizeSlashRel(in.Path),
	})
	if err != nil {
		return err
	}
	if st.Entry.Kind == "dir" {
		return errors.New("cannot open a directory as a file")
	}
	if st.Entry.Kind == "symlink" && st.Entry.Target != "file" {
		return errors.New("cannot open a symlink that does not target a workspace file")
	}
	if strings.TrimSpace(st.AbsPath) == "" {
		return errors.New("workspace stat did not return a local path")
	}
	realRoot, rErr := filepath.EvalSymlinks(filepath.Clean(in.Ref.Root))
	if rErr != nil {
		return fmt.Errorf("resolve workspace root: %w", rErr)
	}
	realTarget, tErr := filepath.EvalSymlinks(filepath.Clean(st.AbsPath))
	if tErr != nil {
		return fmt.Errorf("resolve file target: %w", tErr)
	}
	relWithinRoot, relErr := filepath.Rel(realRoot, realTarget)
	if relErr != nil || relWithinRoot == "." || relWithinRoot == ".." || strings.HasPrefix(relWithinRoot, ".."+string(filepath.Separator)) || filepath.IsAbs(relWithinRoot) {
		return errors.New("refusing to open target outside the workspace root")
	}
	tfi, sErr := os.Stat(realTarget)
	if sErr != nil {
		return sErr
	}
	if tfi.IsDir() || !tfi.Mode().IsRegular() {
		return errors.New("target is not a regular file")
	}
	return host.OpenInDefaultApp(realTarget)
}

func isRemoteFSRef(ref protocol.FSRef) bool {
	return strings.TrimSpace(ref.HostID) != "" || strings.HasPrefix(strings.TrimSpace(ref.Root), "ssh://")
}

func normalizeSlashRel(raw string) string {
	s := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	s = strings.Trim(s, "/")
	if s == "." {
		return ""
	}
	return s
}

func joinSlashRel(dir, base string) string {
	d := normalizeSlashRel(dir)
	b := normalizeSlashRel(base)
	if d == "" {
		return b
	}
	if b == "" {
		return d
	}
	return d + "/" + b
}

func pickUniqueCopyName(origName string, isDir bool, takenLower map[string]bool) string {
	stem := origName
	ext := ""
	if !isDir {
		if dot := strings.LastIndexByte(origName, '.'); dot > 0 && dot < len(origName)-1 {
			stem = origName[:dot]
			ext = origName[dot:]
		}
	}
	cand1 := stem + " copy" + ext
	if !takenLower[strings.ToLower(cand1)] {
		return cand1
	}
	for n := 2; n < 10000; n++ {
		cand := fmt.Sprintf("%s copy %d%s", stem, n, ext)
		if !takenLower[strings.ToLower(cand)] {
			return cand
		}
	}
	return fmt.Sprintf("%s copy %d%s", stem, time.Now().UnixNano(), ext)
}

func countRegularFiles(roots []string) int {
	total := 0
	var visit func(dir string)
	visit = func(dir string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, de := range entries {
			if de.Type()&fs.ModeSymlink != 0 {
				continue
			}
			if de.IsDir() {
				visit(filepath.Join(dir, de.Name()))
			} else if info, iErr := de.Info(); iErr == nil && info.Mode().IsRegular() {
				total++
			}
		}
	}
	for _, r := range roots {
		lfi, err := os.Lstat(r)
		if err != nil || lfi.Mode()&fs.ModeSymlink != 0 {
			continue
		}
		if lfi.IsDir() {
			visit(r)
		} else if lfi.Mode().IsRegular() {
			total++
		}
	}
	return total
}
