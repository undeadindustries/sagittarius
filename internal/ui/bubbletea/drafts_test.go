package bubbletea

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/undeadindustries/sagittarius/internal/ui"
)

func TestTUIDraftStoreRoundTripAndValidation(t *testing.T) {
	baseTime := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name    string
		saveDir string
		loadDir string
		rec     tuiDraftRecord
	}{
		{
			name:    "text pastes and queue",
			saveDir: "/workspace/alpha",
			loadDir: "/workspace/alpha",
			rec: tuiDraftRecord{
				Text: "fix the bug with [Pasted Text: 10 lines]",
				Pastes: map[string]string{
					"[Pasted Text: 10 lines]": "line1\nline2\nline3\nline4\nline5\nline6\nline7\nline8\nline9\nline10",
				},
				Queue:   []string{"follow-up 1", "follow-up 2"},
				SavedAt: baseTime.Format(time.RFC3339),
			},
		},
		{
			name:    "unclean workdir normalized",
			saveDir: "/workspace/beta/../alpha/",
			loadDir: "/workspace/alpha",
			rec: tuiDraftRecord{
				Text:    "normalized path draft",
				SavedAt: baseTime.Format(time.RFC3339),
			},
		},
		{
			name:    "queue only without text",
			saveDir: "/workspace/gamma",
			loadDir: "/workspace/gamma",
			rec: tuiDraftRecord{
				Queue:   []string{"queued task"},
				SavedAt: baseTime.Format(time.RFC3339),
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), tuiDraftsSubdir)
			if err := saveTUIDraft(dir, tc.saveDir, tc.rec); err != nil {
				t.Fatalf("saveTUIDraft() error = %v", err)
			}

			got, err := loadTUIDraft(dir, tc.loadDir, baseTime.Add(time.Hour))
			if err != nil {
				t.Fatalf("loadTUIDraft() error = %v", err)
			}
			if got == nil {
				t.Fatalf("loadTUIDraft() = nil, want record")
			}
			if got.V != tuiDraftVersion {
				t.Errorf("V = %d, want %d", got.V, tuiDraftVersion)
			}
			if got.WorkDir != filepath.Clean(tc.loadDir) {
				t.Errorf("WorkDir = %q, want %q", got.WorkDir, filepath.Clean(tc.loadDir))
			}
			if got.Text != tc.rec.Text {
				t.Errorf("Text = %q, want %q", got.Text, tc.rec.Text)
			}
			if !maps.Equal(got.Pastes, tc.rec.Pastes) {
				t.Errorf("Pastes = %v, want %v", got.Pastes, tc.rec.Pastes)
			}
			if !slices.Equal(got.Queue, tc.rec.Queue) {
				t.Errorf("Queue = %v, want %v", got.Queue, tc.rec.Queue)
			}
		})
	}
}

func TestTUIDraftPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX mode bits are not enforced on Windows")
	}
	dir := filepath.Join(t.TempDir(), tuiDraftsSubdir)
	workDir := "/workspace/perms"

	if err := saveTUIDraft(dir, workDir, tuiDraftRecord{Text: "secret draft"}); err != nil {
		t.Fatalf("saveTUIDraft() error = %v", err)
	}

	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat dir: %v", err)
	}
	if perm := dirInfo.Mode().Perm(); perm != tuiDraftDirPerm {
		t.Errorf("dir perm = %04o, want %04o", perm, tuiDraftDirPerm)
	}

	filePath := tuiDraftPath(dir, filepath.Clean(workDir))
	fileInfo, err := os.Stat(filePath)
	if err != nil {
		t.Fatalf("stat file: %v", err)
	}
	if perm := fileInfo.Mode().Perm(); perm != tuiDraftFilePerm {
		t.Errorf("file perm = %04o, want %04o", perm, tuiDraftFilePerm)
	}
}

func TestTUIDraftMaxBytesCap(t *testing.T) {
	dir := filepath.Join(t.TempDir(), tuiDraftsSubdir)
	workDir := "/workspace/oversized"

	huge := strings.Repeat("a", tuiDraftMaxBytes+1)
	err := saveTUIDraft(dir, workDir, tuiDraftRecord{Text: huge})
	if err == nil {
		t.Fatalf("saveTUIDraft() succeeded for oversized payload, want error")
	}

	// Oversized file already on disk must also be rejected on load.
	if err := os.MkdirAll(dir, tuiDraftDirPerm); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	target := tuiDraftPath(dir, filepath.Clean(workDir))
	if err := os.WriteFile(target, make([]byte, tuiDraftMaxBytes+10), tuiDraftFilePerm); err != nil {
		t.Fatalf("write oversized file: %v", err)
	}
	if _, err := loadTUIDraft(dir, workDir, time.Now()); err == nil {
		t.Fatalf("loadTUIDraft() succeeded for oversized file, want error")
	}
}

func TestTUIDraftTTLExpiryAndSweep(t *testing.T) {
	dir := filepath.Join(t.TempDir(), tuiDraftsSubdir)
	savedAt := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)

	expiredWorkDir := "/workspace/expired"
	freshWorkDir := "/workspace/fresh"

	if err := saveTUIDraft(dir, expiredWorkDir, tuiDraftRecord{
		Text:    "old draft",
		SavedAt: savedAt.Format(time.RFC3339),
	}); err != nil {
		t.Fatalf("save expired draft: %v", err)
	}
	if err := saveTUIDraft(dir, freshWorkDir, tuiDraftRecord{
		Text:    "fresh draft",
		SavedAt: savedAt.Add(6 * 24 * time.Hour).Format(time.RFC3339),
	}); err != nil {
		t.Fatalf("save fresh draft: %v", err)
	}

	now := savedAt.Add(tuiDraftTTL + time.Minute)
	gotExpired, err := loadTUIDraft(dir, expiredWorkDir, now)
	if err != nil {
		t.Fatalf("loadTUIDraft(expired) error = %v", err)
	}
	if gotExpired != nil {
		t.Fatalf("loadTUIDraft(expired) = %+v, want nil", gotExpired)
	}

	// Expired file should have been swept from disk.
	if _, err := os.Stat(tuiDraftPath(dir, filepath.Clean(expiredWorkDir))); !os.IsNotExist(err) {
		t.Errorf("expired draft file still exists: err=%v", err)
	}

	// Fresh draft must survive the sweep.
	gotFresh, err := loadTUIDraft(dir, freshWorkDir, now)
	if err != nil {
		t.Fatalf("loadTUIDraft(fresh) error = %v", err)
	}
	if gotFresh == nil || gotFresh.Text != "fresh draft" {
		t.Fatalf("loadTUIDraft(fresh) = %+v, want fresh draft", gotFresh)
	}
}

func TestTUIDraftTamperedWorkDirRejected(t *testing.T) {
	dir := filepath.Join(t.TempDir(), tuiDraftsSubdir)
	workDir := "/workspace/expected"
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	if err := os.MkdirAll(dir, tuiDraftDirPerm); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	tampered := tuiDraftRecord{
		V:       tuiDraftVersion,
		WorkDir: "/workspace/other",
		Text:    "injected",
		SavedAt: now.Format(time.RFC3339),
	}
	raw, err := json.Marshal(tampered)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	target := tuiDraftPath(dir, filepath.Clean(workDir))
	if err := os.WriteFile(target, raw, tuiDraftFilePerm); err != nil {
		t.Fatalf("write: %v", err)
	}

	if _, err := loadTUIDraft(dir, workDir, now); err == nil {
		t.Fatalf("loadTUIDraft() accepted tampered WorkDir, want error")
	}
}

func TestTUIDraftDeleteIdempotent(t *testing.T) {
	dir := filepath.Join(t.TempDir(), tuiDraftsSubdir)
	workDir := "/workspace/delete-me"

	// Delete when file/dir does not exist must succeed.
	if err := deleteTUIDraft(dir, workDir); err != nil {
		t.Fatalf("first deleteTUIDraft(missing) error = %v", err)
	}

	if err := saveTUIDraft(dir, workDir, tuiDraftRecord{Text: "temporary"}); err != nil {
		t.Fatalf("saveTUIDraft: %v", err)
	}
	if err := deleteTUIDraft(dir, workDir); err != nil {
		t.Fatalf("deleteTUIDraft(existing) error = %v", err)
	}
	if err := deleteTUIDraft(dir, workDir); err != nil {
		t.Fatalf("second deleteTUIDraft(missing) error = %v", err)
	}

	got, err := loadTUIDraft(dir, workDir, time.Now())
	if err != nil {
		t.Fatalf("loadTUIDraft after delete error = %v", err)
	}
	if got != nil {
		t.Fatalf("loadTUIDraft after delete = %+v, want nil", got)
	}
}

func TestTUIDraftConcurrentSaves(t *testing.T) {
	dir := filepath.Join(t.TempDir(), tuiDraftsSubdir)
	workDir := "/workspace/concurrent"
	const workers = 12

	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			rec := tuiDraftRecord{
				Text: fmt.Sprintf("concurrent draft %d", id),
			}
			if err := saveTUIDraft(dir, workDir, rec); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatalf("concurrent saveTUIDraft error: %v", err)
	}

	got, err := loadTUIDraft(dir, workDir, time.Now())
	if err != nil {
		t.Fatalf("loadTUIDraft after concurrent saves: %v", err)
	}
	if got == nil || !strings.HasPrefix(got.Text, "concurrent draft ") {
		t.Fatalf("unexpected draft after concurrent saves: %+v", got)
	}
}

func TestModelDraftRestoreDebounceAndClearOnSubmit(t *testing.T) {
	draftDir := filepath.Join(t.TempDir(), tuiDraftsSubdir)
	workDir := "/workspace/model-test"
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	m := newModel(ui.Options{
		HotExitEnabled: true,
		WorkDir:        workDir,
		ThemeName:      "greyscale",
	}, quitApp{}, NewTerminal(ui.Options{}))
	m.draftDir = draftDir
	m.draftNow = func() time.Time { return now }

	// 1. Hydrate from a persisted draft.
	m.restoreDraft(&tuiDraftRecord{
		V:       tuiDraftVersion,
		WorkDir: workDir,
		Text:    "draft with [Pasted Text: 6 lines]",
		Pastes:  map[string]string{"[Pasted Text: 6 lines]": "1\n2\n3\n4\n5\n6"},
		Queue:   []string{"queued followup"},
		SavedAt: now.Format(time.RFC3339),
	})
	wantRestored := "queued followup\n\ndraft with [Pasted Text: 6 lines]"
	if m.input.Value() != wantRestored {
		t.Fatalf("input = %q, want %q", m.input.Value(), wantRestored)
	}
	if m.pastes.content["[Pasted Text: 6 lines]"] != "1\n2\n3\n4\n5\n6" {
		t.Fatalf("pastes not restored: %v", m.pastes.content)
	}
	if len(m.queue) != 0 {
		t.Fatalf("restoreDraft must not arm auto-flush m.queue: %v", m.queue)
	}
	if cmd := m.flushQueue(); cmd != nil {
		t.Fatalf("flushQueue after restoreDraft must be nil")
	}
	if m.draftNotice != tuiDraftRestoredNotice {
		t.Fatalf("draftNotice = %q, want %q", m.draftNotice, tuiDraftRestoredNotice)
	}
	if m.draftDirty {
		t.Fatalf("restoreDraft must not mark draft dirty")
	}

	// 2. Typing marks draft dirty and schedules a debounce tick without writing to disk yet.
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'!'}})
	m = next.(*model)
	if !m.draftDirty {
		t.Fatalf("expected draftDirty=true after edit")
	}
	if cmd == nil {
		t.Fatalf("expected debounce tea.Cmd after edit")
	}
	gen1 := m.draftGen

	// Stale tick must be ignored.
	if staleCmd := m.handleDraftTick(draftTickMsg{gen: gen1 - 1}); staleCmd != nil {
		t.Fatalf("expected stale draftTickMsg to be ignored")
	}
	if !m.draftDirty {
		t.Fatalf("draftDirty should remain true after stale tick")
	}

	// Matching tick returns an async save Cmd that writes the draft to disk.
	saveCmd := m.handleDraftTick(draftTickMsg{gen: gen1})
	if saveCmd == nil {
		t.Fatalf("expected save tea.Cmd on matching draftTickMsg")
	}
	msg := saveCmd()
	saved, ok := msg.(draftSavedMsg)
	if !ok || saved.err != nil {
		t.Fatalf("saveCmd() = %#v, want draftSavedMsg with nil err", msg)
	}

	onDisk, err := loadTUIDraft(draftDir, workDir, now)
	if err != nil || onDisk == nil {
		t.Fatalf("loadTUIDraft after debounce save = (%+v, %v)", onDisk, err)
	}
	if !strings.HasSuffix(onDisk.Text, "!") {
		t.Errorf("saved text = %q, want trailing '!'", onDisk.Text)
	}

	// 3. Max-wait (5s) triggers immediate save even during continuous typing.
	m.queue = nil
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	m = next.(*model)
	now = now.Add(tuiDraftMaxWait + time.Millisecond)
	next, maxWaitCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'b'}})
	m = next.(*model)
	if m.draftDirty {
		t.Fatalf("expected max-wait to dispatch save immediately and clear draftDirty")
	}
	if maxWaitCmd == nil {
		t.Fatalf("expected immediate save cmd at max-wait")
	}

	// 4. Submitting clears input/notice and schedules deleteTUIDraft.
	next, submitCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(*model)
	if m.input.Value() != "" {
		t.Fatalf("input after submit = %q, want empty", m.input.Value())
	}
	if m.draftNotice != "" {
		t.Fatalf("draftNotice after submit = %q, want empty", m.draftNotice)
	}
	if submitCmd == nil {
		t.Fatalf("expected tea.Cmd batch on submit")
	}
	// Execute the returned batch to run deleteDraftCmd.
	runBatchCmds(submitCmd)

	afterSubmit, err := loadTUIDraft(draftDir, workDir, now)
	if err != nil {
		t.Fatalf("loadTUIDraft after submit: %v", err)
	}
	if afterSubmit != nil {
		t.Fatalf("draft still on disk after submit: %+v", afterSubmit)
	}
}

func TestModelHeadlessNeverEnablesHotExit(t *testing.T) {
	m := newModel(ui.Options{
		HotExitEnabled: true,
		Headless:       true,
		WorkDir:        "/workspace/headless",
	}, quitApp{}, NewTerminal(ui.Options{}))
	if m.hotExitEnabled {
		t.Fatalf("hotExitEnabled = true in headless mode, want false")
	}
}

func TestModelFlushDraftSync(t *testing.T) {
	draftDir := filepath.Join(t.TempDir(), tuiDraftsSubdir)
	workDir := "/workspace/flush-sync"

	m := newModel(ui.Options{
		HotExitEnabled: true,
		WorkDir:        workDir,
		ThemeName:      "greyscale",
	}, quitApp{}, NewTerminal(ui.Options{}))
	m.draftDir = draftDir
	m.input.SetValue("unsaved final draft")
	m.flushDraftSync()

	got, err := loadTUIDraft(draftDir, workDir, time.Now())
	if err != nil || got == nil || got.Text != "unsaved final draft" {
		t.Fatalf("loadTUIDraft after flushDraftSync(non-empty) = (%+v, %v)", got, err)
	}

	m.input.SetValue("")
	m.queue = nil
	m.flushDraftSync()

	got, err = loadTUIDraft(draftDir, workDir, time.Now())
	if err != nil || got != nil {
		t.Fatalf("loadTUIDraft after flushDraftSync(empty) = (%+v, %v), want (nil, nil)", got, err)
	}
}

func TestModelDraftStaleSaveCannotOverwriteNewerDelete(t *testing.T) {
	draftDir := filepath.Join(t.TempDir(), tuiDraftsSubdir)
	workDir := "/workspace/stale-race"
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	m := newModel(ui.Options{
		HotExitEnabled: true,
		WorkDir:        workDir,
		ThemeName:      "greyscale",
	}, quitApp{}, NewTerminal(ui.Options{}))
	m.draftDir = draftDir
	m.draftNow = func() time.Time { return now }

	// Step 1: Type text -> gen=1, capture async saveCmd without executing it yet.
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("hello")})
	m = next.(*model)
	gen1 := m.draftGen
	if gen1 != 1 {
		t.Fatalf("gen1 = %d, want 1", gen1)
	}
	staleSaveCmd := m.handleDraftTick(draftTickMsg{gen: gen1})
	if staleSaveCmd == nil {
		t.Fatalf("expected saveDraftCmd for gen=1")
	}

	// Step 2: Submit clears input -> advances gen=2 and schedules deleteDraftCmd.
	next, submitCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(*model)
	gen2 := m.draftGen
	if gen2 != 2 {
		t.Fatalf("gen2 = %d, want 2", gen2)
	}

	// Run delete (gen=2) first, then run stale save (gen=1) after it AND
	// concurrently under -race to verify gen=1 is dropped and cannot resurrect
	// the deleted draft.
	runBatchCmds(submitCmd)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = staleSaveCmd()
	}()
	go func() {
		defer wg.Done()
		m.flushDraftSync()
	}()
	wg.Wait()

	// Execute staleSaveCmd one more time synchronously after flushDraftSync.
	_ = staleSaveCmd()

	got, err := loadTUIDraft(draftDir, workDir, now)
	if err != nil {
		t.Fatalf("loadTUIDraft after stale save race: %v", err)
	}
	if got != nil {
		t.Fatalf("stale saveDraftCmd(gen=1) resurrected draft after delete(gen=2): %+v", got)
	}
}

func TestTUIDraftWorkspaceKeySeparatesLocalAndRemote(t *testing.T) {
	draftDir := filepath.Join(t.TempDir(), tuiDraftsSubdir)
	sharedPath := "/srv/app"
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	remoteModel := newModel(ui.Options{
		HotExitEnabled: true,
		WorkDir:        sharedPath,
		HostID:         "hostA",
		ThemeName:      "greyscale",
	}, quitApp{}, NewTerminal(ui.Options{}))
	remoteModel.draftDir = draftDir
	remoteModel.draftNow = func() time.Time { return now }
	remoteModel.input.SetValue("remote prompt for hostA")
	remoteModel.flushDraftSync()

	localModel := newModel(ui.Options{
		HotExitEnabled: true,
		WorkDir:        sharedPath,
		ThemeName:      "greyscale",
	}, quitApp{}, NewTerminal(ui.Options{}))
	localModel.draftDir = draftDir
	localModel.draftNow = func() time.Time { return now }

	localRec, err := loadTUIDraft(draftDir, localModel.draftWorkspaceKey(), now)
	if err != nil {
		t.Fatalf("loadTUIDraft local: %v", err)
	}
	if localRec != nil {
		t.Fatalf("local workspace unexpectedly loaded remote draft: %+v", localRec)
	}

	remoteRec, err := loadTUIDraft(draftDir, remoteModel.draftWorkspaceKey(), now)
	if err != nil || remoteRec == nil {
		t.Fatalf("loadTUIDraft remote = (%+v, %v), want remote draft", remoteRec, err)
	}
	if remoteRec.Text != "remote prompt for hostA" {
		t.Fatalf("remoteRec.Text = %q, want %q", remoteRec.Text, "remote prompt for hostA")
	}
}

// runBatchCmds executes a tea.Cmd, recursively unwrapping tea.BatchMsg so tests
// can exercise batched async commands deterministically.
func runBatchCmds(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, sub := range batch {
			runBatchCmds(sub)
		}
	}
}
