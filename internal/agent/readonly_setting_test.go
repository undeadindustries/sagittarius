package agent

import (
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
)

// TestSyncReadOnlySetting verifies a Settings save that flips
// sagittarius.readOnly reaches the live runner, and that an unrelated rebuild
// (unchanged setting) leaves a session-scoped /readonly toggle alone.
func TestSyncReadOnlySetting(t *testing.T) {
	t.Parallel()

	settingsWith := func(ro *bool) *config.Settings {
		return &config.Settings{Sagittarius: &config.SagittariusSettings{ReadOnly: ro}}
	}
	on, off := true, false

	tests := []struct {
		name          string
		initial       *bool
		sessionToggle *bool // applied via runner.SetReadOnly before the sync (a /readonly command)
		next          *bool
		wantActive    bool
	}{
		{name: "setting turned on applies", initial: nil, next: &on, wantActive: true},
		{name: "setting turned off applies", initial: &on, next: &off, wantActive: false},
		{name: "unchanged unset keeps /readonly on", initial: nil, sessionToggle: &on, next: nil, wantActive: true},
		{name: "unchanged on keeps /readonly off", initial: &on, sessionToggle: &off, next: &on, wantActive: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner, err := NewRunner(RunnerConfig{
				Generator: &fakeGenerator{},
				Model:     "test-model",
				WorkDir:   t.TempDir(),
			})
			if err != nil {
				t.Fatalf("NewRunner: %v", err)
			}
			if tc.initial != nil {
				if err := runner.SetReadOnly(*tc.initial); err != nil {
					t.Fatalf("SetReadOnly(initial): %v", err)
				}
			}
			app := NewApp(AppConfig{Runner: runner, Settings: settingsWith(tc.initial)})
			if tc.sessionToggle != nil {
				if err := runner.SetReadOnly(*tc.sessionToggle); err != nil {
					t.Fatalf("SetReadOnly(session): %v", err)
				}
			}
			if err := app.syncReadOnlySetting(settingsWith(tc.next)); err != nil {
				t.Fatalf("syncReadOnlySetting: %v", err)
			}
			if got := runner.ReadOnlyActive(); got != tc.wantActive {
				t.Fatalf("ReadOnlyActive() = %t, want %t", got, tc.wantActive)
			}
		})
	}
}
