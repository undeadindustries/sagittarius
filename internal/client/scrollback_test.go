package client

import (
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func TestScrollbackEntries(t *testing.T) {
	tests := []struct {
		name      string
		snap      *protocol.SessionSnapshotResult
		wantRoles []ui.ScrollbackRole
		wantFirst string
	}{
		{name: "nil", snap: nil},
		{
			name: "full transcript skips tools and reasoning-only rounds",
			snap: &protocol.SessionSnapshotResult{Transcript: []protocol.TranscriptEntry{
				{Role: "user", Text: "hi"},
				{Role: "assistant", Reasoning: "thinking"},
				{Role: "tool", Text: "read_file", Tool: &protocol.TranscriptTool{Name: "read_file"}},
				{Role: "assistant", Text: "hello"},
				{Role: "plan", Text: "Plan", Plan: &protocol.PlanCard{Path: "docs/plans/a.md"}},
				{Role: "info", Text: "note"},
			}},
			wantRoles: []ui.ScrollbackRole{ui.ScrollbackUser, ui.ScrollbackAssistant, ui.ScrollbackInfo, ui.ScrollbackInfo},
			wantFirst: "hi",
		},
		{
			name: "tail page gets a leading note",
			snap: &protocol.SessionSnapshotResult{
				TranscriptStart: 10, TotalTranscript: 12,
				Transcript: []protocol.TranscriptEntry{{Role: "user", ImageCount: 2}, {Role: "assistant", Text: "ok"}},
			},
			wantRoles: []ui.ScrollbackRole{ui.ScrollbackInfo, ui.ScrollbackUser, ui.ScrollbackAssistant},
			wantFirst: "Showing the last 2 of 12 messages",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ScrollbackEntries(tc.snap)
			if len(got) != len(tc.wantRoles) {
				t.Fatalf("got %d entries, want %d: %+v", len(got), len(tc.wantRoles), got)
			}
			for i, role := range tc.wantRoles {
				if got[i].Role != role {
					t.Errorf("entry %d role = %v, want %v", i, got[i].Role, role)
				}
			}
			if len(got) > 0 && !strings.HasPrefix(got[0].Text, tc.wantFirst) {
				t.Errorf("first text = %q, want prefix %q", got[0].Text, tc.wantFirst)
			}
		})
	}
}
