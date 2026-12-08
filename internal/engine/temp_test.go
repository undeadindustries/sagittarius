package engine

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/storage"
)

func setupTestEngineHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("TEST_LOCAL_KEY", "secret")

	globalSagDir := filepath.Join(home, ".sagittarius")
	if err := os.MkdirAll(globalSagDir, 0o700); err != nil {
		t.Fatal(err)
	}
	settingsJSON := `{
  "providers": {
    "active": "local",
    "custom": {
      "local": {
        "displayName": "Local",
        "baseUrl": "http://127.0.0.1:9999/v1",
        "apiKeyEnvVar": "TEST_LOCAL_KEY",
        "wireFormat": "openai-chat",
        "defaultModel": "qwen3-coder"
      }
    }
  }
}`
	if err := os.WriteFile(filepath.Join(globalSagDir, "settings.json"), []byte(settingsJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestTemporarySessionCloseDeletesTreeAndSnapshots(t *testing.T) {
	setupTestEngineHome(t)
	root := t.TempDir()
	sessID := "temp-engine-close-1"

	sess, err := OpenSession(context.Background(), Options{
		Root:      root,
		SessionID: sessID,
		Temporary: true,
	})
	if err != nil {
		t.Fatalf("OpenSession(temp): %v", err)
	}
	if !sess.Runner.Temporary() {
		t.Fatal("expected sess.Runner.Temporary() == true")
	}

	// Simulate user message, child subagent record, and file snapshot.
	sess.recorder.RecordUserMessage("throwaway question")
	chatsDir := sess.recorder.ChatsDir()
	mainPath := sess.recorder.FilePath()

	childRec := session.NewRecorderWithConfig(chatsDir, "temp-engine-child-1", session.ProjectHash(root), "subagent", session.RecorderConfig{
		ParentSessionID: sessID,
		Temporary:       true,
	})
	childRec.RecordUserMessage("child work")
	childPath := childRec.FilePath()

	target := filepath.Join(sess.Root, "edit.txt")
	if err := os.WriteFile(target, []byte("before\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sess.snapMgr.CaptureWrite(target)
	if err := os.WriteFile(target, []byte("after\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sess.snapMgr.CommitWrite(target, "write_file", "")
	snapPath := sess.snapMgr.IndexPath()

	if _, err := os.Stat(snapPath); err != nil {
		t.Fatalf("expected snapshot index at %s: %v", snapPath, err)
	}

	if err := sess.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	for _, p := range []string{mainPath, childPath, snapPath} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("expected %s deleted after temp Close, stat err = %v", filepath.Base(p), err)
		}
	}
}

func TestPermanentSessionCloseKeepsFilesAndSnapshots(t *testing.T) {
	setupTestEngineHome(t)
	root := t.TempDir()
	sessID := "perm-engine-close-1"

	sess, err := OpenSession(context.Background(), Options{
		Root:      root,
		SessionID: sessID,
		Temporary: false,
	})
	if err != nil {
		t.Fatalf("OpenSession(perm): %v", err)
	}
	sess.recorder.RecordUserMessage("keep this")
	mainPath := sess.recorder.FilePath()

	target := filepath.Join(sess.Root, "keep.txt")
	sess.snapMgr.CaptureWrite(target)
	if err := os.WriteFile(target, []byte("v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sess.snapMgr.CommitWrite(target, "write_file", "")
	snapPath := sess.snapMgr.IndexPath()

	if err := sess.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	for _, p := range []string{mainPath, snapPath} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("expected permanent file %s to remain after Close: %v", filepath.Base(p), err)
		}
	}
}

func TestOpenSessionRejectsTemporaryWithResume(t *testing.T) {
	setupTestEngineHome(t)
	root := t.TempDir()

	_, err := OpenSession(context.Background(), Options{
		Root:      root,
		SessionID: "bad-combo",
		Temporary: true,
		Resume:    "latest",
	})
	if err == nil {
		t.Fatal("expected error when combining Temporary with Resume")
	}
}

func TestSweepTemporaryForProjectRespectsLivenessLock(t *testing.T) {
	setupTestEngineHome(t)
	root := t.TempDir()
	canonical, err := storage.CanonicalRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	chatsDir, err := session.ChatsDir(canonical)
	if err != nil {
		t.Fatal(err)
	}
	tmpDir, err := storage.ProjectTmpDir(canonical)
	if err != nil {
		t.Fatal(err)
	}

	liveRec := session.NewRecorderWithConfig(chatsDir, "sweep-live", session.ProjectHash(canonical), "main", session.RecorderConfig{Temporary: true})
	liveRec.RecordUserMessage("still running")
	release := session.Acquire(tmpDir, session.LivenessInfo{SessionID: "sweep-live"})
	if release == nil {
		t.Fatal("failed to acquire liveness lock")
	}
	defer release()

	deadRec := session.NewRecorderWithConfig(chatsDir, "sweep-dead", session.ProjectHash(canonical), "main", session.RecorderConfig{Temporary: true})
	deadRec.RecordUserMessage("crashed earlier")

	swept, err := SweepTemporaryForProject(canonical, nil)
	if err != nil {
		t.Fatalf("SweepTemporaryForProject: %v", err)
	}
	if swept != 1 {
		t.Fatalf("swept = %d, want 1", swept)
	}
	if _, err := os.Stat(liveRec.FilePath()); err != nil {
		t.Errorf("live temporary session should not have been swept: %v", err)
	}
	if _, err := os.Stat(deadRec.FilePath()); !os.IsNotExist(err) {
		t.Errorf("dead temporary session should have been swept, stat err = %v", err)
	}
}
