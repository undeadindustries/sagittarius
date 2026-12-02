package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/storage"
)

func TestOpenSessionPostLockRunnerFailureReleasesLivenessAndRuntime(t *testing.T) {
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

	root := t.TempDir()
	sessID := "post-lock-failure-sess"
	tmpDir, err := storage.ProjectTmpDir(root)
	if err != nil {
		t.Fatalf("ProjectTmpDir: %v", err)
	}

	sawLiveDuringInit := false
	prevNewRunner := newRunner
	newRunner = func(cfg agent.RunnerConfig) (*agent.Runner, error) {
		if st, _ := session.Probe(tmpDir, sessID); st == session.ProbeLive {
			sawLiveDuringInit = true
		}
		return nil, errors.New("boom: simulated runner constructor failure")
	}
	t.Cleanup(func() { newRunner = prevNewRunner })

	sess, err := OpenSession(context.Background(), Options{
		Root:       root,
		SessionID:  sessID,
		LogVerbose: true,
	})
	if err == nil {
		_ = sess.Close()
		t.Fatal("OpenSession succeeded, want simulated runner failure")
	}
	if !sawLiveDuringInit {
		t.Fatal("expected liveness lock to be held when newRunner was invoked")
	}
	if st, _ := session.Probe(tmpDir, sessID); st != session.ProbeFree {
		t.Fatalf("liveness lock leaked after newRunner failure: Probe = %v, want ProbeFree", st)
	}
}
