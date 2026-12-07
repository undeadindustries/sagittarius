package slash_test

import (
	"context"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/slash"
)

func TestChatArchiveUnarchiveTempKeepCommands(t *testing.T) {
	t.Parallel()

	hooks := &mockHooks{
		archivedList: []session.SessionInfo{
			{ID: "aaaa1111-1111-4111-8111-111111111111", DisplayName: "Old sprint", LastUpdated: "2026-12-01T10:00:00Z", Index: 1, Archived: true},
		},
	}
	deps := slash.Deps{Hooks: hooks}
	proc := slash.NewProcessor()

	// /chat archive (no arg) archives current and sets CloseSession.
	res := proc.Process(context.Background(), "/chat archive", deps)
	if res.Err != nil {
		t.Fatalf("/chat archive err = %v", res.Err)
	}
	if !res.CloseSession {
		t.Fatal("/chat archive (current) expected CloseSession=true")
	}
	if hooks.archivedVal == nil || !*hooks.archivedVal || hooks.archivedRef != "" {
		t.Fatalf("ArchiveSession called with (%q, %v), want (\"\", true)", hooks.archivedRef, hooks.archivedVal)
	}

	// /chat archive <id> does not close current session.
	res = proc.Process(context.Background(), "/chat archive 2", deps)
	if res.Err != nil {
		t.Fatalf("/chat archive 2 err = %v", res.Err)
	}
	if res.CloseSession {
		t.Fatal("/chat archive 2 expected CloseSession=false")
	}
	if hooks.archivedRef != "2" || !*hooks.archivedVal {
		t.Fatalf("ArchiveSession called with (%q, %v), want (\"2\", true)", hooks.archivedRef, hooks.archivedVal)
	}

	// /chat list --archived displays archived sessions.
	res = proc.Process(context.Background(), "/chat list --archived", deps)
	if res.Err != nil {
		t.Fatalf("/chat list --archived err = %v", res.Err)
	}
	joined := strings.Join(res.Messages, "\n")
	if !strings.Contains(joined, "Old sprint") || !strings.Contains(joined, "/chat unarchive") {
		t.Fatalf("/chat list --archived output = %q, want archived list and unarchive hint", joined)
	}

	// /chat unarchive 1 unarchives.
	res = proc.Process(context.Background(), "/chat unarchive 1", deps)
	if res.Err != nil {
		t.Fatalf("/chat unarchive 1 err = %v", res.Err)
	}
	if hooks.archivedRef != "1" || hooks.archivedVal == nil || *hooks.archivedVal {
		t.Fatalf("ArchiveSession called with (%q, %v), want (\"1\", false)", hooks.archivedRef, hooks.archivedVal)
	}

	// /chat temp and /chat keep toggle temporary state.
	res = proc.Process(context.Background(), "/chat temp", deps)
	if res.Err != nil {
		t.Fatalf("/chat temp err = %v", res.Err)
	}
	if !hooks.temporary {
		t.Fatal("expected hooks.temporary = true after /chat temp")
	}
	res = proc.Process(context.Background(), "/chat keep", deps)
	if res.Err != nil {
		t.Fatalf("/chat keep err = %v", res.Err)
	}
	if hooks.temporary {
		t.Fatal("expected hooks.temporary = false after /chat keep")
	}
}

func TestChatTempKeepMidTurnFlags(t *testing.T) {
	t.Parallel()

	proc := slash.NewProcessor()
	ops := proc.Registry().Operations()

	midTurnByPath := make(map[string]bool)
	for _, op := range ops {
		midTurnByPath[strings.Join(op.Path, " ")] = op.MidTurn
	}

	for _, tc := range []struct {
		path string
		want bool
	}{
		{"chat temp", true},
		{"chat keep", true},
		{"chat archive", false},
		{"chat unarchive", false},
	} {
		got, ok := midTurnByPath[tc.path]
		if !ok {
			t.Fatalf("operation %q missing from Operations()", tc.path)
		}
		if got != tc.want {
			t.Errorf("operation %q MidTurn = %v, want %v", tc.path, got, tc.want)
		}
	}
}
