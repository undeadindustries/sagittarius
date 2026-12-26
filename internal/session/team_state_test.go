package session

import (
	"path/filepath"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/provider"
)

func TestTeamStateAndOriginRoundTrip(t *testing.T) {
	dir := t.TempDir()
	rec := NewRecorderWithConfig(dir, "proj-hash", "lead-session-1", "", RecorderConfig{})
	rec.RecordUserMessageWithOrigin("coordinate", OriginTeamLead)
	want := &TeamSnapshot{
		TeamID:                 "team-abc123",
		RequirePlanBeforeEdits: true,
		Grants: []TeamGrantSnapshot{
			{Root: "/tmp/proj-a"},
			{HostID: "devbox", Root: "/srv/proj-b"},
		},
		MemberSessionIDs: []string{"mem-1", "mem-2"},
	}
	if err := rec.SetTeamState(want); err != nil {
		t.Fatal(err)
	}

	loaded, err := LoadSession(rec.FilePath())
	if err != nil {
		t.Fatal(err)
	}
	if loaded.TeamState == nil {
		t.Fatal("expected TeamState to round-trip through LoadSession")
	}
	if loaded.TeamState.TeamID != want.TeamID || !loaded.TeamState.RequirePlanBeforeEdits || len(loaded.TeamState.Grants) != 2 || len(loaded.TeamState.MemberSessionIDs) != 2 {
		t.Fatalf("loaded TeamState = %+v, want %+v", loaded.TeamState, want)
	}

	hist := ConvertToProviderHistory(loaded)
	if len(hist) != 1 || hist[0].Origin != OriginTeamLead {
		t.Fatalf("expected provider history origin=%q, got %+v", OriginTeamLead, hist)
	}

	// Verify WriteHistory preserves Origin as well.
	cpPath := filepath.Join(dir, "checkpoint.jsonl")
	if err := WriteHistory(cpPath, "cp-1", "proj-hash", "cp", []provider.Message{
		{Role: provider.RoleUser, Origin: OriginTeamLead, Parts: []provider.Part{{Text: "hi"}}},
	}, nil); err != nil {
		t.Fatal(err)
	}
	cpLoaded, err := LoadSession(cpPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cpLoaded.Messages) != 1 || cpLoaded.Messages[0].Origin != OriginTeamLead {
		t.Fatalf("expected checkpoint message origin=%q, got %+v", OriginTeamLead, cpLoaded.Messages)
	}
}
