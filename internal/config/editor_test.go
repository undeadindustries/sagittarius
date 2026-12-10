package config

import (
	"encoding/json"
	"testing"
)

func TestEditorMinimapSettings(t *testing.T) {
	t.Parallel()

	t.Run("defaults on empty settings", func(t *testing.T) {
		t.Parallel()
		var empty Settings
		if got := empty.Editor().Minimap; got != "" {
			t.Fatalf("empty Editor().Minimap = %q, want empty", got)
		}
		if got := empty.EffectiveEditorMinimap(); got != DefaultEditorMinimap {
			t.Fatalf("default minimap = %q, want %q", got, DefaultEditorMinimap)
		}
	})

	t.Run("parse editor.minimap", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			raw     string
			want    string
			wantErr bool
		}{
			{raw: "never", want: EditorMinimapNever},
			{raw: "auto", want: EditorMinimapAuto},
			{raw: "always", want: EditorMinimapAlways},
			{raw: "  NEVER  ", want: EditorMinimapNever},
			{raw: " Auto ", want: EditorMinimapAuto},
			{raw: "ALWAYS", want: EditorMinimapAlways},
			{raw: "", wantErr: true},
			{raw: "sometimes", wantErr: true},
		}
		for _, tc := range cases {
			got, err := ParseEditorMinimap(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Errorf("ParseEditorMinimap(%q) = %q, want error", tc.raw, got)
				}
				continue
			}
			if err != nil {
				t.Errorf("ParseEditorMinimap(%q) unexpected error: %v", tc.raw, err)
			}
			if got != tc.want {
				t.Errorf("ParseEditorMinimap(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		}
	})

	t.Run("set, clear, and untrusted JSON fallback", func(t *testing.T) {
		t.Parallel()
		s := &Settings{}
		if err := s.SetEditorMinimap("always"); err != nil {
			t.Fatal(err)
		}
		if got := s.EffectiveEditorMinimap(); got != EditorMinimapAlways {
			t.Fatalf("minimap = %q, want %q", got, EditorMinimapAlways)
		}
		if err := s.SetEditorMinimap("bogus"); err == nil {
			t.Fatal("expected error for invalid editor.minimap")
		}
		if got := s.EffectiveEditorMinimap(); got != EditorMinimapAlways {
			t.Fatalf("rejected value mutated minimap to %q", got)
		}

		// Clearing with empty removes key and empty section.
		if err := s.SetEditorMinimap(""); err != nil {
			t.Fatal(err)
		}
		if _, exists := s.Raw["editor"]; exists {
			t.Fatal("expected empty editor section to be removed after clearing")
		}

		// Unknown enum values and malformed JSON fall back safely.
		untrusted := &Settings{
			Raw: map[string]json.RawMessage{
				"editor": json.RawMessage(`{"minimap":"invalid"}`),
			},
		}
		if got := untrusted.Editor().Minimap; got != "" {
			t.Fatalf("untrusted Editor().Minimap = %q, want empty", got)
		}
		if got := untrusted.EffectiveEditorMinimap(); got != DefaultEditorMinimap {
			t.Fatalf("untrusted minimap = %q, want %q", got, DefaultEditorMinimap)
		}

		malformed := &Settings{
			Raw: map[string]json.RawMessage{
				"editor": json.RawMessage(`not-json`),
			},
		}
		if got := malformed.EffectiveEditorMinimap(); got != DefaultEditorMinimap {
			t.Fatalf("malformed minimap = %q, want %q", got, DefaultEditorMinimap)
		}
	})

	t.Run("merge ignores project editor.minimap", func(t *testing.T) {
		t.Parallel()
		global := &Settings{}
		if err := global.SetEditorMinimap(EditorMinimapNever); err != nil {
			t.Fatal(err)
		}
		project := &Settings{
			Raw: map[string]json.RawMessage{
				"editor": json.RawMessage(`{"minimap":"always"}`),
			},
		}
		merged := mergeSettings(global, project)
		if got := merged.EffectiveEditorMinimap(); got != EditorMinimapNever {
			t.Fatalf("merged minimap = %q, want %q (project must not override global-only key)", got, EditorMinimapNever)
		}

		// Project-only editor.minimap without global value must be stripped completely.
		mergedEmpty := mergeSettings(&Settings{}, project)
		if got := mergedEmpty.Editor().Minimap; got != "" {
			t.Fatalf("merged empty-global minimap = %q, want empty", got)
		}
		if _, exists := mergedEmpty.Raw["editor"]; exists {
			t.Fatal("expected stripped project-only editor section to be removed")
		}
		// Case-insensitive project JSON key must also be stripped so encoding/json cannot match it.
		projectMixed := &Settings{
			Raw: map[string]json.RawMessage{
				"editor": json.RawMessage(`{"Minimap":"always"}`),
			},
		}
		if got := mergeSettings(&Settings{}, projectMixed).EffectiveEditorMinimap(); got != DefaultEditorMinimap {
			t.Fatalf("merged mixed-case project minimap = %q, want %q", got, DefaultEditorMinimap)
		}

		if !IsGlobalOnlySettingKey(EditorMinimapKey) {
			t.Fatalf("IsGlobalOnlySettingKey(%q) = false, want true", EditorMinimapKey)
		}
	})
}
