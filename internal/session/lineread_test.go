package session

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLargeLinePreservesKeepAndResume(t *testing.T) {
	t.Parallel()

	t.Run("2MiB_line_then_keep_survives_delete_and_sweep", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		hash := ProjectHash(dir)
		rec := NewRecorderWithConfig(dir, "big-keep", hash, "main", RecorderConfig{Temporary: true})
		// Exceeds the former 1 MiB bufio.Scanner cap (simulates a pasted image).
		rec.RecordUserMessage(strings.Repeat("A", 2*1024*1024))
		if err := rec.SetTemporary(false); err != nil {
			t.Fatalf("SetTemporary(false): %v", err)
		}

		// DeleteTemporaryTree must recognize the trailing $set temporary:false.
		removed, err := DeleteTemporaryTree(dir, []string{"big-keep"})
		if err != nil {
			t.Fatalf("DeleteTemporaryTree: %v", err)
		}
		if removed != 0 {
			t.Fatalf("DeleteTemporaryTree removed = %d, want 0", removed)
		}

		// SweepTemporary must also keep the promoted chat.
		deleted, err := SweepTemporary(dir, func(string) bool { return false })
		if err != nil {
			t.Fatalf("SweepTemporary: %v", err)
		}
		if len(deleted) != 0 {
			t.Fatalf("SweepTemporary deleted = %v, want empty", deleted)
		}

		if _, err := os.Stat(rec.FilePath()); err != nil {
			t.Fatalf("kept session file missing: %v", err)
		}
	})

	t.Run("7MiB_line_resumes_cleanly", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		hash := ProjectHash(dir)
		rec := NewRecorder(dir, "big-resume", hash, "main")
		payload := strings.Repeat("B", 7*1024*1024)
		rec.RecordUserMessage(payload)
		rec.RecordUserMessage("follow-up")

		conv, err := LoadSession(rec.FilePath())
		if err != nil {
			t.Fatalf("LoadSession: %v", err)
		}
		if len(conv.Messages) != 2 {
			t.Fatalf("len(Messages) = %d, want 2", len(conv.Messages))
		}
	})

	t.Run("over_limit_fails_load_but_metadata_scan_keeps_later_set", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		hash := ProjectHash(dir)
		rec := NewRecorderWithConfig(dir, "over-cap", hash, "main", RecorderConfig{Temporary: true})
		rec.RecordUserMessage(strings.Repeat("C", 8*1024))
		if err := rec.SetTemporary(false); err != nil {
			t.Fatalf("SetTemporary(false): %v", err)
		}
		if err := rec.SetSummary("Kept despite huge line"); err != nil {
			t.Fatalf("SetSummary: %v", err)
		}

		const smallCap = 4 * 1024
		if _, err := loadSessionWithLimit(rec.FilePath(), smallCap); !errors.Is(err, errLineTooLong) {
			t.Fatalf("loadSessionWithLimit err = %v, want wrapping errLineTooLong", err)
		}

		sl, err := loadSessionInfoWithLimit(rec.FilePath(), "", smallCap)
		if err != nil {
			t.Fatalf("loadSessionInfoWithLimit: %v", err)
		}
		if sl.info.Temporary {
			t.Fatal("info.Temporary = true, want false after $set past oversized line")
		}
		if sl.info.DisplayName != "Kept despite huge line" {
			t.Fatalf("info.DisplayName = %q, want %q", sl.info.DisplayName, "Kept despite huge line")
		}
	})
}

func TestUnreadableRootProtectsTempChild(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	hash := ProjectHash(dir)

	// Write a corrupted root file (no valid metadata) alongside a temporary child.
	corruptRoot := filepath.Join(dir, SessionFilePrefix+"corrupt-root.jsonl")
	if err := os.WriteFile(corruptRoot, []byte("not-json-metadata\n"), 0o600); err != nil {
		t.Fatalf("write corrupt root: %v", err)
	}

	child := NewRecorderWithConfig(dir, "child-of-corrupt", hash, "subagent", RecorderConfig{
		ParentSessionID: "corrupt-root",
		Temporary:       true,
	})
	child.RecordUserMessage("child work")

	removed, err := DeleteTemporaryTree(dir, []string{"corrupt-root"})
	if err != nil {
		t.Fatalf("DeleteTemporaryTree: %v", err)
	}
	if removed != 0 {
		t.Fatalf("DeleteTemporaryTree removed = %d, want 0 when root is unreadable", removed)
	}

	deleted, err := SweepTemporary(dir, func(string) bool { return false })
	if err != nil {
		t.Fatalf("SweepTemporary: %v", err)
	}
	if len(deleted) != 0 {
		t.Fatalf("SweepTemporary deleted = %v, want empty when root is unreadable", deleted)
	}

	if _, err := os.Stat(child.FilePath()); err != nil {
		t.Fatalf("child file should survive when root is unreadable: %v", err)
	}
}

func TestDisabledRecorderSettersReturnErrorAndKeepState(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	hash := ProjectHash(dir)
	rec := NewRecorderWithConfig(dir, "temp-disabled", hash, "main", RecorderConfig{Temporary: true})
	rec.RecordUserMessage("hello")

	// Simulate ENOSPC / disk failure disabling the recorder after initial write.
	rec.mu.Lock()
	rec.disabled = true
	rec.mu.Unlock()

	tests := []struct {
		name string
		call func() error
	}{
		{name: "SetTemporary(false)", call: func() error { return rec.SetTemporary(false) }},
		{name: "SetTemporary(true)", call: func() error { return rec.SetTemporary(true) }},
		{name: "SetArchived(true)", call: func() error { return rec.SetArchived(true) }},
		{name: "SetSummary", call: func() error { return rec.SetSummary("new title") }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.call(); !errors.Is(err, ErrRecordingDisabled) {
				t.Fatalf("%s err = %v, want ErrRecordingDisabled", tc.name, err)
			}
		})
	}

	if !rec.Temporary() {
		t.Fatal("Temporary() flipped to false despite failed SetTemporary(false)")
	}
	if ids := rec.TempIDs(); len(ids) != 1 || ids[0] != "temp-disabled" {
		t.Fatalf("TempIDs() = %v, want [temp-disabled]", ids)
	}
}
