package engine_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/engine"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/storage"
)

type emptyCredentialStore struct{}

func (emptyCredentialStore) Get(context.Context, string) (string, error) { return "", nil }
func (emptyCredentialStore) Set(context.Context, string, string) error   { return nil }
func (emptyCredentialStore) Delete(context.Context, string) error        { return nil }
func (emptyCredentialStore) Available(context.Context) bool              { return true }

func withEmptyCredentials(t *testing.T) {
	t.Helper()
	t.Cleanup(credentials.LockTestGlobals())
	credentials.SetStoreFactoryForTesting(func(string) credentials.Store {
		return emptyCredentialStore{}
	})
	t.Cleanup(credentials.ResetForTesting)
}

func withoutEnv(t *testing.T, key string) {
	t.Helper()
	prev, had := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatalf("Unsetenv(%q): %v", key, err)
	}
	t.Cleanup(func() {
		if had {
			_ = os.Setenv(key, prev)
		}
	})
}

func TestOpenSessionValidation(t *testing.T) {
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	absRoot := t.TempDir()

	cases := []struct {
		name        string
		opts        engine.Options
		errContains string
	}{
		{
			name:        "empty root",
			opts:        engine.Options{SessionID: "s1"},
			errContains: "workspace root is required",
		},
		{
			name:        "relative root",
			opts:        engine.Options{Root: "rel/repo", SessionID: "s1"},
			errContains: "absolute path",
		},
		{
			name:        "empty session id",
			opts:        engine.Options{Root: absRoot},
			errContains: "session id is required",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sess, err := engine.OpenSession(context.Background(), tc.opts)
			if err == nil {
				_ = sess.Close()
				t.Fatalf("OpenSession(%+v) succeeded, want error containing %q", tc.opts, tc.errContains)
			}
			if !strings.Contains(err.Error(), tc.errContains) {
				t.Fatalf("OpenSession error = %q, want substring %q", err.Error(), tc.errContains)
			}
		})
	}
}

func TestNewSessionIDUnique(t *testing.T) {
	t.Parallel()
	seen := make(map[string]struct{}, 32)
	for range 32 {
		id := engine.NewSessionID()
		if id == "" {
			t.Fatal("NewSessionID returned empty string")
		}
		if _, dup := seen[id]; dup {
			t.Fatalf("duplicate NewSessionID %q", id)
		}
		seen[id] = struct{}{}
	}
}

func TestOpenSessionInteractiveAllowsMissingProviderAndIdempotentClose(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	withoutEnv(t, "GEMINI_API_KEY")
	withoutEnv(t, "GOOGLE_API_KEY")
	withEmptyCredentials(t)

	root := t.TempDir()
	sessID := engine.NewSessionID()

	sess, err := engine.OpenSession(context.Background(), engine.Options{
		Root:        root,
		SessionID:   sessID,
		Interactive: true,
	})
	if err != nil {
		t.Fatalf("OpenSession: %v", err)
	}

	if !agent.NeedsProviderSetup(context.Background(), sess.Docs.Merged()) {
		t.Fatal("expected setup to be needed with empty settings")
	}
	if sess.Runner.Model() != agent.PlaceholderModel() {
		t.Fatalf("model = %q, want placeholder %q", sess.Runner.Model(), agent.PlaceholderModel())
	}

	tmpDir, err := storage.ProjectTmpDir(sess.Root)
	if err != nil {
		t.Fatalf("ProjectTmpDir: %v", err)
	}
	if st, _ := session.Probe(tmpDir, sessID); st != session.ProbeLive {
		t.Fatalf("Probe while open = %v, want ProbeLive", st)
	}

	// Close must be safe to call twice and must release the liveness lock.
	if err := sess.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := sess.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	var nilSess *engine.Session
	if err := nilSess.Close(); err != nil {
		t.Fatalf("nil Close: %v", err)
	}

	if st, _ := session.Probe(tmpDir, sessID); st != session.ProbeFree {
		t.Fatalf("Probe after Close = %v, want ProbeFree", st)
	}
}

func TestOpenSessionResumeUsesResumedSessionID(t *testing.T) {
	home := t.TempDir()
	project := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	withoutEnv(t, "GEMINI_API_KEY")
	withoutEnv(t, "GOOGLE_API_KEY")
	withEmptyCredentials(t)

	resumedID := "resumed-session-abc12345"
	chatsDir, err := session.ChatsDir(project)
	if err != nil {
		t.Fatalf("ChatsDir: %v", err)
	}
	rec := session.NewRecorder(chatsDir, resumedID, session.ProjectHash(project), "main")
	rec.RecordUserMessage("hello from prior session")

	sess, err := engine.OpenSession(context.Background(), engine.Options{
		Root:        project,
		SessionID:   engine.NewSessionID(),
		Interactive: true,
		Resume:      session.ResumeLatest,
	})
	if err != nil {
		t.Fatalf("OpenSession(resume): %v", err)
	}
	defer func() { _ = sess.Close() }()

	if sess.SessionID != resumedID {
		t.Fatalf("SessionID = %q, want resumed %q", sess.SessionID, resumedID)
	}
	if !sess.Runner.SnapshotEnabled() {
		t.Fatal("expected snapshots enabled for resumed session")
	}
}

func TestOpenSessionPreservesProjectPinsAndRespectsCLIModel(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("GEMINI_API_KEY", "test-gem-key")
	t.Setenv("ANTHROPIC_API_KEY", "test-anth-key")
	withEmptyCredentials(t)

	projDir := t.TempDir()
	globalSettings := `{
  "providers": {
    "active": "gemini-apikey",
    "gemini-apikey": {
      "model": "gemini-4-carbon",
      "activeModels": ["gemini-4-carbon", "gemini-4-argon"]
    },
    "custom": {
      "anthropic": {
        "displayName": "Anthropic",
        "baseUrl": "https://api.anthropic.com/v1/messages",
        "apiKeyEnvVar": "ANTHROPIC_API_KEY",
        "wireFormat": "anthropic",
        "defaultModel": "claude-opus-5-5"
      }
    },
    "anthropic": {
      "model": "claude-opus-5-5",
      "activeModels": ["claude-opus-5-5", "claude-sonnet-4-6"]
    }
  }
}`
	globalSagDir := filepath.Join(home, ".sagittarius")
	if err := os.MkdirAll(globalSagDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(globalSagDir, "settings.json"), []byte(globalSettings), 0o600); err != nil {
		t.Fatal(err)
	}

	projSagDir := filepath.Join(projDir, ".sagittarius")
	if err := os.MkdirAll(projSagDir, 0o700); err != nil {
		t.Fatal(err)
	}
	projSettings := `{
  "sagittarius": {
    "modes": {
      "plan": { "provider": "anthropic", "model": "claude-sonnet-4-6" },
      "ask": { "provider": "gemini-apikey", "model": "gemini-4-argon" }
    }
  }
}`
	if err := os.WriteFile(filepath.Join(projSagDir, "settings.json"), []byte(projSettings), 0o600); err != nil {
		t.Fatal(err)
	}

	planMode := modes.ModePlan
	sess, err := engine.OpenSession(context.Background(), engine.Options{
		Root:          projDir,
		SessionID:     engine.NewSessionID(),
		ModelOverride: "gemini-4-argon",
		ModeOverride:  &planMode,
	})
	if err != nil {
		t.Fatalf("OpenSession(-m gemini-4-argon --mode plan): %v", err)
	}
	_ = sess.Close()

	if got := sess.Runner.ActiveProviderID(); got != string(config.BuiltInGeminiAPIKey) {
		t.Fatalf("ActiveProviderID = %q, want gemini-apikey", got)
	}
	if got := sess.Runner.Model(); got != "gemini-4-argon" {
		t.Fatalf("Model = %q, want gemini-4-argon", got)
	}
	if sess.Docs.Project.Sagittarius.Modes.Plan.Model != "claude-sonnet-4-6" {
		t.Fatalf("startup pruning destroyed valid project plan pin: %+v", sess.Docs.Project.Sagittarius.Modes.Plan)
	}
	if sess.Docs.Project.Sagittarius.Modes.Ask.Model != "gemini-4-argon" {
		t.Fatalf("startup pruning destroyed valid project ask pin: %+v", sess.Docs.Project.Sagittarius.Modes.Ask)
	}
}

func TestResolveCLIModelOverride(t *testing.T) {
	t.Parallel()

	s := &config.Settings{
		Providers: &config.ProvidersSettings{
			Active: string(config.BuiltInGeminiAPIKey),
			GeminiAPIKey: &config.ProviderInstanceConfig{
				ActiveModels: []string{"gemini-4-carbon"},
			},
			Custom: map[string]config.CustomProviderDefinition{
				"anthropic":  {BaseURL: "https://api.anthropic.com/v1/messages", WireFormat: config.WireFormatAnthropic, DefaultModel: "claude-opus-5-5"},
				"openrouter": {BaseURL: "https://openrouter.ai/api/v1/chat/completions", WireFormat: config.WireFormatOpenAIChat, DefaultModel: "anthropic/claude-opus-5.5"},
			},
			Extra: map[string]json.RawMessage{
				"anthropic":  json.RawMessage(`{"activeModels":["claude-opus-5-5","claude-sonnet-4-6"]}`),
				"openrouter": json.RawMessage(`{"activeModels":["anthropic/claude-opus-5.5","qwen/qwen3-coder"]}`),
			},
		},
	}

	cases := []struct {
		name     string
		base     string
		raw      string
		wantProv string
		wantMod  string
	}{
		{"plain model stays on base", "gemini-apikey", "gemini-4-argon", "gemini-apikey", "gemini-4-argon"},
		{"qualified provider/model routes to anthropic", "gemini-apikey", "anthropic/claude-opus-5-5", "anthropic", "claude-opus-5-5"},
		{"gemini display alias routes to gemini-apikey", "anthropic", "gemini/gemini-4-carbon", "gemini-apikey", "gemini-4-carbon"},
		{"openrouter slash model stays on openrouter", "openrouter", "anthropic/claude-opus-5.5", "openrouter", "anthropic/claude-opus-5.5"},
		{"unlisted openrouter slash model stays on openrouter", "openrouter", "deepseek/deepseek-v4", "openrouter", "deepseek/deepseek-v4"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotProv, gotMod := engine.ResolveCLIModelOverride(s, tc.base, tc.raw)
			if gotProv != tc.wantProv || gotMod != tc.wantMod {
				t.Fatalf("ResolveCLIModelOverride(%q, %q) = (%q, %q), want (%q, %q)",
					tc.base, tc.raw, gotProv, gotMod, tc.wantProv, tc.wantMod)
			}
		})
	}
}

// TestOpenSessionPartialFailureReleasesRuntimeAndLivenessLock verifies that
// failures both at provider resolution/generation and after runtime or
// liveness acquisition leave zero held locks or leaked resources.
func TestOpenSessionPartialFailureReleasesRuntimeAndLivenessLock(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("BROKEN_API_KEY", "test-key")
	withEmptyCredentials(t)

	root := t.TempDir()
	globalSagDir := filepath.Join(home, ".sagittarius")
	if err := os.MkdirAll(globalSagDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Case 1: Broken provider configuration (unknown active provider and custom
	// provider missing baseUrl) fails cleanly with no liveness lock left behind.
	brokenProviderSettings := `{
  "providers": {
    "active": "broken",
    "custom": {
      "broken": {
        "displayName": "Broken Local",
        "baseUrl": "",
        "apiKeyEnvVar": "BROKEN_API_KEY",
        "wireFormat": "openai-chat",
        "defaultModel": "qwen3-coder"
      }
    }
  }
}`
	if err := os.WriteFile(filepath.Join(globalSagDir, "settings.json"), []byte(brokenProviderSettings), 0o600); err != nil {
		t.Fatal(err)
	}

	sessID := "partial-failure-lock-check"
	sess, err := engine.OpenSession(context.Background(), engine.Options{
		Root:       root,
		SessionID:  sessID,
		LogVerbose: true,
	})
	if err == nil {
		_ = sess.Close()
		t.Fatal("OpenSession with broken provider baseUrl succeeded, want error")
	}

	tmpDir, err := storage.ProjectTmpDir(root)
	if err != nil {
		t.Fatalf("ProjectTmpDir: %v", err)
	}
	if st, _ := session.Probe(tmpDir, sessID); st != session.ProbeFree {
		t.Fatalf("liveness lock leaked after partial failure: Probe = %v, want ProbeFree", st)
	}

	// Case 2: Valid provider, missing resume session fails after NewRuntime;
	// liveness lock for the session id must still be ProbeFree.
	validSettings := `{
  "providers": {
    "active": "broken",
    "custom": {
      "broken": {
        "displayName": "Valid Local",
        "baseUrl": "http://127.0.0.1:9999/v1",
        "apiKeyEnvVar": "BROKEN_API_KEY",
        "wireFormat": "openai-chat",
        "defaultModel": "qwen3-coder"
      }
    }
  }
}`
	if err := os.WriteFile(filepath.Join(globalSagDir, "settings.json"), []byte(validSettings), 0o600); err != nil {
		t.Fatal(err)
	}

	sessID2 := "partial-failure-missing-resume"
	sess2, err := engine.OpenSession(context.Background(), engine.Options{
		Root:      root,
		SessionID: sessID2,
		Resume:    "nonexistent-session-id",
	})
	if err == nil {
		_ = sess2.Close()
		t.Fatal("OpenSession with nonexistent resume succeeded, want error")
	}
	if st, _ := session.Probe(tmpDir, sessID2); st != session.ProbeFree {
		t.Fatalf("liveness lock leaked after resume failure: Probe = %v, want ProbeFree", st)
	}
}
