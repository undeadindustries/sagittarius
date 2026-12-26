package daemon

import (
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
)

func TestPendingEntrySlotKey(t *testing.T) {
	t.Run("model switches in distinct scopes do not collide", func(t *testing.T) {
		chat := pendingEntry{kind: pendingKindModel, scope: config.ScopeChat}.slotKey()
		proj := pendingEntry{kind: pendingKindModel, scope: config.ScopeProject}.slotKey()
		glob := pendingEntry{kind: pendingKindModel, scope: config.ScopeGlobal}.slotKey()
		if chat == proj || chat == glob || proj == glob {
			t.Fatalf("expected distinct slot keys across scopes, got chat=%q project=%q global=%q", chat, proj, glob)
		}
	})

	t.Run("orchestrator toggle and orchestrator clear coalesce within the same scope", func(t *testing.T) {
		toggleChat := pendingEntry{kind: pendingKindOrchestrator, scope: config.ScopeChat}.slotKey()
		clearChat := pendingEntry{kind: pendingKindModeRoute, target: "orchestrator", clear: true, scope: config.ScopeChat}.slotKey()
		toggleProj := pendingEntry{kind: pendingKindOrchestrator, scope: config.ScopeProject}.slotKey()
		if toggleChat != clearChat {
			t.Fatalf("expected toggle (%q) and clear (%q) in chat scope to coalesce", toggleChat, clearChat)
		}
		if toggleChat == toggleProj {
			t.Fatalf("expected distinct orchestrator slot keys across scopes, got %q", toggleChat)
		}
	})
}
