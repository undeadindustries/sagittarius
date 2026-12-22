package config_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
)

type goldenSchemaRow struct {
	Key          string   `json:"key,omitempty"`
	Label        string   `json:"label"`
	Kind         string   `json:"kind"`
	DefaultValue string   `json:"defaultValue,omitempty"`
	Choices      []string `json:"choices,omitempty"`
	ReadOnly     bool     `json:"readOnly,omitempty"`
	Surface      string   `json:"surface,omitempty"`
}

func TestSettingsSchemaGolden(t *testing.T) {
	schema := config.SettingsSchema(nil)
	if len(schema) == 0 {
		t.Fatal("SettingsSchema(nil) returned empty slice")
	}

	rows := make([]goldenSchemaRow, 0, len(schema))
	for _, d := range schema {
		rows = append(rows, goldenSchemaRow{
			Key:          d.Key,
			Label:        d.Label,
			Kind:         d.Kind.String(),
			DefaultValue: d.DefaultValue,
			Choices:      d.Choices,
			ReadOnly:     d.ReadOnly,
			Surface:      string(d.Surface),
		})
	}

	got, err := json.MarshalIndent(rows, "", "  ")
	if err != nil {
		t.Fatalf("MarshalIndent: %v", err)
	}
	got = append(got, '\n')

	goldenPath := filepath.Join("testdata", "settings_schema.json")
	if os.Getenv("SAGITTARIUS_UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(goldenPath, got, 0o644); err != nil {
			t.Fatalf("WriteFile(%s): %v", goldenPath, err)
		}
	}

	want, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("read golden %s: %v", goldenPath, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("SettingsSchema drifted from %s.\nGot:\n%s\nWant:\n%s", goldenPath, got, want)
	}
}

func TestSettingsSchemaTracksActiveProviderAndClonesChoices(t *testing.T) {
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	docs, err := config.LoadDocuments("")
	if err != nil {
		t.Fatalf("LoadDocuments: %v", err)
	}
	docs.Global.Providers = &config.ProvidersSettings{Active: "gemini-apikey"}
	docs.ReloadMerged()

	schema := config.SettingsSchema(docs)
	foundReasoning := false
	for i := range schema {
		if schema[i].Label == "Reasoning history (active provider)" {
			foundReasoning = true
			if schema[i].Key != "providers.gemini-apikey.reasoningHistory" {
				t.Fatalf("Key = %q, want providers.gemini-apikey.reasoningHistory", schema[i].Key)
			}
			if len(schema[i].Choices) == 0 {
				t.Fatal("expected non-empty Choices")
			}
			schema[i].Choices[0] = "mutated"
		}
	}
	if !foundReasoning {
		t.Fatal("missing reasoning history row")
	}

	second := config.SettingsSchema(docs)
	for _, row := range second {
		if row.Label == "Reasoning history (active provider)" && row.Choices[0] == "mutated" {
			t.Fatal("SettingsSchema shared mutable Choices slice across calls")
		}
	}
}

func TestSettingSurfaceVisibleOn(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		setting config.SettingSurface
		target  config.SettingSurface
		want    bool
	}{
		{"all on tui", config.SurfaceAll, config.SurfaceTUI, true},
		{"all on gui", config.SurfaceAll, config.SurfaceGUI, true},
		{"all on all", config.SurfaceAll, config.SurfaceAll, true},
		{"tui on tui", config.SurfaceTUI, config.SurfaceTUI, true},
		{"tui on gui", config.SurfaceTUI, config.SurfaceGUI, false},
		{"tui on all", config.SurfaceTUI, config.SurfaceAll, true},
		{"gui on gui", config.SurfaceGUI, config.SurfaceGUI, true},
		{"gui on tui", config.SurfaceGUI, config.SurfaceTUI, false},
		{"gui on all", config.SurfaceGUI, config.SurfaceAll, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.setting.VisibleOn(tc.target); got != tc.want {
				t.Fatalf("(%q).VisibleOn(%q) = %v, want %v", tc.setting, tc.target, got, tc.want)
			}
		})
	}
}

func TestSettingsSchemaSurfaces(t *testing.T) {
	t.Parallel()
	schema := config.SettingsSchema(nil)
	byKey := make(map[string]config.SettingSurface, len(schema))
	for _, d := range schema {
		switch d.Surface {
		case config.SurfaceAll, config.SurfaceTUI, config.SurfaceGUI:
		default:
			t.Fatalf("row %q (%s) has invalid Surface %q", d.Label, d.Key, d.Surface)
		}
		if d.Kind == config.KindHeader && d.Surface != config.SurfaceAll {
			t.Fatalf("header row %q must not carry Surface %q", d.Label, d.Surface)
		}
		if d.Key != "" {
			byKey[d.Key] = d.Surface
		}
	}

	want := map[string]config.SettingSurface{
		// TUI-only (4)
		"ui.screen":                    config.SurfaceTUI,
		"ui.mouse":                     config.SurfaceTUI,
		"ui.hideBanner":                config.SurfaceTUI,
		"ui.toolkitChecklistDismissed": config.SurfaceTUI,
		// GUI-only (10)
		"ui.fontSize":                     config.SurfaceGUI,
		"ui.codeFontSize":                 config.SurfaceGUI,
		config.FilesUndoStepsKey:          config.SurfaceGUI,
		config.FilesTrashRetentionDaysKey: config.SurfaceGUI,
		config.FilesTrashMaxMBKey:         config.SurfaceGUI,
		config.FilesExcludeKey:            config.SurfaceGUI,
		config.FilesAutoSaveKey:           config.SurfaceGUI,
		config.FilesAutoSaveDelayKey:      config.SurfaceGUI,
		"sagittarius.editorLsp.enabled":   config.SurfaceGUI,
		config.EditorMinimapKey:           config.SurfaceGUI,
		// Shared spot-checks
		"ui.launch":                           config.SurfaceAll,
		"ui.theme":                            config.SurfaceAll,
		config.FilesHotExitKey:                config.SurfaceAll,
		"sagittarius.chat.googleChat.enabled": config.SurfaceAll,
	}
	for key, wantSurf := range want {
		got, ok := byKey[key]
		if !ok {
			t.Fatalf("missing expected key %q in SettingsSchema", key)
		}
		if got != wantSurf {
			t.Fatalf("key %q: Surface = %q, want %q", key, got, wantSurf)
		}
	}
}
