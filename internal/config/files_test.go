package config

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestFilesSettingsReadWriteAndMerge(t *testing.T) {
	t.Parallel()

	var empty Settings
	if got := empty.EffectiveFilesUndoSteps(); got != DefaultFilesUndoSteps {
		t.Fatalf("default undoSteps = %d, want %d", got, DefaultFilesUndoSteps)
	}
	if got := empty.EffectiveFilesTrashRetentionDays(); got != DefaultFilesTrashRetentionDays {
		t.Fatalf("default trashRetentionDays = %d, want %d", got, DefaultFilesTrashRetentionDays)
	}
	if got := empty.EffectiveFilesTrashMaxMB(); got != DefaultFilesTrashMaxMB {
		t.Fatalf("default trashMaxMB = %d, want %d", got, DefaultFilesTrashMaxMB)
	}
	if got := empty.EffectiveFilesExclude(); !slices.Equal(got, DefaultFilesExclude) {
		t.Fatalf("default exclude = %v, want %v", got, DefaultFilesExclude)
	}

	global := &Settings{}
	if err := global.SetFilesUndoSteps(120); err != nil {
		t.Fatal(err)
	}
	if err := global.SetFilesTrashRetentionDays(14); err != nil {
		t.Fatal(err)
	}

	project := &Settings{}
	if err := project.SetFilesExclude([]string{".git", "dist/**"}); err != nil {
		t.Fatal(err)
	}

	merged := mergeSettings(global, project)
	if got := merged.EffectiveFilesUndoSteps(); got != 120 {
		t.Fatalf("merged undoSteps = %d, want 120 (preserved across shallow files merge)", got)
	}
	if got := merged.EffectiveFilesTrashRetentionDays(); got != 14 {
		t.Fatalf("merged retentionDays = %d, want 14", got)
	}
	if got := merged.EffectiveFilesExclude(); !slices.Equal(got, []string{".git", "dist/**"}) {
		t.Fatalf("merged exclude = %v, want [.git dist/**]", got)
	}

	// Out-of-range raw JSON values clamp safely on read.
	untrusted := &Settings{
		Raw: map[string]json.RawMessage{
			"files": json.RawMessage(`{"undoSteps":99999,"trashRetentionDays":0,"trashMaxMB":1}`),
		},
	}
	if got := untrusted.EffectiveFilesUndoSteps(); got != MaxFilesUndoSteps {
		t.Fatalf("clamped undoSteps = %d, want %d", got, MaxFilesUndoSteps)
	}
	if got := untrusted.EffectiveFilesTrashRetentionDays(); got != MinFilesTrashRetentionDays {
		t.Fatalf("clamped retentionDays = %d, want %d", got, MinFilesTrashRetentionDays)
	}
	if got := untrusted.EffectiveFilesTrashMaxMB(); got != MinFilesTrashMaxMB {
		t.Fatalf("clamped trashMaxMB = %d, want %d", got, MinFilesTrashMaxMB)
	}

	// Clearing removes the section when empty.
	if err := project.ClearFilesField("exclude"); err != nil {
		t.Fatal(err)
	}
	if _, exists := project.Raw["files"]; exists {
		t.Fatal("expected empty files section to be removed")
	}
}

func TestFilesHotExitAndAutoSaveSettings(t *testing.T) {
	t.Parallel()

	t.Run("defaults on empty settings", func(t *testing.T) {
		t.Parallel()
		var empty Settings
		if got := empty.EffectiveFilesHotExit(); got != DefaultFilesHotExit {
			t.Fatalf("default hotExit = %q, want %q", got, DefaultFilesHotExit)
		}
		if got := empty.EffectiveFilesAutoSave(); got != DefaultFilesAutoSave {
			t.Fatalf("default autoSave = %q, want %q", got, DefaultFilesAutoSave)
		}
		if got := empty.EffectiveFilesAutoSaveDelay(); got != DefaultFilesAutoSaveDelay {
			t.Fatalf("default autoSaveDelay = %d, want %d", got, DefaultFilesAutoSaveDelay)
		}
	})

	t.Run("parse hotExit", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			raw     string
			want    string
			wantErr bool
		}{
			{raw: "off", want: FilesHotExitOff},
			{raw: "onExit", want: FilesHotExitOnExit},
			{raw: "  ONEXIT  ", want: FilesHotExitOnExit},
			{raw: " OFF ", want: FilesHotExitOff},
			{raw: "", wantErr: true},
			{raw: "onExitAndWindowClose", wantErr: true},
		}
		for _, tc := range cases {
			got, err := ParseFilesHotExit(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Errorf("ParseFilesHotExit(%q) = %q, want error", tc.raw, got)
				}
				continue
			}
			if err != nil {
				t.Errorf("ParseFilesHotExit(%q) unexpected error: %v", tc.raw, err)
			}
			if got != tc.want {
				t.Errorf("ParseFilesHotExit(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		}
	})

	t.Run("parse autoSave", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			raw     string
			want    string
			wantErr bool
		}{
			{raw: "off", want: FilesAutoSaveOff},
			{raw: "afterDelay", want: FilesAutoSaveAfterDelay},
			{raw: "onFocusChange", want: FilesAutoSaveOnFocusChange},
			{raw: "onWindowChange", want: FilesAutoSaveOnWindowChange},
			{raw: "  AFTERDELAY ", want: FilesAutoSaveAfterDelay},
			{raw: "", wantErr: true},
			{raw: "always", wantErr: true},
		}
		for _, tc := range cases {
			got, err := ParseFilesAutoSave(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Errorf("ParseFilesAutoSave(%q) = %q, want error", tc.raw, got)
				}
				continue
			}
			if err != nil {
				t.Errorf("ParseFilesAutoSave(%q) unexpected error: %v", tc.raw, err)
			}
			if got != tc.want {
				t.Errorf("ParseFilesAutoSave(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		}
	})

	t.Run("parse autoSaveDelay", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			raw     string
			want    int
			wantErr bool
		}{
			{raw: "1000", want: 1000},
			{raw: " 2500 ", want: 2500},
			{raw: "60000", want: 60000},
			{raw: "999", wantErr: true},
			{raw: "60001", wantErr: true},
			{raw: "abc", wantErr: true},
			{raw: "", wantErr: true},
		}
		for _, tc := range cases {
			got, err := ParseFilesAutoSaveDelay(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Errorf("ParseFilesAutoSaveDelay(%q) = %d, want error", tc.raw, got)
				}
				continue
			}
			if err != nil {
				t.Errorf("ParseFilesAutoSaveDelay(%q) unexpected error: %v", tc.raw, err)
			}
			if got != tc.want {
				t.Errorf("ParseFilesAutoSaveDelay(%q) = %d, want %d", tc.raw, got, tc.want)
			}
		}
	})

	t.Run("set, clear, and untrusted JSON fallback", func(t *testing.T) {
		t.Parallel()
		s := &Settings{}
		if err := s.SetFilesHotExit("off"); err != nil {
			t.Fatal(err)
		}
		if err := s.SetFilesAutoSave("afterDelay"); err != nil {
			t.Fatal(err)
		}
		if err := s.SetFilesAutoSaveDelay(2500); err != nil {
			t.Fatal(err)
		}
		if got := s.EffectiveFilesHotExit(); got != FilesHotExitOff {
			t.Fatalf("hotExit = %q, want %q", got, FilesHotExitOff)
		}
		if got := s.EffectiveFilesAutoSave(); got != FilesAutoSaveAfterDelay {
			t.Fatalf("autoSave = %q, want %q", got, FilesAutoSaveAfterDelay)
		}
		if got := s.EffectiveFilesAutoSaveDelay(); got != 2500 {
			t.Fatalf("autoSaveDelay = %d, want 2500", got)
		}

		// Clearing with empty / 0 removes keys and section.
		if err := s.SetFilesHotExit(""); err != nil {
			t.Fatal(err)
		}
		if err := s.SetFilesAutoSave(""); err != nil {
			t.Fatal(err)
		}
		if err := s.SetFilesAutoSaveDelay(0); err != nil {
			t.Fatal(err)
		}
		if _, exists := s.Raw["files"]; exists {
			t.Fatal("expected empty files section to be removed after clearing")
		}

		// Unknown enum values and out-of-range delays fall back / clamp safely.
		untrusted := &Settings{
			Raw: map[string]json.RawMessage{
				"files": json.RawMessage(`{"hotExit":"bogus","autoSave":"invalid","autoSaveDelay":10}`),
			},
		}
		if got := untrusted.Files().HotExit; got != "" {
			t.Fatalf("untrusted Files().HotExit = %q, want empty", got)
		}
		if got := untrusted.Files().AutoSave; got != "" {
			t.Fatalf("untrusted Files().AutoSave = %q, want empty", got)
		}
		if got := untrusted.EffectiveFilesHotExit(); got != DefaultFilesHotExit {
			t.Fatalf("untrusted hotExit = %q, want %q", got, DefaultFilesHotExit)
		}
		if got := untrusted.EffectiveFilesAutoSave(); got != DefaultFilesAutoSave {
			t.Fatalf("untrusted autoSave = %q, want %q", got, DefaultFilesAutoSave)
		}
		if got := untrusted.EffectiveFilesAutoSaveDelay(); got != MinFilesAutoSaveDelay {
			t.Fatalf("untrusted autoSaveDelay = %d, want %d", got, MinFilesAutoSaveDelay)
		}
		untrustedHigh := &Settings{
			Raw: map[string]json.RawMessage{
				"files": json.RawMessage(`{"autoSaveDelay":999999}`),
			},
		}
		if got := untrustedHigh.EffectiveFilesAutoSaveDelay(); got != MaxFilesAutoSaveDelay {
			t.Fatalf("clamped high autoSaveDelay = %d, want %d", got, MaxFilesAutoSaveDelay)
		}
	})

	t.Run("merge ignores project hotExit but allows project autoSave", func(t *testing.T) {
		t.Parallel()
		global := &Settings{}
		if err := global.SetFilesHotExit(FilesHotExitOnExit); err != nil {
			t.Fatal(err)
		}
		if err := global.SetFilesAutoSave(FilesAutoSaveOff); err != nil {
			t.Fatal(err)
		}
		project := &Settings{
			Raw: map[string]json.RawMessage{
				"files": json.RawMessage(`{"hotExit":"off","autoSave":"onFocusChange","autoSaveDelay":5000}`),
			},
		}
		merged := mergeSettings(global, project)
		if got := merged.EffectiveFilesHotExit(); got != FilesHotExitOnExit {
			t.Fatalf("merged hotExit = %q, want %q (project must not override global-only key)", got, FilesHotExitOnExit)
		}
		if got := merged.EffectiveFilesAutoSave(); got != FilesAutoSaveOnFocusChange {
			t.Fatalf("merged autoSave = %q, want %q", got, FilesAutoSaveOnFocusChange)
		}
		if got := merged.EffectiveFilesAutoSaveDelay(); got != 5000 {
			t.Fatalf("merged autoSaveDelay = %d, want 5000", got)
		}
		if !IsGlobalOnlySettingKey(FilesHotExitKey) {
			t.Fatalf("IsGlobalOnlySettingKey(%q) = false, want true", FilesHotExitKey)
		}
		if IsGlobalOnlySettingKey(FilesAutoSaveKey) {
			t.Fatalf("IsGlobalOnlySettingKey(%q) = true, want false", FilesAutoSaveKey)
		}
		if IsGlobalOnlySettingKey(FilesAutoSaveDelayKey) {
			t.Fatalf("IsGlobalOnlySettingKey(%q) = true, want false", FilesAutoSaveDelayKey)
		}
	})
}
