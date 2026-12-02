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
