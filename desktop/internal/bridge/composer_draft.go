package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

const (
	composerDraftDirName       = "composer-drafts"
	composerDraftRecordVersion = 1
	composerDraftFileExt       = ".json"

	// maxComposerDraftBytes caps an individual composer draft payload (text plus
	// queued messages) at 4 MiB, matching protocol.MaxFSWriteBytes.
	maxComposerDraftBytes = protocol.MaxFSWriteBytes
	// maxComposerDraftJSONBytes bounds how many bytes ComposerDraftLoad will read
	// from disk to guard against corrupted or tampered files while accommodating
	// worst-case 6x \u00XX JSON string escaping across a full 4 MiB draft.
	maxComposerDraftJSONBytes = int64(maxComposerDraftBytes)*6 + 64*1024
	// composerDraftTTL expires abandoned chat composer drafts after 7 days.
	composerDraftTTL = 7 * 24 * time.Hour
	// maxComposerDraftKeyBytes bounds draft lookup keys so untrusted callers
	// cannot pass arbitrarily large strings before hashing.
	maxComposerDraftKeyBytes = 1024
	// maxComposerDraftQueueItems bounds queued prompt count per draft.
	maxComposerDraftQueueItems = 128
)

// ErrComposerDraftTooLarge is returned when a composer draft exceeds maxComposerDraftBytes.
var ErrComposerDraftTooLarge = errors.New("composer draft exceeds maximum size")

// ComposerDraftRecord persists unsent chat composer text and queued follow-up
// messages for one workspace or session key across app restarts.
type ComposerDraftRecord struct {
	V       int      `json:"v"`
	Key     string   `json:"key"`
	Text    string   `json:"text"`
	Queue   []string `json:"queue,omitempty"`
	SavedAt string   `json:"savedAt"`
}

// composerDraftStore persists chat composer drafts under
// <desktopStateDir()>/composer-drafts/<sha256(key)>.json.
// Its internal mutex guards only lock-map bookkeeping and the one-time sweep
// flag; it is never held across filesystem I/O.
type composerDraftStore struct {
	baseDirOverride string
	now             func() time.Time
	maxBytes        int
	ttl             time.Duration

	mu        sync.Mutex
	swept     bool
	fileLocks map[string]*fileLockEntry
	sweepMu   sync.Mutex
}

func newComposerDraftStore(now func() time.Time) *composerDraftStore {
	if now == nil {
		now = time.Now
	}
	return &composerDraftStore{
		now:       now,
		maxBytes:  maxComposerDraftBytes,
		ttl:       composerDraftTTL,
		fileLocks: make(map[string]*fileLockEntry),
	}
}

func (st *composerDraftStore) resolveBaseDir() (string, error) {
	if st.baseDirOverride != "" {
		return st.baseDirOverride, nil
	}
	stateDir, err := desktopStateDir()
	if err != nil {
		return "", fmt.Errorf("resolve composer draft state dir: %w", err)
	}
	return filepath.Join(stateDir, composerDraftDirName), nil
}

func (st *composerDraftStore) lockKey(keyHash string) func() {
	st.mu.Lock()
	entry := st.fileLocks[keyHash]
	if entry == nil {
		entry = &fileLockEntry{}
		st.fileLocks[keyHash] = entry
	}
	entry.refs++
	st.mu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		st.mu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(st.fileLocks, keyHash)
		}
		st.mu.Unlock()
	}
}

func (st *composerDraftStore) ensureSwept(baseDir string) {
	st.mu.Lock()
	already := st.swept
	st.mu.Unlock()
	if already {
		return
	}

	st.sweepMu.Lock()
	defer st.sweepMu.Unlock()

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

func (st *composerDraftStore) sweepExpiredLocked(baseDir string) {
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return
	}
	now := st.now()
	for _, de := range entries {
		if de.IsDir() || de.Type()&fs.ModeSymlink != 0 || !strings.HasSuffix(de.Name(), composerDraftFileExt) {
			continue
		}
		stem := strings.TrimSuffix(de.Name(), composerDraftFileExt)
		if !isHexSHA256(stem) {
			continue
		}
		fullPath := filepath.Join(baseDir, de.Name())
		ts := readHotExitTimestamp(fullPath, de)
		if !ts.IsZero() && now.Sub(ts) > st.ttl {
			if remErr := os.Remove(fullPath); remErr != nil && !errors.Is(remErr, os.ErrNotExist) {
				slog.Warn("desktop: remove expired composer draft failed", "path", fullPath, "error", remErr)
			}
		}
	}
}

func validateComposerDraftKey(key string) error {
	if strings.TrimSpace(key) == "" {
		return errors.New("composer draft key is required")
	}
	if len(key) > maxComposerDraftKeyBytes {
		return fmt.Errorf("composer draft key length %d exceeds limit of %d bytes", len(key), maxComposerDraftKeyBytes)
	}
	if strings.ContainsRune(key, '\x00') {
		return errors.New("composer draft key must not contain NUL bytes")
	}
	return nil
}

func composerDraftPayloadBytes(text string, queue []string) int {
	total := len(text)
	for _, item := range queue {
		total += len(item)
	}
	return total
}

func (st *composerDraftStore) save(ctx context.Context, rec ComposerDraftRecord) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("composer draft save cancelled: %w", err)
	}
	if err := validateComposerDraftKey(rec.Key); err != nil {
		return err
	}
	if len(rec.Queue) > maxComposerDraftQueueItems {
		return fmt.Errorf("composer draft queue length %d exceeds limit of %d items", len(rec.Queue), maxComposerDraftQueueItems)
	}
	payloadBytes := composerDraftPayloadBytes(rec.Text, rec.Queue)
	if payloadBytes > st.maxBytes {
		return fmt.Errorf("%w: %d bytes exceeds limit of %d bytes", ErrComposerDraftTooLarge, payloadBytes, st.maxBytes)
	}

	baseDir, err := st.resolveBaseDir()
	if err != nil {
		return err
	}
	st.ensureSwept(baseDir)

	now := st.now().UTC()
	rec.V = composerDraftRecordVersion
	if strings.TrimSpace(rec.SavedAt) == "" {
		rec.SavedAt = now.Format(time.RFC3339Nano)
	}
	if len(rec.Queue) == 0 {
		rec.Queue = nil
	} else {
		qCopy := make([]string, len(rec.Queue))
		copy(qCopy, rec.Queue)
		rec.Queue = qCopy
	}

	keyHash := sha256Hex(rec.Key)
	targetPath := filepath.Join(baseDir, keyHash+composerDraftFileExt)

	unlock := st.lockKey(keyHash)
	defer unlock()

	return writeComposerDraftAtomic(baseDir, targetPath, rec, now)
}

func (st *composerDraftStore) load(ctx context.Context, key string) (*ComposerDraftRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("composer draft load cancelled: %w", err)
	}
	if err := validateComposerDraftKey(key); err != nil {
		return nil, err
	}

	baseDir, err := st.resolveBaseDir()
	if err != nil {
		return nil, err
	}
	st.ensureSwept(baseDir)

	keyHash := sha256Hex(key)
	targetPath := filepath.Join(baseDir, keyHash+composerDraftFileExt)

	unlock := st.lockKey(keyHash)
	defer unlock()

	info, err := os.Lstat(targetPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("stat composer draft: %w", err)
	}
	if info.Mode()&fs.ModeSymlink != 0 || !info.Mode().IsRegular() {
		slog.Warn("desktop: skipping non-regular composer draft file", "path", targetPath)
		return nil, nil
	}
	if info.Size() > maxComposerDraftJSONBytes {
		slog.Warn("desktop: skipping oversized composer draft file", "path", targetPath, "size", info.Size())
		return nil, nil
	}

	raw, err := os.ReadFile(targetPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read composer draft: %w", err)
	}

	var rec ComposerDraftRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		slog.Warn("desktop: decode composer draft failed", "path", targetPath, "error", err)
		return nil, nil
	}
	if rec.Key != key {
		slog.Warn("desktop: skipping composer draft with mismatched key", "path", targetPath)
		return nil, nil
	}
	if len(rec.Queue) > maxComposerDraftQueueItems || composerDraftPayloadBytes(rec.Text, rec.Queue) > st.maxBytes {
		slog.Warn("desktop: skipping composer draft exceeding limits", "path", targetPath)
		return nil, nil
	}
	now := st.now()
	if rec.SavedAt != "" {
		if savedAt, pErr := parseHotExitTime(rec.SavedAt); pErr == nil && now.Sub(savedAt) > st.ttl {
			// Best-effort cleanup of expired draft discovered on read.
			_ = os.Remove(targetPath)
			return nil, nil
		}
	}
	return &rec, nil
}

func (st *composerDraftStore) delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("composer draft delete cancelled: %w", err)
	}
	if err := validateComposerDraftKey(key); err != nil {
		return err
	}

	baseDir, err := st.resolveBaseDir()
	if err != nil {
		return err
	}
	st.ensureSwept(baseDir)

	keyHash := sha256Hex(key)
	targetPath := filepath.Join(baseDir, keyHash+composerDraftFileExt)

	unlock := st.lockKey(keyHash)
	defer unlock()

	if err := os.Remove(targetPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove composer draft: %w", err)
	}
	if err := syncDir(baseDir); err != nil {
		return fmt.Errorf("sync composer draft dir after delete: %w", err)
	}
	return nil
}

func encodeComposerDraftRecord(rec ComposerDraftRecord) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(rec); err != nil {
		return nil, fmt.Errorf("encode composer draft record: %w", err)
	}
	data := buf.Bytes()
	if len(data) > int(maxComposerDraftJSONBytes) {
		return nil, fmt.Errorf("%w: encoded draft %d bytes exceeds limit of %d bytes", ErrComposerDraftTooLarge, len(data), maxComposerDraftJSONBytes)
	}
	return data, nil
}

func writeComposerDraftAtomic(baseDir, targetPath string, rec ComposerDraftRecord, now time.Time) error {
	data, err := encodeComposerDraftRecord(rec)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(baseDir, uiStateDirPerm); err != nil {
		return fmt.Errorf("create composer draft dir: %w", err)
	}
	// Tighten permissions if directory existed with broader mode.
	_ = os.Chmod(baseDir, uiStateDirPerm)

	tmp, err := os.CreateTemp(baseDir, "composer-draft-*.tmp")
	if err != nil {
		return fmt.Errorf("create composer draft temp file: %w", err)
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
		return fmt.Errorf("chmod composer draft temp file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close() // best-effort close before returning write error
		return fmt.Errorf("write composer draft temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close() // best-effort close before returning sync error
		return fmt.Errorf("sync composer draft temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close composer draft temp file: %w", err)
	}
	if err := os.Rename(tmpName, targetPath); err != nil {
		return fmt.Errorf("replace composer draft file: %w", err)
	}
	cleanup = false
	if !now.IsZero() {
		// Best-effort mtime alignment with SavedAt for deterministic TTL sweeps.
		_ = os.Chtimes(targetPath, now, now)
	}
	if err := syncDir(baseDir); err != nil {
		return fmt.Errorf("sync composer draft dir: %w", err)
	}
	return nil
}

func (s *Service) ensureComposerDraftStore() *composerDraftStore {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.composerDrafts == nil {
		s.composerDrafts = newComposerDraftStore(s.currentNow)
	}
	return s.composerDrafts
}

// ComposerDraftSave durably persists unsent composer text and queued prompts for
// rec.Key so drafts survive restarts and session switches.
func (s *Service) ComposerDraftSave(ctx context.Context, rec ComposerDraftRecord) error {
	return s.ensureComposerDraftStore().save(ctx, rec)
}

// ComposerDraftLoad loads a saved composer draft for key, returning (nil, nil)
// when no valid, non-expired draft exists.
func (s *Service) ComposerDraftLoad(ctx context.Context, key string) (*ComposerDraftRecord, error) {
	return s.ensureComposerDraftStore().load(ctx, key)
}

// ComposerDraftDelete removes the persisted composer draft for key.
func (s *Service) ComposerDraftDelete(ctx context.Context, key string) error {
	return s.ensureComposerDraftStore().delete(ctx, key)
}
