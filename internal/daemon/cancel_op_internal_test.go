package daemon

import (
	"context"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func TestCancelTurnEmptyIDCancelsTrackedOperations(t *testing.T) {
	t.Parallel()

	ms := &managedSession{
		opCancels: make(map[uint64]context.CancelFunc),
	}

	opCtx, release := ms.trackCancellableOp(context.Background())
	defer release()

	// Turn-scoped cancel with a specific turnID leaves non-turn ops untouched.
	ms.CancelTurn("turn-other")
	if opCtx.Err() != nil {
		t.Fatalf("opCtx canceled by scoped turnID: %v", opCtx.Err())
	}

	// Unscoped CancelTurn("") cancels all tracked pre-turn / slash operations.
	ms.CancelTurn("")
	if opCtx.Err() != context.Canceled {
		t.Fatalf("opCtx.Err() = %v, want context.Canceled", opCtx.Err())
	}
}

func TestShouldReconnectProxiedMethodIncludesCancelMethods(t *testing.T) {
	t.Parallel()

	if !shouldReconnectProxiedMethod(protocol.MethodSessionCancel) {
		t.Fatal("session/cancel must trigger brainRemote reconnect")
	}
	if !shouldReconnectProxiedMethod(protocol.MethodSubagentCancel) {
		t.Fatal("subagent/cancel must trigger brainRemote reconnect")
	}
	if shouldReconnectProxiedMethod(protocol.MethodComplete) {
		t.Fatal("complete must stay non-reconnecting")
	}
}

func TestGeneralWorkspaceDisablesProjectSettingsScope(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", tmpHome)

	generalRoot, err := storage.GeneralWorkspaceRoot()
	if err != nil {
		t.Fatalf("GeneralWorkspaceRoot: %v", err)
	}
	if !storage.IsGeneralWorkspace(generalRoot) {
		t.Fatalf("IsGeneralWorkspace(%q) = false, want true", generalRoot)
	}

	loader, err := config.NewLoader()
	if err != nil {
		t.Fatalf("NewLoader: %v", err)
	}
	reg, err := config.NewStoreRegistry(loader)
	if err != nil {
		t.Fatalf("NewStoreRegistry: %v", err)
	}
	srv := &Server{
		storeReg: reg,
	}

	// Project-scoped settings on General workspace must be rejected.
	if _, _, _, err := srv.openSettingsDocs(context.Background(), config.ScopeProject, "", generalRoot); err == nil {
		t.Fatal("expected ScopeProject on General workspace to return an error")
	}

	// Global-scoped settings on General workspace must report ProjectAvailable == false.
	docs, _, rel, err := srv.openSettingsDocs(context.Background(), config.ScopeGlobal, "", generalRoot)
	if err != nil {
		t.Fatalf("openSettingsDocs(ScopeGlobal, general): %v", err)
	}
	defer rel()
	if docs.ProjectAvailable() {
		t.Fatal("expected ProjectAvailable() == false for General workspace")
	}
}
