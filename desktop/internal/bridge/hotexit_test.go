package bridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHotExitSaveListDeleteAndPermissions(t *testing.T) {
	home := t.TempDir()
	t.Setenv(sagittariusHomeEnv, home)

	fixedNow := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	svc := New(LaunchFlags{}, "test")
	svc.SetDialForTest(nil, func() time.Time { return fixedNow })

	ctx := t.Context()
	wsKey := "local:/srv/proj"
	rec := HotExitRecord{
		WSKey:         wsKey,
		Root:          "/srv/proj",
		RelPath:       "src/main.go",
		Text:          "package main\n",
		EOL:           "lf",
		BOM:           false,
		BaseHash:      "abc123",
		BaseMtimeNano: 123456789,
	}

	if err := svc.HotExitSave(ctx, rec); err != nil {
		t.Fatalf("HotExitSave: %v", err)
	}

	// Verify exact layout and permissions (0700 dirs, 0600 file).
	wsDir := filepath.Join(home, sagittariusDirName, hotExitDirName, sha256Hex(wsKey))
	dirInfo, err := os.Stat(wsDir)
	if err != nil {
		t.Fatalf("stat wsDir: %v", err)
	}
	if runtime.GOOS != "windows" {
		if perm := dirInfo.Mode().Perm(); perm != uiStateDirPerm {
			t.Fatalf("wsDir perm = %o, want %o", perm, uiStateDirPerm)
		}
	}

	filePath := filepath.Join(wsDir, sha256Hex(rec.RelPath)+hotExitFileExt)
	fileInfo, err := os.Stat(filePath)
	if err != nil {
		t.Fatalf("stat backup file: %v", err)
	}
	if runtime.GOOS != "windows" {
		if perm := fileInfo.Mode().Perm(); perm != uiStateFilePerm {
			t.Fatalf("backup file perm = %o, want %o", perm, uiStateFilePerm)
		}
	}

	got, err := svc.HotExitList(ctx, wsKey)
	if err != nil {
		t.Fatalf("HotExitList: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("len(HotExitList) = %d, want 1", len(got))
	}
	if got[0].V != hotExitRecordVersion || got[0].Text != rec.Text || got[0].RelPath != rec.RelPath || got[0].BaseHash != rec.BaseHash {
		t.Fatalf("loaded record mismatch: %+v", got[0])
	}
	if got[0].SavedAt != fixedNow.Format(time.RFC3339Nano) {
		t.Fatalf("SavedAt = %q, want %q", got[0].SavedAt, fixedNow.Format(time.RFC3339Nano))
	}

	if err := svc.HotExitDelete(ctx, wsKey, rec.RelPath); err != nil {
		t.Fatalf("HotExitDelete: %v", err)
	}
	got, err = svc.HotExitList(ctx, wsKey)
	if err != nil {
		t.Fatalf("HotExitList after delete: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("len(HotExitList) after delete = %d, want 0", len(got))
	}
}

func TestHotExitPathValidation(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		wsKey   string
		relPath string
		wantErr bool
	}{
		{name: "valid nested", wsKey: "local:/srv/proj", relPath: "src/app/main.go", wantErr: false},
		{name: "valid dotfile", wsKey: "local:/srv/proj", relPath: ".gitignore", wantErr: false},
		{name: "empty wsKey", wsKey: "  ", relPath: "a.go", wantErr: true},
		{name: "nul in wsKey", wsKey: "local:\x00/srv/proj", relPath: "a.go", wantErr: true},
		{name: "empty relPath", wsKey: "local:/srv/proj", relPath: "", wantErr: true},
		{name: "absolute unix", wsKey: "local:/srv/proj", relPath: "/etc/passwd", wantErr: true},
		{name: "windows drive", wsKey: "local:/srv/proj", relPath: "C:/Windows/win.ini", wantErr: true},
		{name: "backslash", wsKey: "local:/srv/proj", relPath: `src\main.go`, wantErr: true},
		{name: "nul byte", wsKey: "local:/srv/proj", relPath: "src/a\x00.go", wantErr: true},
		{name: "parent traversal", wsKey: "local:/srv/proj", relPath: "../secret.txt", wantErr: true},
		{name: "nested traversal", wsKey: "local:/srv/proj", relPath: "src/../../secret.txt", wantErr: true},
		{name: "dot segment", wsKey: "local:/srv/proj", relPath: "./src/a.go", wantErr: true},
		{name: "nested dot segment", wsKey: "local:/srv/proj", relPath: "src/./a.go", wantErr: true},
		{name: "double slash", wsKey: "local:/srv/proj", relPath: "src//a.go", wantErr: true},
		{name: "trailing slash", wsKey: "local:/srv/proj", relPath: "src/", wantErr: true},
	}

	baseDir := t.TempDir()
	st := newHotExitStore(func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC) })
	st.baseDirOverride = baseDir

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := st.save(t.Context(), HotExitRecord{
				WSKey:   tc.wsKey,
				Root:    "/srv/proj",
				RelPath: tc.relPath,
				Text:    "hello",
			})
			if tc.wantErr && err == nil {
				t.Fatalf("save(%q, %q) succeeded, want error", tc.wsKey, tc.relPath)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("save(%q, %q) unexpected error: %v", tc.wsKey, tc.relPath, err)
			}
		})
	}
}

func TestHotExitLoadRejectsTamperedRecords(t *testing.T) {
	t.Parallel()

	baseDir := t.TempDir()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	st := newHotExitStore(func() time.Time { return now })
	st.baseDirOverride = baseDir

	wsKey := "local:/srv/proj"
	if err := st.save(t.Context(), HotExitRecord{
		WSKey:   wsKey,
		Root:    "/srv/proj",
		RelPath: "good.go",
		Text:    "ok",
	}); err != nil {
		t.Fatalf("save good record: %v", err)
	}

	wsDir := filepath.Join(baseDir, sha256Hex(wsKey))
	writeRaw := func(name string, rec HotExitRecord) {
		b, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(wsDir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Hash mismatch: filename hash does not match rec.RelPath.
	writeRaw(sha256Hex("other.go")+hotExitFileExt, HotExitRecord{
		V: 1, WSKey: wsKey, Root: "/srv/proj", RelPath: "tampered.go", Text: "bad",
		SavedAt: now.Format(time.RFC3339),
	})
	// 2. WSKey mismatch: record claims another workspace.
	writeRaw(sha256Hex("wrongws.go")+hotExitFileExt, HotExitRecord{
		V: 1, WSKey: "local:/srv/other", Root: "/srv/other", RelPath: "wrongws.go", Text: "bad",
		SavedAt: now.Format(time.RFC3339),
	})
	// 3. Traversal path inside JSON.
	writeRaw(sha256Hex("../escape.go")+hotExitFileExt, HotExitRecord{
		V: 1, WSKey: wsKey, Root: "/srv/proj", RelPath: "../escape.go", Text: "bad",
		SavedAt: now.Format(time.RFC3339),
	})
	// 4. Corrupt JSON.
	if err := os.WriteFile(filepath.Join(wsDir, sha256Hex("corrupt.go")+hotExitFileExt), []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := st.list(t.Context(), wsKey)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 1 || got[0].RelPath != "good.go" {
		t.Fatalf("list returned %+v, want only good.go", got)
	}
}

func TestHotExitBufferCapAndGlobalEviction(t *testing.T) {
	t.Parallel()

	baseDir := t.TempDir()
	curNow := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	st := newHotExitStore(func() time.Time { return curNow })
	st.baseDirOverride = baseDir
	st.maxBufferBytes = 1024
	st.maxTotalBytes = 1200

	ctx := t.Context()

	// Exceeding per-buffer cap returns ErrHotExitTooLarge.
	err := st.save(ctx, HotExitRecord{
		WSKey:   "local:/srv/proj",
		Root:    "/srv/proj",
		RelPath: "huge.txt",
		Text:    strings.Repeat("x", 1025),
	})
	if !errors.Is(err, ErrHotExitTooLarge) {
		t.Fatalf("oversized save err = %v, want ErrHotExitTooLarge", err)
	}

	// Write three ~500-byte records across two workspaces at distinct timestamps.
	// With maxTotalBytes=1200, saving the third must evict the oldest (a.txt)
	// and never evict the newest (c.txt).
	payload := strings.Repeat("A", 420)
	for i, item := range []struct {
		ws  string
		rel string
	}{
		{"local:/srv/ws1", "a.txt"},
		{"local:/srv/ws1", "b.txt"},
		{"local:/srv/ws2", "c.txt"},
	} {
		curNow = curNow.Add(time.Duration(i+1) * time.Minute)
		if err := st.save(ctx, HotExitRecord{
			WSKey:   item.ws,
			Root:    "/srv/ws",
			RelPath: item.rel,
			Text:    payload,
		}); err != nil {
			t.Fatalf("save %s: %v", item.rel, err)
		}
	}

	ws1List, err := st.list(ctx, "local:/srv/ws1")
	if err != nil {
		t.Fatalf("list ws1: %v", err)
	}
	ws2List, err := st.list(ctx, "local:/srv/ws2")
	if err != nil {
		t.Fatalf("list ws2: %v", err)
	}
	if len(ws2List) != 1 || ws2List[0].RelPath != "c.txt" {
		t.Fatalf("ws2List = %+v, want newest record c.txt preserved", ws2List)
	}
	for _, r := range ws1List {
		if r.RelPath == "a.txt" {
			t.Fatalf("oldest record a.txt was not evicted; ws1List=%+v", ws1List)
		}
	}
}

func TestHotExitGlobalEvictionHandlesCorruptAndEmptyJSON(t *testing.T) {
	t.Parallel()

	baseDir := t.TempDir()
	curNow := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	st := newHotExitStore(func() time.Time { return curNow })
	st.baseDirOverride = baseDir
	st.maxBufferBytes = 1024
	st.maxTotalBytes = 700

	wsKey := "local:/srv/ws-corrupt"
	wsDir := filepath.Join(baseDir, sha256Hex(wsKey))
	if err := os.MkdirAll(wsDir, uiStateDirPerm); err != nil {
		t.Fatalf("mkdir wsDir: %v", err)
	}

	// Plant a corrupt JSON file and an empty JSON file with older mtimes.
	corruptPath := filepath.Join(wsDir, sha256Hex("corrupt.txt")+hotExitFileExt)
	if err := os.WriteFile(corruptPath, []byte("{truncated-json"+strings.Repeat("x", 300)), uiStateFilePerm); err != nil {
		t.Fatalf("write corrupt file: %v", err)
	}
	corruptTime := curNow.Add(-10 * time.Minute)
	if err := os.Chtimes(corruptPath, corruptTime, corruptTime); err != nil {
		t.Fatalf("chtimes corrupt file: %v", err)
	}

	emptyPath := filepath.Join(wsDir, sha256Hex("empty.txt")+hotExitFileExt)
	if err := os.WriteFile(emptyPath, nil, uiStateFilePerm); err != nil {
		t.Fatalf("write empty file: %v", err)
	}
	emptyTime := curNow.Add(-5 * time.Minute)
	if err := os.Chtimes(emptyPath, emptyTime, emptyTime); err != nil {
		t.Fatalf("chtimes empty file: %v", err)
	}

	// Saving a valid ~550-byte backup pushes total over maxTotalBytes=700,
	// triggering enforceTotalCap with nil fs.DirEntry on all files.
	ctx := t.Context()
	if err := st.save(ctx, HotExitRecord{
		WSKey:   wsKey,
		Root:    "/srv/ws-corrupt",
		RelPath: "fresh.txt",
		Text:    strings.Repeat("F", 450),
	}); err != nil {
		t.Fatalf("save triggering eviction with corrupt files: %v", err)
	}

	// Corrupt file (oldest mtime) must have been evicted; fresh.txt must remain.
	if _, err := os.Stat(corruptPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected corrupt file to be evicted, stat err=%v", err)
	}
	got, err := st.list(ctx, wsKey)
	if err != nil {
		t.Fatalf("list after eviction: %v", err)
	}
	if len(got) != 1 || got[0].RelPath != "fresh.txt" {
		t.Fatalf("list = %+v, want only fresh.txt preserved", got)
	}
}

func TestHotExitTTLSweepOnFirstUse(t *testing.T) {
	t.Parallel()

	baseDir := t.TempDir()
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	st1 := newHotExitStore(func() time.Time { return t0 })
	st1.baseDirOverride = baseDir
	wsKey := "local:/srv/proj"
	if err := st1.save(t.Context(), HotExitRecord{
		WSKey:   wsKey,
		Root:    "/srv/proj",
		RelPath: "old.go",
		Text:    "stale",
	}); err != nil {
		t.Fatalf("save old: %v", err)
	}

	// Save a fresh record 6 days later.
	t6 := t0.Add(6 * 24 * time.Hour)
	st1.now = func() time.Time { return t6 }
	if err := st1.save(t.Context(), HotExitRecord{
		WSKey:   wsKey,
		Root:    "/srv/proj",
		RelPath: "fresh.go",
		Text:    "fresh",
	}); err != nil {
		t.Fatalf("save fresh: %v", err)
	}

	// Simulate app relaunch 8 days after t0: old.go (>7d) must be swept, fresh.go (2d) kept.
	t8 := t0.Add(8 * 24 * time.Hour)
	st2 := newHotExitStore(func() time.Time { return t8 })
	st2.baseDirOverride = baseDir

	got, err := st2.list(t.Context(), wsKey)
	if err != nil {
		t.Fatalf("list after relaunch: %v", err)
	}
	if len(got) != 1 || got[0].RelPath != "fresh.go" {
		t.Fatalf("after TTL sweep got %+v, want only fresh.go", got)
	}
	oldPath := filepath.Join(baseDir, sha256Hex(wsKey), sha256Hex("old.go")+hotExitFileExt)
	if _, err := os.Stat(oldPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected expired file %s to be deleted, stat err=%v", oldPath, err)
	}
}

func TestHotExitRenameAndDiscardAll(t *testing.T) {
	t.Parallel()

	baseDir := t.TempDir()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	st := newHotExitStore(func() time.Time { return now })
	st.baseDirOverride = baseDir

	ctx := t.Context()
	ws1 := "local:/srv/ws1"
	ws2 := "local:/srv/ws2"

	for _, item := range []struct {
		ws   string
		rel  string
		text string
	}{
		{ws1, "a.go", "file-a"},
		{ws1, "pkg/old/one.go", "one"},
		{ws1, "pkg/old/sub/two.go", "two"},
		{ws1, "pkg/oldish/keep.go", "keep"},
		{ws2, "other.go", "other"},
	} {
		if err := st.save(ctx, HotExitRecord{
			WSKey:   item.ws,
			Root:    "/srv/ws",
			RelPath: item.rel,
			Text:    item.text,
		}); err != nil {
			t.Fatalf("save %s: %v", item.rel, err)
		}
	}

	// Single-file rename.
	if err := st.rename(ctx, ws1, "a.go", "b.go"); err != nil {
		t.Fatalf("rename file: %v", err)
	}
	// Directory prefix rename must update pkg/old/* without touching pkg/oldish/*.
	if err := st.rename(ctx, ws1, "pkg/old", "pkg/new"); err != nil {
		t.Fatalf("rename dir: %v", err)
	}

	got, err := st.list(ctx, ws1)
	if err != nil {
		t.Fatalf("list after rename: %v", err)
	}
	gotByPath := make(map[string]string, len(got))
	for _, r := range got {
		gotByPath[r.RelPath] = r.Text
	}
	wantByPath := map[string]string{
		"b.go":               "file-a",
		"pkg/new/one.go":     "one",
		"pkg/new/sub/two.go": "two",
		"pkg/oldish/keep.go": "keep",
	}
	if len(gotByPath) != len(wantByPath) {
		t.Fatalf("after rename got %v, want %v", gotByPath, wantByPath)
	}
	for k, want := range wantByPath {
		if gotByPath[k] != want {
			t.Fatalf("path %q = %q, want %q", k, gotByPath[k], want)
		}
	}

	// DiscardAll removes only ws1, leaving ws2 untouched.
	if err := st.discardAll(ctx, ws1); err != nil {
		t.Fatalf("discardAll ws1: %v", err)
	}
	ws1After, err := st.list(ctx, ws1)
	if err != nil {
		t.Fatalf("list ws1 after discard: %v", err)
	}
	if len(ws1After) != 0 {
		t.Fatalf("ws1After = %+v, want empty", ws1After)
	}
	ws2After, err := st.list(ctx, ws2)
	if err != nil {
		t.Fatalf("list ws2 after discard: %v", err)
	}
	if len(ws2After) != 1 || ws2After[0].RelPath != "other.go" {
		t.Fatalf("ws2After = %+v, want other.go preserved", ws2After)
	}
}

func TestHotExitConcurrentSavesRaceFree(t *testing.T) {
	t.Parallel()

	baseDir := t.TempDir()
	st := newHotExitStore(time.Now)
	st.baseDirOverride = baseDir

	ctx := t.Context()
	wsKey := "local:/srv/concurrent"

	var wg sync.WaitGroup
	errCh := make(chan error, 64)
	for g := range 8 {
		wg.Go(func() {
			for i := range 8 {
				rel := fmt.Sprintf("file-%d.go", i%4) // intentional overlap + distinct files
				if err := st.save(ctx, HotExitRecord{
					WSKey:   wsKey,
					Root:    "/srv/concurrent",
					RelPath: rel,
					Text:    fmt.Sprintf("g=%d i=%d", g, i),
				}); err != nil {
					errCh <- err
					return
				}
			}
		})
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent save failed: %v", err)
	}

	got, err := st.list(ctx, wsKey)
	if err != nil {
		t.Fatalf("list after concurrent saves: %v", err)
	}
	if len(got) != 4 {
		t.Fatalf("len(got) = %d, want 4", len(got))
	}
}

func TestHotExitUntitledSaveListDeleteAndRenameSkip(t *testing.T) {
	t.Parallel()

	baseDir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	st := newHotExitStore(func() time.Time { return now })
	st.baseDirOverride = baseDir

	ctx := t.Context()
	wsKey := "local:/srv/untitled-proj"

	untitledRec := HotExitRecord{
		WSKey:    wsKey,
		Root:     "/srv/untitled-proj",
		RelPath:  "untitled:buf-1_A",
		Untitled: true,
		Title:    "Untitled-1",
		Text:     "scratchpad notes\n",
		EOL:      "lf",
	}
	if err := st.save(ctx, untitledRec); err != nil {
		t.Fatalf("save untitled: %v", err)
	}
	fileRec := HotExitRecord{
		WSKey:   wsKey,
		Root:    "/srv/untitled-proj",
		RelPath: "dir/file.go",
		Text:    "package dir\n",
		EOL:     "lf",
	}
	if err := st.save(ctx, fileRec); err != nil {
		t.Fatalf("save file: %v", err)
	}

	got, err := st.list(ctx, wsKey)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len(list) = %d, want 2", len(got))
	}
	var foundUntitled *HotExitRecord
	for i := range got {
		if got[i].Untitled {
			foundUntitled = &got[i]
		}
	}
	if foundUntitled == nil {
		t.Fatalf("untitled record missing from list: %+v", got)
	}
	if foundUntitled.RelPath != untitledRec.RelPath || foundUntitled.Title != "Untitled-1" || foundUntitled.Text != untitledRec.Text {
		t.Fatalf("untitled record mismatch: %+v", foundUntitled)
	}

	// Renaming a directory or file must skip untitled records.
	if err := st.rename(ctx, wsKey, "dir", "renamed"); err != nil {
		t.Fatalf("rename dir: %v", err)
	}
	got, err = st.list(ctx, wsKey)
	if err != nil {
		t.Fatalf("list after rename: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len(list) after rename = %d, want 2", len(got))
	}
	byRel := make(map[string]HotExitRecord, len(got))
	for _, r := range got {
		byRel[r.RelPath] = r
	}
	if _, ok := byRel["renamed/file.go"]; !ok {
		t.Fatalf("expected renamed/file.go in %+v", byRel)
	}
	if u, ok := byRel["untitled:buf-1_A"]; !ok || !u.Untitled || u.Title != "Untitled-1" {
		t.Fatalf("untitled record altered by rename: %+v", byRel)
	}

	// Deleting an untitled record by its untitled:<id> key must succeed.
	if err := st.delete(ctx, wsKey, untitledRec.RelPath); err != nil {
		t.Fatalf("delete untitled: %v", err)
	}
	got, err = st.list(ctx, wsKey)
	if err != nil {
		t.Fatalf("list after delete: %v", err)
	}
	if len(got) != 1 || got[0].RelPath != "renamed/file.go" {
		t.Fatalf("list after delete = %+v, want only renamed/file.go", got)
	}
}

func TestHotExitUntitledKeyValidation(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		relPath  string
		untitled bool
		wantErr  bool
	}{
		{name: "valid simple", relPath: "untitled:abc", untitled: true, wantErr: false},
		{name: "valid uuid-like", relPath: "untitled:550e8400-e29b-41d4-a716-446655440000", untitled: true, wantErr: false},
		{name: "valid max 64 chars", relPath: "untitled:" + strings.Repeat("a", 64), untitled: true, wantErr: false},
		{name: "empty suffix", relPath: "untitled:", untitled: true, wantErr: true},
		{name: "too long 65 chars", relPath: "untitled:" + strings.Repeat("a", 65), untitled: true, wantErr: true},
		{name: "missing prefix", relPath: "buf-1", untitled: true, wantErr: true},
		{name: "slash in suffix", relPath: "untitled:a/b", untitled: true, wantErr: true},
		{name: "dotdot in suffix", relPath: "untitled:..", untitled: true, wantErr: true},
		{name: "dot in suffix", relPath: "untitled:a.txt", untitled: true, wantErr: true},
		{name: "space in suffix", relPath: "untitled:a b", untitled: true, wantErr: true},
		{name: "nul in suffix", relPath: "untitled:a\x00b", untitled: true, wantErr: true},
		{name: "reserved prefix rejected when not untitled", relPath: "untitled:abc", untitled: false, wantErr: true},
	}

	baseDir := t.TempDir()
	st := newHotExitStore(func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) })
	st.baseDirOverride = baseDir

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := st.save(t.Context(), HotExitRecord{
				WSKey:    "local:/srv/proj",
				Root:     "/srv/proj",
				RelPath:  tc.relPath,
				Untitled: tc.untitled,
				Title:    "Untitled-1",
				Text:     "hello",
			})
			if tc.wantErr && err == nil {
				t.Fatalf("save(%q, untitled=%v) succeeded, want error", tc.relPath, tc.untitled)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("save(%q, untitled=%v) unexpected error: %v", tc.relPath, tc.untitled, err)
			}
		})
	}
}

func TestHotExitDenseMarkupAndControlCharsRoundTrip(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	st := newHotExitStore(func() time.Time { return now })
	st.baseDirOverride = t.TempDir()

	// Previously, 2.5 MiB of "<>&" expanded 6x via json.Marshal HTML escaping
	// (~15 MiB) and was silently dropped on relaunch by the 2x read cap.
	// With SetEscapeHTML(false) and a 6x read cap, both dense markup and
	// control characters round-trip cleanly.
	markup := strings.Repeat("<a&b>", 512*1024) // 2.5 MiB
	wsKey := "local:/srv/markup"
	if err := st.save(t.Context(), HotExitRecord{
		WSKey:   wsKey,
		Root:    "/srv/markup",
		RelPath: "index.html",
		Text:    markup,
		EOL:     "lf",
	}); err != nil {
		t.Fatalf("save dense markup: %v", err)
	}
	got, err := st.list(t.Context(), wsKey)
	if err != nil {
		t.Fatalf("list dense markup: %v", err)
	}
	if len(got) != 1 || got[0].Text != markup {
		t.Fatalf("dense markup not restored: count=%d len=%d", len(got), func() int {
			if len(got) == 0 {
				return 0
			}
			return len(got[0].Text)
		}())
	}

	// Verify control-char 6x escaping also fits under the read cap.
	ctrl := strings.Repeat("\x01", 2*1024*1024) // 2 MiB -> 12 MiB JSON
	if err := st.save(t.Context(), HotExitRecord{
		WSKey:   wsKey,
		Root:    "/srv/markup",
		RelPath: "ctrl.txt",
		Text:    ctrl,
		EOL:     "lf",
	}); err != nil {
		t.Fatalf("save dense control chars: %v", err)
	}
	got, err = st.list(t.Context(), wsKey)
	if err != nil {
		t.Fatalf("list after control chars: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len(list) = %d, want 2", len(got))
	}
}
