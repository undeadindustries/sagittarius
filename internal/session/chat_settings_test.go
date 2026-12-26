package session

import (
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
)

func TestChatSettingsPersistAndClearRoundTrip(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	rec := NewRecorder(dir, "chat-settings-1", "projhash", "main")
	rec.RecordUserMessage("hello")

	orchOff := false
	cs := &config.Settings{
		Providers: &config.ProvidersSettings{Active: "anthropic"},
		Sagittarius: &config.SagittariusSettings{
			Orchestrator: &config.SagittariusOrchestratorConfig{Enabled: &orchOff},
		},
	}
	if err := rec.SetChatSettings(cs); err != nil {
		t.Fatalf("SetChatSettings(non-empty): %v", err)
	}
	// Unrelated $set must preserve ChatSettings.
	if err := rec.SetYolo(true); err != nil {
		t.Fatalf("SetYolo: %v", err)
	}

	loaded, err := LoadSession(rec.FilePath())
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if loaded.ChatSettings == nil || loaded.ChatSettings.ActiveProvider() != "anthropic" {
		t.Fatalf("loaded.ChatSettings = %+v, want Active=anthropic", loaded.ChatSettings)
	}
	if config.OrchestratorEnabled(loaded.ChatSettings.Sagittarius) {
		t.Fatal("loaded ChatSettings.Orchestrator.Enabled = true, want false")
	}

	// Explicit clear writes "{}" and clears ChatSettings back to nil on load.
	if err := rec.SetChatSettings(nil); err != nil {
		t.Fatalf("SetChatSettings(nil): %v", err)
	}
	if err := rec.SetOutcome(OutcomeDone); err != nil {
		t.Fatalf("SetOutcome: %v", err)
	}

	cleared, err := LoadSession(rec.FilePath())
	if err != nil {
		t.Fatalf("LoadSession after clear: %v", err)
	}
	if cleared.ChatSettings != nil {
		t.Fatalf("cleared.ChatSettings = %+v, want nil", cleared.ChatSettings)
	}
}
