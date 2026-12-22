package session_test

import (
	"slices"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
)

func TestSideQuestionMetaAndPromotion(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	hash := session.ProjectHash(dir)

	rec := session.NewRecorderWithConfig(dir, "sq-1", hash, "main", session.RecorderConfig{
		ParentSessionID:     "parent-1",
		SideQuestion:        true,
		BranchedFromPreview: "Refactor the scheduler loop",
		BranchedDuringTurn:  true,
	})
	rec.RecordUserMessage("What does SnapshotForFork do?")
	rec.RecordModelMessage("It clones history safely.", nil)

	if !rec.SideQuestion() {
		t.Fatal("rec.SideQuestion() = false, want true")
	}

	loaded, err := session.LoadSession(rec.FilePath())
	if err != nil {
		t.Fatalf("LoadSession initial: %v", err)
	}
	if !loaded.SideQuestion || loaded.ParentSessionID != "parent-1" ||
		loaded.BranchedFromPreview != "Refactor the scheduler loop" || !loaded.BranchedDuringTurn {
		t.Fatalf("loaded initial = %+v, want SideQuestion=true, ParentSessionID=parent-1, BranchedFromPreview set, BranchedDuringTurn=true", loaded)
	}

	// Unrelated $set (SetSummary) must preserve SideQuestion and origin metadata.
	if err := rec.SetSummary("Scheduler fork question"); err != nil {
		t.Fatalf("SetSummary: %v", err)
	}
	loaded, err = session.LoadSession(rec.FilePath())
	if err != nil {
		t.Fatalf("LoadSession after summary: %v", err)
	}
	if !loaded.SideQuestion || loaded.BranchedFromPreview != "Refactor the scheduler loop" || !loaded.BranchedDuringTurn {
		t.Fatalf("after summary = (sq=%v, preview=%q, during=%v), want preserved", loaded.SideQuestion, loaded.BranchedFromPreview, loaded.BranchedDuringTurn)
	}

	// ListSessions must surface SideQuestion metadata on SessionInfo.
	listed, err := session.ListSessions(dir, "")
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(listed) != 1 {
		t.Fatalf("len(ListSessions) = %d, want 1", len(listed))
	}
	info := listed[0]
	if !info.SideQuestion || info.ParentSessionID != "parent-1" || info.Kind != "main" ||
		info.BranchedFromPreview != "Refactor the scheduler loop" || !info.BranchedDuringTurn {
		t.Fatalf("listed[0] = %+v, want SideQuestion + origin metadata", info)
	}

	// ListSideQuestions finds it under parent-1 and not under another parent.
	sideQs, err := session.ListSideQuestions(dir, "parent-1")
	if err != nil {
		t.Fatalf("ListSideQuestions: %v", err)
	}
	if len(sideQs) != 1 || sideQs[0].ID != "sq-1" || sideQs[0].Index != 1 {
		t.Fatalf("ListSideQuestions(parent-1) = %+v, want [sq-1]", sideQs)
	}
	otherQs, err := session.ListSideQuestions(dir, "parent-other")
	if err != nil {
		t.Fatalf("ListSideQuestions(other): %v", err)
	}
	if len(otherQs) != 0 {
		t.Fatalf("ListSideQuestions(other) = %+v, want empty", otherQs)
	}
	blankQs, err := session.ListSideQuestions(dir, "  ")
	if err != nil || len(blankQs) != 0 {
		t.Fatalf("ListSideQuestions(blank) = (%+v, %v), want empty nil err", blankQs, err)
	}

	// Promotion: SetSideQuestion(false) clears SideQuestion on disk and in memory.
	if err := rec.SetSideQuestion(false); err != nil {
		t.Fatalf("SetSideQuestion(false): %v", err)
	}
	if rec.SideQuestion() {
		t.Fatal("rec.SideQuestion() = true after promotion, want false")
	}

	loaded, err = session.LoadSession(rec.FilePath())
	if err != nil {
		t.Fatalf("LoadSession after promote: %v", err)
	}
	if loaded.SideQuestion {
		t.Fatal("loaded.SideQuestion = true after SetSideQuestion(false)")
	}
	if loaded.ParentSessionID != "parent-1" || loaded.BranchedFromPreview != "Refactor the scheduler loop" || !loaded.BranchedDuringTurn {
		t.Fatalf("origin metadata lost on promote: %+v", loaded)
	}

	// Promoted session no longer appears in ListSideQuestions, and now passes FilterSessions.
	sideQs, err = session.ListSideQuestions(dir, "parent-1")
	if err != nil {
		t.Fatalf("ListSideQuestions after promote: %v", err)
	}
	if len(sideQs) != 0 {
		t.Fatalf("ListSideQuestions after promote = %+v, want empty", sideQs)
	}
	listed, err = session.ListSessions(dir, "")
	if err != nil {
		t.Fatalf("ListSessions after promote: %v", err)
	}
	filtered := session.FilterSessions(listed, session.ListFilter{})
	if len(filtered) != 1 || filtered[0].ID != "sq-1" {
		t.Fatalf("FilterSessions after promote = %+v, want [sq-1]", filtered)
	}
}

func TestWriteHistoryWithMetaRoundTrip(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	hash := session.ProjectHash(dir)
	sq := true
	tmp := true

	history := []provider.Message{
		{Role: provider.RoleUser, Parts: []provider.Part{{Text: "Explain the daemon loop"}}},
		{Role: provider.RoleModel, Parts: []provider.Part{{Text: "It multiplexes JSON-RPC requests."}}},
	}

	path, err := session.WriteHistoryWithMeta(dir, session.MetadataRecord{
		SessionID:           "fork-1",
		ProjectHash:         hash,
		Summary:             "Quick daemon question",
		ParentSessionID:     "main-1",
		SideQuestion:        &sq,
		Temporary:           &tmp,
		BranchedFromPreview: "Explain the daemon loop",
		BranchedDuringTurn:  true,
	}, history)
	if err != nil {
		t.Fatalf("WriteHistoryWithMeta: %v", err)
	}

	rec, err := session.LoadSession(path)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if rec.SessionID != "fork-1" || rec.Kind != "main" || rec.Summary != "Quick daemon question" ||
		rec.ParentSessionID != "main-1" || !rec.SideQuestion || !rec.Temporary ||
		rec.BranchedFromPreview != "Explain the daemon loop" || !rec.BranchedDuringTurn {
		t.Fatalf("loaded record = %+v, metadata mismatch", rec)
	}
	if len(rec.Messages) != 2 {
		t.Fatalf("len(rec.Messages) = %d, want 2", len(rec.Messages))
	}

	sideQs, err := session.ListSideQuestions(dir, "main-1")
	if err != nil {
		t.Fatalf("ListSideQuestions: %v", err)
	}
	if len(sideQs) != 1 || sideQs[0].ID != "fork-1" || !sideQs[0].Temporary {
		t.Fatalf("ListSideQuestions = %+v, want [fork-1 (temp)]", sideQs)
	}
}

func TestFilterSessionsExcludesSideQuestionsAndNonMainKinds(t *testing.T) {
	t.Parallel()

	infos := []session.SessionInfo{
		{ID: "legacy-empty-kind"},
		{ID: "main-chat", Kind: "main"},
		{ID: "side-q", Kind: "main", SideQuestion: true, ParentSessionID: "main-chat"},
		{ID: "promoted-sq", Kind: "main", SideQuestion: false, ParentSessionID: "main-chat"},
		{ID: "subagent-1", Kind: "subagent", ParentSessionID: "main-chat"},
		{ID: "evaluator-1", Kind: "evaluator", ParentSessionID: "main-chat"},
		{ID: "archived-side-q", Kind: "main", SideQuestion: true, Archived: true},
	}

	cases := []struct {
		name   string
		filter session.ListFilter
		want   []string
	}{
		{
			name:   "default excludes side questions and non-main kinds",
			filter: session.ListFilter{},
			want:   []string{"legacy-empty-kind", "main-chat", "promoted-sq"},
		},
		{
			name:   "includeArchived still excludes side questions and non-main kinds",
			filter: session.ListFilter{IncludeArchived: true},
			want:   []string{"legacy-empty-kind", "main-chat", "promoted-sq"},
		},
		{
			name:   "onlyArchived excludes archived side questions",
			filter: session.ListFilter{OnlyArchived: true},
			want:   []string{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := session.FilterSessions(infos, tc.filter)
			ids := make([]string, len(got))
			for i, info := range got {
				ids[i] = info.ID
				if info.Index != i+1 {
					t.Errorf("got[%d].Index = %d, want %d", i, info.Index, i+1)
				}
			}
			if !slices.Equal(ids, tc.want) {
				t.Fatalf("got %v, want %v", ids, tc.want)
			}
		})
	}
}

func TestIsolatedSessionMetadataAndFiltering(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	hash := session.ProjectHash("/tmp/bench/workspace")

	normalRec := session.NewRecorder(dir, "normal-1", hash, "main")
	normalRec.RecordUserMessage("regular session")

	isoRec := session.NewRecorderWithConfig(dir, "iso-1", hash, "main", session.RecorderConfig{
		Isolated: true,
	})
	isoRec.RecordUserMessage("benchmark prompt")

	loaded, err := session.LoadSession(isoRec.FilePath())
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if !loaded.Isolated {
		t.Fatal("loaded.Isolated = false, want true")
	}

	// Rotate inside an isolated session must preserve Isolated=true.
	isoRec.Rotate()
	isoRec.RecordUserMessage("after clear")
	rotated, err := session.LoadSession(isoRec.FilePath())
	if err != nil {
		t.Fatalf("LoadSession rotated: %v", err)
	}
	if !rotated.Isolated {
		t.Fatal("rotated.Isolated = false, want true")
	}

	listed, err := session.ListSessions(dir, "")
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(listed) != 3 {
		t.Fatalf("len(ListSessions) = %d, want 3", len(listed))
	}

	for _, f := range []session.ListFilter{{}, {IncludeArchived: true}} {
		filtered := session.FilterSessions(listed, f)
		if len(filtered) != 1 || filtered[0].ID != "normal-1" {
			t.Fatalf("FilterSessions(%+v) = %+v, want [normal-1]", f, filtered)
		}
	}

	sel := session.NewSelector(dir, "")
	latest, err := sel.ResolveSession(session.ResumeLatest)
	if err != nil {
		t.Fatalf("ResolveSession(latest): %v", err)
	}
	if latest.Record.SessionID != "normal-1" {
		t.Fatalf("latest = %q, want normal-1", latest.Record.SessionID)
	}
	byID, err := sel.ResolveSession("iso-1")
	if err != nil {
		t.Fatalf("ResolveSession(iso-1): %v", err)
	}
	if !byID.Record.Isolated {
		t.Fatal("explicit resume by ID did not preserve Isolated=true")
	}
}
