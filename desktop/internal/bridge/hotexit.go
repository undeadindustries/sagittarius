package bridge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

const (
	hotExitDirName          = "desktop-backups"
	hotExitRecordVersion    = 1
	hotExitFileExt          = ".json"
	hotExitHashHexLen       = sha256.Size * 2
	hotExitUntitledPrefix   = "untitled:"
	maxUntitledKeySuffixLen = 64

	// maxHotExitBufferBytes caps an individual unsaved buffer backup at 4 MiB,
	// matching protocol.MaxFSWriteBytes so restored buffers remain saveable.
	maxHotExitBufferBytes = protocol.MaxFSWriteBytes
	// maxHotExitTotalBytes bounds total backup disk usage across all workspaces.
	maxHotExitTotalBytes = int64(128) << 20 // 128 MiB
	// hotExitTTL expires abandoned unsaved buffer backups after 7 days.
	hotExitTTL = 7 * 24 * time.Hour
	// maxHotExitJSONBytes bounds how many bytes HotExitList will read from a
	// single backup file to guard against corrupted or tampered files on disk
	// while accommodating worst-case 6x \u00XX JSON string escaping across a
	// full 4 MiB buffer.
	maxHotExitJSONBytes = int64(maxHotExitBufferBytes)*6 + 64*1024
)

// ErrHotExitTooLarge is returned when an unsaved buffer exceeds maxHotExitBufferBytes.
var ErrHotExitTooLarge = errors.New("hot exit buffer exceeds maximum size")

// HotExitRecord is one unsaved editor buffer. Base fields let restore detect
// that the file changed on disk while the app was closed.
type HotExitRecord struct {
	V             int    `json:"v"`
	WSKey         string `json:"wsKey"`
	HostID        string `json:"hostId,omitempty"`
	Root          string `json:"root"`
	RelPath       string `json:"relPath"`
	Untitled      bool   `json:"untitled,omitempty"`
	Title         string `json:"title,omitempty"`
	Text          string `json:"text"`
	EOL           string `json:"eol"`
	BOM           bool   `json:"bom"`
	BaseHash      string `json:"baseHash"`
	BaseMtimeNano int64  `json:"baseMtimeNano"`
	SavedAt       string `json:"savedAt"` // RFC 3339
}

type wsLockEntry struct {
	rw   sync.RWMutex
	refs int
}

type fileLockEntry struct {
	mu   sync.Mutex
	refs int
}

// hotExitStore persists unsaved editor buffers under
// <desktopStateDir()>/desktop-backups/<sha256(wsKey)>/<sha256(relPath)>.json.
// The store mutex guards only lock-map bookkeeping and the one-time sweep flag;
// it is never held across filesystem I/O.
type hotExitStore struct {
	baseDirOverride string
	now             func() time.Time
	maxBufferBytes  int
	maxTotalBytes   int64
	ttl             time.Duration

	mu        sync.Mutex
	swept     bool
	wsLocks   map[string]*wsLockEntry
	fileLocks map[string]*fileLockEntry
	evictMu   sync.Mutex
}

func newHotExitStore(now func() time.Time) *hotExitStore {
	if now == nil {
		now = time.Now
	}
	return &hotExitStore{
		now:            now,
		maxBufferBytes: maxHotExitBufferBytes,
		maxTotalBytes:  maxHotExitTotalBytes,
		ttl:            hotExitTTL,
		wsLocks:        make(map[string]*wsLockEntry),
		fileLocks:      make(map[string]*fileLockEntry),
	}
}

func (st *hotExitStore) resolveBaseDir() (string, error) {
	if st.baseDirOverride != "" {
		return st.baseDirOverride, nil
	}
	stateDir, err := desktopStateDir()
	if err != nil {
		return "", fmt.Errorf("resolve hot exit state dir: %w", err)
	}
	return filepath.Join(stateDir, hotExitDirName), nil
}

func (st *hotExitStore) lockWorkspace(wsHash string, exclusive bool) func() {
	st.mu.Lock()
	entry := st.wsLocks[wsHash]
	if entry == nil {
		entry = &wsLockEntry{}
		st.wsLocks[wsHash] = entry
	}
	entry.refs++
	st.mu.Unlock()

	if exclusive {
		entry.rw.Lock()
	} else {
		entry.rw.RLock()
	}

	return func() {
		if exclusive {
			entry.rw.Unlock()
		} else {
			entry.rw.RUnlock()
		}
		st.mu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(st.wsLocks, wsHash)
		}
		st.mu.Unlock()
	}
}

func (st *hotExitStore) lockFile(fileKey string) func() {
	st.mu.Lock()
	entry := st.fileLocks[fileKey]
	if entry == nil {
		entry = &fileLockEntry{}
		st.fileLocks[fileKey] = entry
	}
	entry.refs++
	st.mu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		st.mu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(st.fileLocks, fileKey)
		}
		st.mu.Unlock()
	}
}

func (st *hotExitStore) ensureSwept(baseDir string) {
	st.mu.Lock()
	already := st.swept
	st.mu.Unlock()
	if already {
		return
	}

	st.evictMu.Lock()
	defer st.evictMu.Unlock()

	st.mu.Lock()
	already = st.swept
	st.mu.Unlock()
	if already {
		return
	}

	st.sweepExpiredLocked(baseDir)

	st.mu.Lock()
	st.swept = true
	st.mu.Unlock()
}

func (st *hotExitStore) sweepExpiredLocked(baseDir string) {
	wsDirs, err := os.ReadDir(baseDir)
	if err != nil {
		return
	}
	now := st.now()
	for _, wd := range wsDirs {
		if !wd.IsDir() || wd.Type()&fs.ModeSymlink != 0 {
			continue
		}
		wsDir := filepath.Join(baseDir, wd.Name())
		entries, rErr := os.ReadDir(wsDir)
		if rErr != nil {
			continue
		}
		remaining := 0
		for _, de := range entries {
			if de.IsDir() || de.Type()&fs.ModeSymlink != 0 || !strings.HasSuffix(de.Name(), hotExitFileExt) {
				remaining++
				continue
			}
			fullPath := filepath.Join(wsDir, de.Name())
			ts := readHotExitTimestamp(fullPath, de)
			if !ts.IsZero() && now.Sub(ts) > st.ttl {
				if remErr := os.Remove(fullPath); remErr != nil && !errors.Is(remErr, os.ErrNotExist) {
					slog.Warn("desktop: remove expired hot exit backup failed", "path", fullPath, "error", remErr)
					remaining++
				}
				continue
			}
			remaining++
		}
		if remaining == 0 {
			// Best-effort removal of empty workspace backup directory.
			_ = os.Remove(wsDir)
		}
	}
}

func readHotExitTimestamp(fullPath string, de fs.DirEntry) time.Time {
	if raw, err := os.ReadFile(fullPath); err == nil {
		var hdr struct {
			SavedAt string `json:"savedAt"`
		}
		if json.Unmarshal(raw, &hdr) == nil && hdr.SavedAt != "" {
			if parsed, pErr := parseHotExitTime(hdr.SavedAt); pErr == nil {
				return parsed
			}
		}
	}
	if de != nil {
		if info, err := de.Info(); err == nil {
			return info.ModTime()
		}
	}
	return time.Time{}
}

func parseHotExitTime(raw string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, raw)
}

func (st *hotExitStore) enforceTotalCap(baseDir, keepPath string) {
	st.evictMu.Lock()
	defer st.evictMu.Unlock()

	type backupFile struct {
		path    string
		wsDir   string
		size    int64
		modTime time.Time
		savedAt time.Time
	}

	wsDirs, err := os.ReadDir(baseDir)
	if err != nil {
		return
	}
	var all []backupFile
	var total int64
	for _, wd := range wsDirs {
		if !wd.IsDir() || wd.Type()&fs.ModeSymlink != 0 {
			continue
		}
		wsDir := filepath.Join(baseDir, wd.Name())
		entries, rErr := os.ReadDir(wsDir)
		if rErr != nil {
			continue
		}
		for _, de := range entries {
			if de.IsDir() || de.Type()&fs.ModeSymlink != 0 || !strings.HasSuffix(de.Name(), hotExitFileExt) {
				continue
			}
			info, iErr := de.Info()
			if iErr != nil {
				continue
			}
			fullPath := filepath.Join(wsDir, de.Name())
			all = append(all, backupFile{
				path:    fullPath,
				wsDir:   wsDir,
				size:    info.Size(),
				modTime: info.ModTime(),
			})
			total += info.Size()
		}
	}
	if total <= st.maxTotalBytes {
		return
	}

	// Only parse SavedAt timestamps when actually over the global cap.
	for i := range all {
		all[i].savedAt = readHotExitTimestamp(all[i].path, nil)
		if all[i].savedAt.IsZero() {
			all[i].savedAt = all[i].modTime
		}
	}
	sort.Slice(all, func(i, j int) bool {
		if !all[i].savedAt.Equal(all[j].savedAt) {
			return all[i].savedAt.Before(all[j].savedAt)
		}
		if !all[i].modTime.Equal(all[j].modTime) {
			return all[i].modTime.Before(all[j].modTime)
		}
		return all[i].path < all[j].path
	})

	touchedDirs := make(map[string]struct{})
	for _, item := range all {
		if total <= st.maxTotalBytes {
			break
		}
		if item.path == keepPath {
			continue
		}
		if remErr := os.Remove(item.path); remErr != nil && !errors.Is(remErr, os.ErrNotExist) {
			slog.Warn("desktop: evict hot exit backup failed", "path", item.path, "error", remErr)
			continue
		}
		total -= item.size
		touchedDirs[item.wsDir] = struct{}{}
	}
	for dir := range touchedDirs {
		// Best-effort cleanup if the workspace backup directory is now empty.
		_ = os.Remove(dir)
	}
}

func (st *hotExitStore) save(ctx context.Context, rec HotExitRecord) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("hot exit save cancelled: %w", err)
	}
	if err := validateHotExitWSKey(rec.WSKey); err != nil {
		return err
	}
	if err := validateHotExitRecordPath(rec.RelPath, rec.Untitled); err != nil {
		return err
	}
	if len(rec.Text) > st.maxBufferBytes {
		return fmt.Errorf("%w: %d bytes exceeds limit of %d bytes", ErrHotExitTooLarge, len(rec.Text), st.maxBufferBytes)
	}

	baseDir, err := st.resolveBaseDir()
	if err != nil {
		return err
	}
	st.ensureSwept(baseDir)

	now := st.now().UTC()
	rec.V = hotExitRecordVersion
	if strings.TrimSpace(rec.SavedAt) == "" {
		rec.SavedAt = now.Format(time.RFC3339Nano)
	}

	wsHash := sha256Hex(rec.WSKey)
	fileHash := sha256Hex(rec.RelPath)
	wsDir := filepath.Join(baseDir, wsHash)
	targetPath := filepath.Join(wsDir, fileHash+hotExitFileExt)

	unlockWS := st.lockWorkspace(wsHash, false)
	defer unlockWS()
	unlockFile := st.lockFile(wsHash + "/" + fileHash)
	defer unlockFile()

	if err := writeHotExitFileAtomic(wsDir, targetPath, rec, now); err != nil {
		return err
	}
	st.enforceTotalCap(baseDir, targetPath)
	return nil
}

func (st *hotExitStore) delete(ctx context.Context, wsKey, relPath string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("hot exit delete cancelled: %w", err)
	}
	if err := validateHotExitWSKey(wsKey); err != nil {
		return err
	}
	if err := validateHotExitDeletePath(relPath); err != nil {
		return err
	}

	baseDir, err := st.resolveBaseDir()
	if err != nil {
		return err
	}
	st.ensureSwept(baseDir)

	wsHash := sha256Hex(wsKey)
	fileHash := sha256Hex(relPath)
	wsDir := filepath.Join(baseDir, wsHash)
	targetPath := filepath.Join(wsDir, fileHash+hotExitFileExt)

	unlockWS := st.lockWorkspace(wsHash, false)
	defer unlockWS()
	unlockFile := st.lockFile(wsHash + "/" + fileHash)
	defer unlockFile()

	if err := os.Remove(targetPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove hot exit backup: %w", err)
	}
	if err := syncDir(wsDir); err != nil {
		return fmt.Errorf("sync hot exit dir after delete: %w", err)
	}
	return nil
}

func (st *hotExitStore) list(ctx context.Context, wsKey string) ([]HotExitRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("hot exit list cancelled: %w", err)
	}
	if err := validateHotExitWSKey(wsKey); err != nil {
		return nil, err
	}

	baseDir, err := st.resolveBaseDir()
	if err != nil {
		return nil, err
	}
	st.ensureSwept(baseDir)

	wsHash := sha256Hex(wsKey)
	wsDir := filepath.Join(baseDir, wsHash)

	unlockWS := st.lockWorkspace(wsHash, false)
	defer unlockWS()

	entries, err := os.ReadDir(wsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []HotExitRecord{}, nil
		}
		return nil, fmt.Errorf("read hot exit workspace dir: %w", err)
	}

	now := st.now()
	out := make([]HotExitRecord, 0, len(entries))
	for _, de := range entries {
		if de.IsDir() || de.Type()&fs.ModeSymlink != 0 || !strings.HasSuffix(de.Name(), hotExitFileExt) {
			continue
		}
		stem := strings.TrimSuffix(de.Name(), hotExitFileExt)
		if !isHexSHA256(stem) {
			slog.Warn("desktop: skipping hot exit file with invalid hash name", "name", de.Name())
			continue
		}
		fullPath := filepath.Join(wsDir, de.Name())
		rec, ok := st.loadValidatedRecord(fullPath, wsKey, stem, now)
		if !ok {
			continue
		}
		out = append(out, rec)
	}

	sort.Slice(out, func(i, j int) bool {
		return out[i].RelPath < out[j].RelPath
	})
	return out, nil
}

func (st *hotExitStore) loadValidatedRecord(fullPath, expectedWSKey, expectedFileHash string, now time.Time) (HotExitRecord, bool) {
	info, err := os.Lstat(fullPath)
	if err != nil || info.Mode()&fs.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return HotExitRecord{}, false
	}
	if info.Size() > maxHotExitJSONBytes {
		slog.Warn("desktop: skipping oversized hot exit backup file", "path", fullPath, "size", info.Size())
		return HotExitRecord{}, false
	}
	raw, err := os.ReadFile(fullPath)
	if err != nil {
		slog.Warn("desktop: read hot exit backup failed", "path", fullPath, "error", err)
		return HotExitRecord{}, false
	}
	var rec HotExitRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		slog.Warn("desktop: decode hot exit backup failed", "path", fullPath, "error", err)
		return HotExitRecord{}, false
	}
	if rec.WSKey != expectedWSKey {
		slog.Warn("desktop: skipping hot exit backup with mismatched wsKey", "path", fullPath)
		return HotExitRecord{}, false
	}
	if err := validateHotExitRecordPath(rec.RelPath, rec.Untitled); err != nil {
		slog.Warn("desktop: skipping hot exit backup with invalid relPath", "path", fullPath, "error", err)
		return HotExitRecord{}, false
	}
	if sha256Hex(rec.RelPath) != expectedFileHash {
		slog.Warn("desktop: skipping hot exit backup with hash mismatch", "path", fullPath)
		return HotExitRecord{}, false
	}
	if len(rec.Text) > st.maxBufferBytes {
		slog.Warn("desktop: skipping hot exit backup exceeding max buffer size", "path", fullPath)
		return HotExitRecord{}, false
	}
	if rec.SavedAt != "" {
		if savedAt, pErr := parseHotExitTime(rec.SavedAt); pErr == nil && now.Sub(savedAt) > st.ttl {
			// Best-effort removal of expired backup discovered on read.
			_ = os.Remove(fullPath)
			return HotExitRecord{}, false
		}
	}
	return rec, true
}

func (st *hotExitStore) rename(ctx context.Context, wsKey, fromRel, toRel string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("hot exit rename cancelled: %w", err)
	}
	if err := validateHotExitWSKey(wsKey); err != nil {
		return err
	}
	if err := validateHotExitRelPath(fromRel); err != nil {
		return fmt.Errorf("invalid source path: %w", err)
	}
	if err := validateHotExitRelPath(toRel); err != nil {
		return fmt.Errorf("invalid target path: %w", err)
	}
	if fromRel == toRel {
		return nil
	}

	baseDir, err := st.resolveBaseDir()
	if err != nil {
		return err
	}
	st.ensureSwept(baseDir)

	wsHash := sha256Hex(wsKey)
	wsDir := filepath.Join(baseDir, wsHash)

	unlockWS := st.lockWorkspace(wsHash, true)
	defer unlockWS()

	entries, err := os.ReadDir(wsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read hot exit workspace dir for rename: %w", err)
	}

	now := st.now().UTC()
	prefix := fromRel + "/"
	type renameItem struct {
		oldPath string
		newPath string
		rec     HotExitRecord
	}
	var toRename []renameItem
	for _, de := range entries {
		if de.IsDir() || de.Type()&fs.ModeSymlink != 0 || !strings.HasSuffix(de.Name(), hotExitFileExt) {
			continue
		}
		stem := strings.TrimSuffix(de.Name(), hotExitFileExt)
		if !isHexSHA256(stem) {
			continue
		}
		oldPath := filepath.Join(wsDir, de.Name())
		rec, ok := st.loadValidatedRecord(oldPath, wsKey, stem, now)
		if !ok || rec.Untitled {
			continue
		}
		var newRel string
		switch {
		case rec.RelPath == fromRel:
			newRel = toRel
		case strings.HasPrefix(rec.RelPath, prefix):
			newRel = toRel + "/" + strings.TrimPrefix(rec.RelPath, prefix)
		default:
			continue
		}
		if err := validateHotExitRelPath(newRel); err != nil {
			return fmt.Errorf("invalid renamed path %q: %w", newRel, err)
		}
		rec.RelPath = newRel
		rec.SavedAt = now.Format(time.RFC3339Nano)
		newPath := filepath.Join(wsDir, sha256Hex(newRel)+hotExitFileExt)
		toRename = append(toRename, renameItem{
			oldPath: oldPath,
			newPath: newPath,
			rec:     rec,
		})
	}

	for _, item := range toRename {
		if err := writeHotExitFileAtomic(wsDir, item.newPath, item.rec, now); err != nil {
			return fmt.Errorf("write renamed hot exit backup: %w", err)
		}
		if item.oldPath != item.newPath {
			if err := os.Remove(item.oldPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("remove old hot exit backup: %w", err)
			}
		}
	}
	if len(toRename) > 0 {
		if err := syncDir(wsDir); err != nil {
			return fmt.Errorf("sync hot exit dir after rename: %w", err)
		}
	}
	return nil
}

func (st *hotExitStore) discardAll(ctx context.Context, wsKey string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("hot exit discard cancelled: %w", err)
	}
	if err := validateHotExitWSKey(wsKey); err != nil {
		return err
	}

	baseDir, err := st.resolveBaseDir()
	if err != nil {
		return err
	}
	st.ensureSwept(baseDir)

	wsHash := sha256Hex(wsKey)
	wsDir := filepath.Join(baseDir, wsHash)

	unlockWS := st.lockWorkspace(wsHash, true)
	defer unlockWS()

	if err := os.RemoveAll(wsDir); err != nil {
		return fmt.Errorf("discard hot exit backups: %w", err)
	}
	if err := syncDir(baseDir); err != nil {
		return fmt.Errorf("sync hot exit base dir after discard: %w", err)
	}
	return nil
}

func encodeHotExitRecord(rec HotExitRecord) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(rec); err != nil {
		return nil, fmt.Errorf("encode hot exit record: %w", err)
	}
	data := buf.Bytes()
	if int64(len(data)) > maxHotExitJSONBytes {
		return nil, fmt.Errorf("%w: encoded backup %d bytes exceeds limit of %d bytes", ErrHotExitTooLarge, len(data), maxHotExitJSONBytes)
	}
	return data, nil
}

func writeHotExitFileAtomic(wsDir, targetPath string, rec HotExitRecord, now time.Time) error {
	data, err := encodeHotExitRecord(rec)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(wsDir, uiStateDirPerm); err != nil {
		return fmt.Errorf("create hot exit dir: %w", err)
	}
	// Ensure parent desktop-backups dir also has 0700 permissions when created.
	if parent := filepath.Dir(wsDir); parent != "" {
		// Best-effort permission tightening on parent backup directory.
		_ = os.Chmod(parent, uiStateDirPerm)
	}

	tmp, err := os.CreateTemp(wsDir, "hotexit-*.tmp")
	if err != nil {
		return fmt.Errorf("create hot exit temp file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			// Best-effort removal of orphaned temp file on error path.
			_ = os.Remove(tmpName)
		}
	}()

	if err := tmp.Chmod(uiStateFilePerm); err != nil {
		_ = tmp.Close() // best-effort close before returning chmod error
		return fmt.Errorf("chmod hot exit temp file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close() // best-effort close before returning write error
		return fmt.Errorf("write hot exit temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close() // best-effort close before returning sync error
		return fmt.Errorf("sync hot exit temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close hot exit temp file: %w", err)
	}
	if err := os.Rename(tmpName, targetPath); err != nil {
		return fmt.Errorf("replace hot exit backup file: %w", err)
	}
	cleanup = false
	if !now.IsZero() {
		// Best-effort mtime alignment with SavedAt for deterministic TTL/eviction ordering.
		_ = os.Chtimes(targetPath, now, now)
	}
	if err := syncDir(wsDir); err != nil {
		return fmt.Errorf("sync hot exit dir: %w", err)
	}
	return nil
}

func validateHotExitWSKey(wsKey string) error {
	if strings.TrimSpace(wsKey) == "" {
		return errors.New("hot exit workspace key is required")
	}
	if strings.ContainsRune(wsKey, '\x00') {
		return errors.New("hot exit workspace key must not contain NUL bytes")
	}
	return nil
}

func validateHotExitRecordPath(relPath string, untitled bool) error {
	if untitled {
		return validateHotExitUntitledKey(relPath)
	}
	return validateHotExitRelPath(relPath)
}

func validateHotExitDeletePath(relPath string) error {
	if strings.HasPrefix(relPath, hotExitUntitledPrefix) {
		return validateHotExitUntitledKey(relPath)
	}
	return validateHotExitRelPath(relPath)
}

func validateHotExitUntitledKey(key string) error {
	if !strings.HasPrefix(key, hotExitUntitledPrefix) {
		return fmt.Errorf("hot exit untitled key %q must start with %q", key, hotExitUntitledPrefix)
	}
	suffix := strings.TrimPrefix(key, hotExitUntitledPrefix)
	if len(suffix) == 0 || len(suffix) > maxUntitledKeySuffixLen {
		return fmt.Errorf("hot exit untitled key suffix length %d out of range [1, %d]", len(suffix), maxUntitledKeySuffixLen)
	}
	for i := 0; i < len(suffix); i++ {
		c := suffix[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if !isAlpha && !isDigit && c != '_' && c != '-' {
			return fmt.Errorf("hot exit untitled key %q contains invalid character %q", key, c)
		}
	}
	return nil
}

func validateHotExitRelPath(relPath string) error {
	if relPath == "" {
		return errors.New("hot exit relative path is required")
	}
	if strings.HasPrefix(relPath, hotExitUntitledPrefix) {
		return errors.New("hot exit relative path must not use reserved untitled prefix")
	}
	if strings.ContainsRune(relPath, '\x00') {
		return errors.New("hot exit relative path must not contain NUL bytes")
	}
	if strings.ContainsRune(relPath, '\\') {
		return errors.New("hot exit relative path must use forward slashes")
	}
	if filepath.IsAbs(relPath) || strings.HasPrefix(relPath, "/") {
		return errors.New("hot exit relative path must not be absolute")
	}
	if len(relPath) >= 2 && relPath[1] == ':' && ((relPath[0] >= 'a' && relPath[0] <= 'z') || (relPath[0] >= 'A' && relPath[0] <= 'Z')) {
		return errors.New("hot exit relative path must not include a drive prefix")
	}
	if strings.HasSuffix(relPath, "/") {
		return errors.New("hot exit relative path must not end with a slash")
	}
	for _, seg := range strings.Split(relPath, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("hot exit relative path %q contains invalid segment %q", relPath, seg)
		}
	}
	return nil
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func isHexSHA256(s string) bool {
	if len(s) != hotExitHashHexLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func (s *Service) ensureHotExitStore() *hotExitStore {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hotExit == nil {
		s.hotExit = newHotExitStore(s.currentNow)
	}
	return s.hotExit
}

// HotExitSave durably persists one unsaved editor buffer backup for crash and
// relaunch recovery.
func (s *Service) HotExitSave(ctx context.Context, rec HotExitRecord) error {
	return s.ensureHotExitStore().save(ctx, rec)
}

// HotExitDelete removes a single unsaved editor buffer backup after the file is
// saved or explicitly discarded.
func (s *Service) HotExitDelete(ctx context.Context, wsKey, relPath string) error {
	return s.ensureHotExitStore().delete(ctx, wsKey, relPath)
}

// HotExitList returns all valid, non-expired unsaved buffer backups for wsKey.
func (s *Service) HotExitList(ctx context.Context, wsKey string) ([]HotExitRecord, error) {
	return s.ensureHotExitStore().list(ctx, wsKey)
}

// HotExitRename updates backup records when a file or directory is renamed so
// unsaved buffers follow the renamed path.
func (s *Service) HotExitRename(ctx context.Context, wsKey, fromRel, toRel string) error {
	return s.ensureHotExitStore().rename(ctx, wsKey, fromRel, toRel)
}

// HotExitDiscardAll deletes every unsaved buffer backup stored for wsKey.
func (s *Service) HotExitDiscardAll(ctx context.Context, wsKey string) error {
	return s.ensureHotExitStore().discardAll(ctx, wsKey)
}
