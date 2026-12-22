package daemon

import (
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func TestDaemonSettingsSurfaceMetadataAndWriteCompatibility(t *testing.T) {
	ctx, _, cli, _ := startPathsTestDaemon(t)

	schemaRes, err := cli.SettingsSchema(ctx)
	if err != nil {
		t.Fatalf("SettingsSchema: %v", err)
	}
	schemaByKey := make(map[string]protocol.SettingSchemaRow, len(schemaRes.Rows))
	for _, r := range schemaRes.Rows {
		if r.Key != "" {
			schemaByKey[r.Key] = r
		}
	}

	getRes, err := cli.SettingsGet(ctx, "global", "")
	if err != nil {
		t.Fatalf("SettingsGet(global): %v", err)
	}

	want := map[string]string{
		"ui.screen":                           string(config.SurfaceTUI),
		"ui.mouse":                            string(config.SurfaceTUI),
		"ui.hideBanner":                       string(config.SurfaceTUI),
		"ui.toolkitChecklistDismissed":        string(config.SurfaceTUI),
		"ui.fontSize":                         string(config.SurfaceGUI),
		"ui.codeFontSize":                     string(config.SurfaceGUI),
		config.EditorMinimapKey:               string(config.SurfaceGUI),
		"sagittarius.editorLsp.enabled":       string(config.SurfaceGUI),
		"ui.theme":                            string(config.SurfaceAll),
		"ui.launch":                           string(config.SurfaceAll),
		config.FilesHotExitKey:                string(config.SurfaceAll),
		"sagittarius.chat.googleChat.enabled": string(config.SurfaceAll),
	}
	for key, wantSurf := range want {
		sr, ok := schemaByKey[key]
		if !ok {
			t.Fatalf("settings/schema missing key %q", key)
		}
		if sr.Surface != wantSurf {
			t.Fatalf("settings/schema %q: Surface = %q, want %q", key, sr.Surface, wantSurf)
		}
		gr := findSettingRow(t, getRes.Rows, key)
		if gr.Surface != wantSurf {
			t.Fatalf("settings/get %q: Surface = %q, want %q", key, gr.Surface, wantSurf)
		}
	}

	// settings/set must still accept both TUI-only and GUI-only keys regardless of surface.
	if _, err := cli.SettingsSet(ctx, protocol.SettingsSetParams{
		Scope: "global",
		Key:   "ui.screen",
		Value: config.UIScreenInline,
	}); err != nil {
		t.Fatalf("SettingsSet(ui.screen): %v", err)
	}
	if _, err := cli.SettingsSet(ctx, protocol.SettingsSetParams{
		Scope: "global",
		Key:   "ui.fontSize",
		Value: "15",
	}); err != nil {
		t.Fatalf("SettingsSet(ui.fontSize): %v", err)
	}
}
