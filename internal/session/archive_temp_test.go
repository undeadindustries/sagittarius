package session_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/session"
)

func TestArchiveAndTemporaryMetaMerge(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	hash := session.ProjectHash(dir)

	rec := session.NewRecorderWithConfig(dir, "meta-merge-1", hash, "main", session.RecorderConfig{
		Temporary: true,
	})
	rec.RecordUserMessage("hello")

	// Initially temporary=true, archived=false.
	loaded, err := session.LoadSession(rec.FilePath())
	if err != nil {
		t.Fatalf("LoadSession initial: %v", err)
	}
	if !loaded.Temporary || loaded.Archived {
		t.Fatalf("initial flags = (temp=%v, arch=%v), want (true, false)", loaded.Temporary, loaded.Archived)
	}

	// Unrelated $set (SetSummary) must preserve both flags.
	if err := rec.SetSummary("still temp"); err != nil {
		t.Fatalf("SetSummary: %v", err)
	}
	loaded, err = session.LoadSession(rec.FilePath())
	if err != nil {
		t.Fatalf("LoadSession after summary: %v", err)
	}
	if !loaded.Temporary || loaded.Archived {
		t.Fatalf("after summary flags = (temp=%v, arch=%v), want (true, false)", loaded.Temporary, loaded.Archived)
	}

	// SetTemporary(false) clears temporary; SetArchived(true) sets archived.
	if err := rec.SetTemporary(false); err != nil {
		t.Fatalf("SetTemporary(false): %v", err)
	}
	if err := rec.SetArchived(true); err != nil {
		t.Fatalf("SetArchived(true): %v", err)
	}
	if rec.Temporary() {
		t.Fatal("rec.Temporary() = true after SetTemporary(false)")
	}
	loaded, err = session.LoadSession(rec.FilePath())
	if err != nil {
		t.Fatalf("LoadSession after clear/archive: %v", err)
	}
	if loaded.Temporary || !loaded.Archived {
		t.Fatalf("after updates flags = (temp=%v, arch=%v), want (false, true)", loaded.Temporary, loaded.Archived)
	}

	// SetArchived(false) clears archived.
	if err := rec.SetArchived(false); err != nil {
		t.Fatalf("SetArchived(false): %v", err)
	}
	loaded, err = session.LoadSession(rec.FilePath())
	if err != nil {
		t.Fatalf("LoadSession after unarchive: %v", err)
	}
	if loaded.Archived {
		t.Fatal("loaded.Archived = true after SetArchived(false)")
	}
}

func TestFilterSessionsMatrix(t *testing.T) {
	t.Parallel()

	infos := []session.SessionInfo{
		{ID: "normal", Archived: false, Temporary: false},
		{ID: "archived", Archived: true, Temporary: false},
		{ID: "temp-live", Archived: false, Temporary: true},
		{ID: "temp-dead", Archived: false, Temporary: true},
		{ID: "temp-arch-live", Archived: true, Temporary: true},
		{ID: "temp-arch-dead", Archived: true, Temporary: true},
	}
	isLive := func(id string) bool {
		return id == "temp-live" || id == "temp-arch-live"
	}

	cases := []struct {
		name   string
		filter session.ListFilter
		want   []string
	}{
		{
			name:   "default hides archived and all temp when IsLive nil",
			filter: session.ListFilter{},
			want:   []string{"normal"},
		},
		{
			name:   "default with IsLive shows normal and live temp",
			filter: session.ListFilter{IsLive: isLive},
			want:   []string{"normal", "temp-live"},
		},
		{
			name:   "includeArchived with IsLive shows archived and live temp, never dead temp",
			filter: session.ListFilter{IncludeArchived: true, IsLive: isLive},
			want:   []string{"normal", "archived", "temp-live", "temp-arch-live"},
		},
		{
			name:   "onlyArchived hides dead temp even if archived",
			filter: session.ListFilter{OnlyArchived: true, IsLive: isLive},
			want:   []string{"archived", "temp-arch-live"},
		},
		{
			name:   "onlyArchived without IsLive returns only permanent archived",
			filter: session.ListFilter{OnlyArchived: true},
			want:   []string{"archived"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := session.FilterSessions(infos, tc.filter)
			var ids []string
			for i, s := range got {
				if s.Index != i+1 {
					t.Errorf("got[%d].Index = %d, want %d", i, s.Index, i+1)
				}
				ids = append(ids, s.ID)
			}
			if !slices.Equal(ids, tc.want) {
				t.Errorf("FilterSessions = %v, want %v", ids, tc.want)
			}
		})
	}
}

func TestSetArchivedByIDExactAndCacheInvalidation(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	hash := session.ProjectHash(dir)

	rec1 := session.NewRecorder(dir, "exact-id-1111", hash, "main")
	rec1.RecordUserMessage("first chat")
	rec2 := session.NewRecorder(dir, "exact-id-1111-prefix", hash, "main")
	rec2.RecordUserMessage("second chat")

	// Prime the sessionInfoCache.
	infos, err := session.ListSessions(dir, "")
	if err != nil {
		t.Fatalf("ListSessions prime: %v", err)
	}
	if len(infos) != 2 {
		t.Fatalf("expected 2 sessions, got %d", len(infos))
	}

	// Prefix/index must not match.
	n, err := session.SetArchivedByID(dir, "exact-id", true)
	if err != nil {
		t.Fatalf("SetArchivedByID prefix: %v", err)
	}
	if n != 0 {
		t.Fatalf("prefix matched %d files, want 0", n)
	}

	// Exact ID archives only rec1 and invalidates cache.
	n, err = session.SetArchivedByID(dir, "exact-id-1111", true)
	if err != nil {
		t.Fatalf("SetArchivedByID exact: %v", err)
	}
	if n != 1 {
		t.Fatalf("updated = %d, want 1", n)
	}

	infos, err = session.ListSessions(dir, "")
	if err != nil {
		t.Fatalf("ListSessions after archive: %v", err)
	}
	for _, info := range infos {
		if info.ID == "exact-id-1111" && !info.Archived {
			t.Errorf("session %s expected Archived=true", info.ID)
		}
		if info.ID == "exact-id-1111-prefix" && info.Archived {
			t.Errorf("session %s expected Archived=false", info.ID)
		}
	}

	// Unarchive works and invalidates cache.
	n, err = session.SetArchivedByID(dir, "exact-id-1111", false)
	if err != nil || n != 1 {
		t.Fatalf("SetArchivedByID unarchive = (%d, %v), want (1, nil)", n, err)
	}
	infos, err = session.ListSessions(dir, "")
	if err != nil {
		t.Fatalf("ListSessions after unarchive: %v", err)
	}
	for _, info := range infos {
		if info.Archived {
			t.Errorf("session %s still archived after unarchive", info.ID)
		}
	}
}

func TestDeleteTemporaryTreeAndRefusesPermanent(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	hash := session.ProjectHash(dir)

	perm := session.NewRecorder(dir, "perm-root", hash, "main")
	perm.RecordUserMessage("keep me forever")

	temp := session.NewRecorderWithConfig(dir, "temp-root", hash, "main", session.RecorderConfig{
		Temporary: true,
	})
	temp.RecordUserMessage("throwaway")

	child := session.NewRecorderWithConfig(dir, "temp-child", hash, "subagent", session.RecorderConfig{
		ParentSessionID: "temp-root",
		Temporary:       true,
	})
	child.RecordUserMessage("subtask")

	grandchild := session.NewRecorderWithConfig(dir, "temp-grandchild", hash, "subagent", session.RecorderConfig{
		ParentSessionID: "temp-child",
		Temporary:       true,
	})
	// Note: 0 messages on grandchild — must still be deleted!

	// Attempting to delete permanent root must refuse and leave file intact.
	removed, err := session.DeleteTemporaryTree(dir, []string{"perm-root"})
	if err != nil {
		t.Fatalf("DeleteTemporaryTree(perm): %v", err)
	}
	if removed != 0 {
		t.Fatalf("DeleteTemporaryTree(perm) removed = %d, want 0", removed)
	}
	if _, err := os.Stat(perm.FilePath()); err != nil {
		t.Fatalf("permanent file missing: %v", err)
	}

	// Deleting temp-root removes root, child, and 0-message grandchild, leaving perm untouched.
	removed, err = session.DeleteTemporaryTree(dir, []string{"temp-root"})
	if err != nil {
		t.Fatalf("DeleteTemporaryTree(temp): %v", err)
	}
	if removed != 3 {
		t.Fatalf("DeleteTemporaryTree(temp) removed = %d, want 3", removed)
	}
	for _, path := range []string{temp.FilePath(), child.FilePath(), grandchild.FilePath()} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("expected %s to be deleted, stat err = %v", filepath.Base(path), err)
		}
	}
	if _, err := os.Stat(perm.FilePath()); err != nil {
		t.Errorf("permanent file should still exist: %v", err)
	}
}

func TestSweepTemporarySkipsLiveRootsAndChildren(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	hash := session.ProjectHash(dir)

	liveRoot := session.NewRecorderWithConfig(dir, "live-root", hash, "main", session.RecorderConfig{Temporary: true})
	liveRoot.RecordUserMessage("active")
	liveChild := session.NewRecorderWithConfig(dir, "live-child", hash, "subagent", session.RecorderConfig{
		ParentSessionID: "live-root",
		Temporary:       true,
	})
	liveChild.RecordUserMessage("active child")

	deadRoot := session.NewRecorderWithConfig(dir, "dead-root", hash, "main", session.RecorderConfig{Temporary: true})
	deadRoot.RecordUserMessage("crashed")
	deadChild := session.NewRecorderWithConfig(dir, "dead-child", hash, "subagent", session.RecorderConfig{
		ParentSessionID: "dead-root",
		Temporary:       true,
	})
	deadChild.RecordUserMessage("crashed child")

	perm := session.NewRecorder(dir, "perm-1", hash, "main")
	perm.RecordUserMessage("permanent")

	// Simulate ProbeUnknown / live for live-root, free for dead-root.
	isLive := func(id string) bool {
		return id == "live-root"
	}

	// nil isLive must be fail-closed (delete nothing).
	if ids, err := session.SweepTemporary(dir, nil); err != nil || len(ids) != 0 {
		t.Fatalf("SweepTemporary(nil) = (%v, %v), want (nil, nil)", ids, err)
	}

	deleted, err := session.SweepTemporary(dir, isLive)
	if err != nil {
		t.Fatalf("SweepTemporary: %v", err)
	}
	slices.Sort(deleted)
	want := []string{"dead-child", "dead-root"}
	if !slices.Equal(deleted, want) {
		t.Fatalf("deleted = %v, want %v", deleted, want)
	}

	for _, keep := range []string{liveRoot.FilePath(), liveChild.FilePath(), perm.FilePath()} {
		if _, err := os.Stat(keep); err != nil {
			t.Errorf("expected %s to remain, stat err = %v", filepath.Base(keep), err)
		}
	}
	for _, gone := range []string{deadRoot.FilePath(), deadChild.FilePath()} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("expected %s to be swept, stat err = %v", filepath.Base(gone), err)
		}
	}
}

func TestRecorderRotateInheritsTemporaryAndTracksWrittenIDs(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	hash := session.ProjectHash(dir)

	rec := session.NewRecorderWithConfig(dir, "orig-temp", hash, "main", session.RecorderConfig{Temporary: true})
	rec.RecordUserMessage("before clear")
	origPath := rec.FilePath()

	rec.Rotate()
	rec.RecordUserMessage("after clear")
	rotatedID := rec.SessionID()
	rotatedPath := rec.FilePath()

	loaded, err := session.LoadSession(rotatedPath)
	if err != nil {
		t.Fatalf("LoadSession rotated: %v", err)
	}
	if !loaded.Temporary {
		t.Fatal("rotated record did not inherit Temporary=true")
	}

	written := rec.WrittenIDs()
	if !slices.Contains(written, "orig-temp") || !slices.Contains(written, rotatedID) {
		t.Fatalf("WrittenIDs = %v, want both orig-temp and %s", written, rotatedID)
	}

	// Deleting using WrittenIDs removes both original and rotated files.
	removed, err := session.DeleteTemporaryTree(dir, written)
	if err != nil || removed != 2 {
		t.Fatalf("DeleteTemporaryTree = (%d, %v), want (2, nil)", removed, err)
	}
	for _, p := range []string{origPath, rotatedPath} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("expected %s deleted", filepath.Base(p))
		}
	}
}

func TestSetTemporaryForChildren(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	hash := session.ProjectHash(dir)

	root := session.NewRecorderWithConfig(dir, "root-keep", hash, "main", session.RecorderConfig{Temporary: true})
	root.RecordUserMessage("hi")
	child := session.NewRecorderWithConfig(dir, "child-keep", hash, "subagent", session.RecorderConfig{
		ParentSessionID: "root-keep",
		Temporary:       true,
	})
	child.RecordUserMessage("work")

	if err := root.SetTemporary(false); err != nil {
		t.Fatalf("root.SetTemporary(false): %v", err)
	}
	n, err := session.SetTemporaryForChildren(dir, "root-keep", false)
	if err != nil || n != 1 {
		t.Fatalf("SetTemporaryForChildren = (%d, %v), want (1, nil)", n, err)
	}

	loadedChild, err := session.LoadSession(child.FilePath())
	if err != nil {
		t.Fatalf("LoadSession child: %v", err)
	}
	if loadedChild.Temporary {
		t.Fatal("child still Temporary=true after SetTemporaryForChildren(false)")
	}
}

func TestSelectorSkipsArchivedAndTempOnLatestAndIndexButFindsArchivedByID(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	hash := session.ProjectHash(dir)

	r1 := session.NewRecorder(dir, "11111111-1111-4111-8111-111111111111", hash, "main")
	r1.RecordUserMessage("visible one")

	r2 := session.NewRecorder(dir, "22222222-2222-4222-8222-222222222222", hash, "main")
	r2.RecordUserMessage("archived two")
	if err := r2.SetArchived(true); err != nil {
		t.Fatalf("SetArchived: %v", err)
	}

	r3 := session.NewRecorderWithConfig(dir, "33333333-3333-4333-8333-333333333333", hash, "main", session.RecorderConfig{Temporary: true})
	r3.RecordUserMessage("temp three")

	sel := session.NewSelector(dir, "")

	// latest skips archived and temp -> picks r1.
	res, err := sel.ResolveSession(session.ResumeLatest)
	if err != nil {
		t.Fatalf("ResolveSession(latest): %v", err)
	}
	if res.Record.SessionID != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("latest = %s, want r1", res.Record.SessionID)
	}

	// Numeric index 2 must fail because only 1 visible chat exists.
	if _, err := sel.Find("2"); err == nil {
		t.Fatal("Find(2) succeeded, want error because archived/temp are excluded from indices")
	}

	// Exact UUID finds archived chat r2.
	info, err := sel.Find("22222222-2222-4222-8222-222222222222")
	if err != nil {
		t.Fatalf("Find(archived UUID): %v", err)
	}
	if !info.Archived {
		t.Fatal("expected info.Archived = true")
	}

	// Exact UUID refuses non-live temp chat r3.
	if _, err := sel.Find("33333333-3333-4333-8333-333333333333"); err == nil {
		t.Fatal("Find(temp UUID) succeeded, want error")
	}
}
