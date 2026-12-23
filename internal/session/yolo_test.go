package session_test

import (
	"testing"

	"github.com/undeadindustries/sagittarius/internal/session"
)

func TestYoloPersistsAndUpdatesAcrossMetadataWrites(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	hash := session.ProjectHash(dir)
	rec := session.NewRecorder(dir, "yolo-persist-test", hash, "main")
	rec.RecordUserMessage("hello")

	if err := rec.SetYolo(true); err != nil {
		t.Fatalf("SetYolo(true): %v", err)
	}
	if err := rec.SetSummary("unrelated metadata update"); err != nil {
		t.Fatalf("SetSummary: %v", err)
	}

	loaded, err := session.LoadSession(rec.FilePath())
	if err != nil {
		t.Fatalf("LoadSession after enable: %v", err)
	}
	if loaded.Yolo == nil || !*loaded.Yolo {
		t.Fatalf("loaded.Yolo = %v, want true", loaded.Yolo)
	}

	if err := rec.SetYolo(false); err != nil {
		t.Fatalf("SetYolo(false): %v", err)
	}
	loaded, err = session.LoadSession(rec.FilePath())
	if err != nil {
		t.Fatalf("LoadSession after disable: %v", err)
	}
	if loaded.Yolo == nil || *loaded.Yolo {
		t.Fatalf("loaded.Yolo = %v, want false", loaded.Yolo)
	}
}
