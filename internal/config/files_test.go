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
