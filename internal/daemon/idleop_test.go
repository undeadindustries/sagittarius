package daemon

import (
	"errors"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/engine"
)

// TestWithIdleOpDoesNotMarkSettingsBuilt guards the lost-update bug where a
// dialog mutation that did not rebuild the runner advanced builtGlobalVer to
// the current store version, so the queued rebuildForSettings for that same
// version was skipped and the runner kept stale settings.
func TestWithIdleOpDoesNotMarkSettingsBuilt(t *testing.T) {
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	reg, err := config.NewStoreRegistry(nil)
	if err != nil {
		t.Fatalf("NewStoreRegistry: %v", err)
	}
	docs, release, err := reg.OpenDocuments("")
	if err != nil {
		t.Fatalf("OpenDocuments: %v", err)
	}
	t.Cleanup(release)
	if docs.GlobalVersion() == 0 {
		t.Fatal("store-backed documents must report a non-zero global version")
	}

	tests := []struct {
		name    string
		fnErr   error
		wantErr bool
	}{
		{name: "successful op", fnErr: nil},
		{name: "failed op", fnErr: errors.New("boom"), wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ms := &managedSession{
				app: agent.NewApp(agent.AppConfig{}),
				eng: &engine.Session{Docs: docs},
				// closed makes emitCurrentStatus a no-op so the test needs no ring.
				closed: true,
			}
			err := ms.withIdleOp(func() error { return tc.fnErr })
			if (err != nil) != tc.wantErr {
				t.Fatalf("withIdleOp err = %v, wantErr %v", err, tc.wantErr)
			}
			if ms.builtGlobalVer != 0 || ms.builtProjectVer != 0 {
				t.Fatalf("withIdleOp advanced built versions to (%d, %d); only a real rebuild may",
					ms.builtGlobalVer, ms.builtProjectVer)
			}
		})
	}
}
