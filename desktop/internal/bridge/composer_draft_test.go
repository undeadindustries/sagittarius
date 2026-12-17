package bridge

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestComposerDraftSaveLoadDeleteAndPermissions(t *testing.T) {
	home := t.TempDir()
	t.Setenv(sagittariusHomeEnv, home)

	fixedNow := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	svc := New(LaunchFlags{}, "test")
	svc.SetDialForTest(nil, func() time.Time { return fixedNow })

	ctx := t.Context()
	key := "sess:session-123"

	// Missing draft returns (nil, nil) rather than an error.
	got, err := svc.ComposerDraftLoad(ctx, key)
	if err != nil {
		t.Fatalf("ComposerDraftLoad(missing): %v", err)
	}
	if got != nil {
		t.Fatalf("ComposerDraftLoad(missing) = %+v, want nil", got)
	}

	wantQueue := []string{"run go test ./...", "summarize failures"}
	rec := ComposerDraftRecord{
		Key:   key,
		Text:  "refactor overlays handler\n",
		Queue: wantQueue,
	}
	if err := svc.ComposerDraftSave(ctx, rec); err != nil {
		t.Fatalf("ComposerDraftSave: %v", err)
	}

	draftDir := filepath.Join(home, sagittariusDirName, composerDraftDirName)
	dirInfo, err := os.Stat(draftDir)
	if err != nil {
		t.Fatalf("stat draftDir: %v", err)
	}
	if runtime.GOOS != "windows" {
		if perm := dirInfo.Mode().Perm(); perm != uiStateDirPerm {
			t.Fatalf("draftDir perm = %o, want %o", perm, uiStateDirPerm)
		}
	}

	filePath := filepath.Join(draftDir, sha256Hex(key)+composerDraftFileExt)
	fileInfo, err := os.Stat(filePath)
	if err != nil {
		t.Fatalf("stat draft file: %v", err)
	}
	if runtime.GOOS != "windows" {
		if perm := fileInfo.Mode().Perm(); perm != uiStateFilePerm {
			t.Fatalf("draft file perm = %o, want %o", perm, uiStateFilePerm)
		}
	}

	got, err = svc.ComposerDraftLoad(ctx, key)
	if err != nil {
		t.Fatalf("ComposerDraftLoad: %v", err)
	}
	if got == nil {
		t.Fatal("ComposerDraftLoad returned nil, want saved record")
	}
	if got.V != composerDraftRecordVersion || got.Key != key || got.Text != rec.Text {
		t.Fatalf("loaded record mismatch: %+v", *got)
	}
	if !reflect.DeepEqual(got.Queue, wantQueue) {
		t.Fatalf("loaded Queue = %v, want %v", got.Queue, wantQueue)
	}
	if got.SavedAt != fixedNow.Format(time.RFC3339Nano) {
		t.Fatalf("SavedAt = %q, want %q", got.SavedAt, fixedNow.Format(time.RFC3339Nano))
	}

	if err := svc.ComposerDraftDelete(ctx, key); err != nil {
		t.Fatalf("ComposerDraftDelete: %v", err)
	}
	got, err = svc.ComposerDraftLoad(ctx, key)
	if err != nil {
		t.Fatalf("ComposerDraftLoad after delete: %v", err)
	}
	if got != nil {
		t.Fatalf("ComposerDraftLoad after delete = %+v, want nil", got)
	}
	// Deleting an already-absent draft is idempotent.
	if err := svc.ComposerDraftDelete(ctx, key); err != nil {
		t.Fatalf("ComposerDraftDelete(idempotent): %v", err)
	}
}

func TestComposerDraftValidationAndLimits(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		rec       ComposerDraftRecord
		maxBytes  int
		wantErr   bool
		wantLarge bool
	}{
		{
			name: "valid workspace key",
			rec:  ComposerDraftRecord{Key: "ws:local:/srv/repo", Text: "hello"},
		},
		{
			name:    "empty key",
			rec:     ComposerDraftRecord{Key: "   ", Text: "hello"},
			wantErr: true,
		},
		{
			name:    "nul byte in key",
			rec:     ComposerDraftRecord{Key: "sess:\x00bad", Text: "hello"},
			wantErr: true,
		},
		{
			name:    "overlong key",
			rec:     ComposerDraftRecord{Key: strings.Repeat("k", maxComposerDraftKeyBytes+1), Text: "hello"},
			wantErr: true,
		},
		{
			name:      "text exceeds 4 MiB cap",
			rec:       ComposerDraftRecord{Key: "sess:big", Text: strings.Repeat("a", 1025)},
			maxBytes:  1024,
			wantErr:   true,
			wantLarge: true,
		},
		{
			name:      "queue plus text exceeds cap",
			rec:       ComposerDraftRecord{Key: "sess:qbig", Text: strings.Repeat("a", 600), Queue: []string{strings.Repeat("b", 500)}},
			maxBytes:  1024,
			wantErr:   true,
			wantLarge: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := newComposerDraftStore(func() time.Time { return time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC) })
			st.baseDirOverride = t.TempDir()
			if tc.maxBytes > 0 {
				st.maxBytes = tc.maxBytes
			}
			err := st.save(t.Context(), tc.rec)
			if tc.wantErr && err == nil {
				t.Fatal("save() = nil, want error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("save() = %v, want nil", err)
			}
			if tc.wantLarge && !errors.Is(err, ErrComposerDraftTooLarge) {
				t.Fatalf("save() err = %v, want errors.Is(ErrComposerDraftTooLarge)", err)
			}
		})
	}
}

func TestComposerDraftTTLExpiryAndSweep(t *testing.T) {
	t.Parallel()

	baseDir := t.TempDir()
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	now := t0

	st1 := newComposerDraftStore(func() time.Time { return now })
	st1.baseDirOverride = baseDir

	ctx := t.Context()
	if err := st1.save(ctx, ComposerDraftRecord{Key: "sess:stale", Text: "old draft"}); err != nil {
		t.Fatalf("save stale: %v", err)
	}
	staleFile := filepath.Join(baseDir, sha256Hex("sess:stale")+composerDraftFileExt)

	now = t0.Add(composerDraftTTL - time.Minute)
	if got, err := st1.load(ctx, "sess:stale"); err != nil || got == nil {
		t.Fatalf("before TTL expiry: got=%+v, err=%v", got, err)
	}

	// Advance past 7-day TTL; load returns nil and cleans up the expired file.
	now = t0.Add(composerDraftTTL + time.Minute)
	got, err := st1.load(ctx, "sess:stale")
	if err != nil {
		t.Fatalf("load expired: %v", err)
	}
	if got != nil {
		t.Fatalf("load expired = %+v, want nil", got)
	}
	if _, sErr := os.Stat(staleFile); !errors.Is(sErr, os.ErrNotExist) {
		t.Fatalf("expired draft file still present: stat err = %v", sErr)
	}

	// Verify startup sweep on a fresh store instance removes abandoned files.
	now = t0
	if err := st1.save(ctx, ComposerDraftRecord{Key: "sess:abandoned", Text: "left behind"}); err != nil {
		t.Fatalf("save abandoned: %v", err)
	}
	abandonedFile := filepath.Join(baseDir, sha256Hex("sess:abandoned")+composerDraftFileExt)

	now = t0.Add(composerDraftTTL + 2*time.Hour)
	st2 := newComposerDraftStore(func() time.Time { return now })
	st2.baseDirOverride = baseDir

	if _, err := st2.load(ctx, "sess:other"); err != nil {
		t.Fatalf("trigger sweep via load: %v", err)
	}
	if _, sErr := os.Stat(abandonedFile); !errors.Is(sErr, os.ErrNotExist) {
		t.Fatalf("swept abandoned file still present: stat err = %v", sErr)
	}
}

func TestComposerDraftLargeHTMLRoundTrip(t *testing.T) {
	home := t.TempDir()
	t.Setenv(sagittariusHomeEnv, home)

	fixedNow := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	svc := New(LaunchFlags{}, "test")
	svc.SetDialForTest(nil, func() time.Time { return fixedNow })

	ctx := t.Context()
	key := "sess:large-html-draft"

	// Build ~2.1 MiB of <tag>&</tag>\n text (within the 4 MiB draft cap).
	const chunk = "<tag>&</tag>\n"
	const targetBytes = 21 * 1024 * 1024 / 10
	repeats := (targetBytes + len(chunk) - 1) / len(chunk)
	largeHTML := strings.Repeat(chunk, repeats)

	if err := svc.ComposerDraftSave(ctx, ComposerDraftRecord{
		Key:  key,
		Text: largeHTML,
	}); err != nil {
		t.Fatalf("ComposerDraftSave(2.1 MiB HTML): %v", err)
	}

	draftPath := filepath.Join(home, sagittariusDirName, composerDraftDirName, sha256Hex(key)+composerDraftFileExt)
	rawOnDisk, err := os.ReadFile(draftPath)
	if err != nil {
		t.Fatalf("read saved draft file: %v", err)
	}
	if strings.Contains(string(rawOnDisk), `\u003c`) {
		t.Fatal("saved composer draft unexpectedly escaped '<' as \\u003c")
	}

	got, err := svc.ComposerDraftLoad(ctx, key)
	if err != nil {
		t.Fatalf("ComposerDraftLoad(2.1 MiB HTML): %v", err)
	}
	if got == nil {
		t.Fatal("ComposerDraftLoad(2.1 MiB HTML) returned nil, want saved record")
	}
	if got.Text != largeHTML {
		t.Fatalf("loaded Text length = %d, want %d", len(got.Text), len(largeHTML))
	}
}

func TestComposerDraftTamperedAndConcurrentAccess(t *testing.T) {
	t.Parallel()

	baseDir := t.TempDir()
	st := newComposerDraftStore(time.Now)
	st.baseDirOverride = baseDir
	ctx := t.Context()

	// Tampered record whose stored key disagrees with filename hash is ignored.
	badKey := "sess:victim"
	badPath := filepath.Join(baseDir, sha256Hex(badKey)+composerDraftFileExt)
	if err := os.WriteFile(badPath, []byte(`{"v":1,"key":"sess:attacker","text":"spoof","savedAt":"2026-12-10T00:00:00Z"}`+"\n"), 0o600); err != nil {
		t.Fatalf("write tampered file: %v", err)
	}
	if got, err := st.load(ctx, badKey); err != nil || got != nil {
		t.Fatalf("load tampered = (%+v, %v), want (nil, nil)", got, err)
	}

	// Concurrent save/load/delete on shared and distinct keys must be race-free.
	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Go(func() {
			key := fmt.Sprintf("sess:worker-%d", worker%2)
			for iter := range 15 {
				_ = st.save(ctx, ComposerDraftRecord{
					Key:   key,
					Text:  fmt.Sprintf("draft-%d-%d", worker, iter),
					Queue: []string{"queued"},
				})
				_, _ = st.load(ctx, key)
				if iter%5 == 4 {
					_ = st.delete(ctx, key)
				}
			}
		})
	}
	wg.Wait()
}
