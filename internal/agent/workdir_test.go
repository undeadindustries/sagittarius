package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
)

func TestWriteRequestDebugUsesRunnerWorkDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	processDir := t.TempDir()
	projectDir := t.TempDir()
	t.Chdir(processDir)

	gen := &fakeGenerator{
		batches: [][]provider.StreamResponse{{{TextDelta: "ok", Done: true}}},
	}
	runner, err := NewRunner(RunnerConfig{
		Generator: gen,
		Model:     "test-model",
		WorkDir:   projectDir,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	events, err := runner.RunTurn(testContext(t), "hello")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	drainEvents(t, events)

	hooks := &appHooks{app: &App{runner: runner}}
	outPath, err := hooks.WriteRequestDebug()
	if err != nil {
		t.Fatalf("WriteRequestDebug: %v", err)
	}
	if filepath.Dir(outPath) != runner.WorkDir() {
		t.Fatalf("WriteRequestDebug dir = %q, want runner workdir %q", filepath.Dir(outPath), runner.WorkDir())
	}
	if _, err := os.Stat(outPath); err != nil {
		t.Fatalf("stat %q: %v", outPath, err)
	}

	procEntries, err := os.ReadDir(processDir)
	if err != nil {
		t.Fatalf("ReadDir(processDir): %v", err)
	}
	if len(procEntries) != 0 {
		t.Fatalf("process cwd polluted with %d entries", len(procEntries))
	}
}

func TestCheckpointsUseRunnerWorkDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	processDir := t.TempDir()
	projectDir := t.TempDir()
	t.Chdir(processDir)

	gen := &fakeGenerator{
		batches: [][]provider.StreamResponse{{{TextDelta: "saved reply", Done: true}}},
	}
	runner, err := NewRunner(RunnerConfig{
		Generator: gen,
		Model:     "test-model",
		WorkDir:   projectDir,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	events, err := runner.RunTurn(testContext(t), "remember this")
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	drainEvents(t, events)

	hooks := &appHooks{app: &App{runner: runner}}
	savedPath, err := hooks.SaveCheckpoint("alpha", false)
	if err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}

	wantChats, err := session.ChatsDir(runner.WorkDir())
	if err != nil {
		t.Fatalf("ChatsDir(runner.WorkDir): %v", err)
	}
	wantDir := filepath.Join(wantChats, "checkpoints")
	if filepath.Dir(savedPath) != wantDir {
		t.Fatalf("checkpoint dir = %q, want %q", filepath.Dir(savedPath), wantDir)
	}

	wrongChats, err := session.ChatsDir(processDir)
	if err != nil {
		t.Fatalf("ChatsDir(processDir): %v", err)
	}
	if _, err := os.Stat(filepath.Join(wrongChats, "checkpoints")); !os.IsNotExist(err) {
		t.Fatalf("process cwd chats dir should not have checkpoints, stat err = %v", err)
	}
}

func TestAppHooksRejectMissingWorkspace(t *testing.T) {
	hooks := &appHooks{app: &App{runner: &Runner{}}}
	if _, err := hooks.projectRoot(); err == nil {
		t.Fatal("projectRoot() = nil error, want error when workDir is empty")
	}
	if _, err := hooks.checkpointsDir(); err == nil {
		t.Fatal("checkpointsDir() = nil error, want error when workDir is empty")
	}
	if _, err := hooks.WriteRequestDebug(); err == nil {
		t.Fatal("WriteRequestDebug() = nil error, want error when workDir is empty")
	}
}

func TestExplicitWorkDirValidation(t *testing.T) {
	cases := []struct {
		name    string
		workDir string
	}{
		{name: "empty", workDir: ""},
		{name: "whitespace", workDir: "   "},
		{name: "relative dot", workDir: "."},
		{name: "relative subpath", workDir: "sub/project"},
	}

	for _, tc := range cases {
		t.Run("NewRuntime/"+tc.name, func(t *testing.T) {
			_, err := NewRuntime(context.Background(), RuntimeConfig{
				WorkDir:  tc.workDir,
				Settings: &config.Settings{},
			})
			if err == nil {
				t.Fatalf("NewRuntime(%q) succeeded, want error", tc.workDir)
			}
		})

		t.Run("NewRunner/"+tc.name, func(t *testing.T) {
			_, err := NewRunner(RunnerConfig{
				Generator: &fakeGenerator{},
				Model:     "test-model",
				WorkDir:   tc.workDir,
			})
			if err == nil {
				t.Fatalf("NewRunner(%q) succeeded, want error", tc.workDir)
			}
		})

		t.Run("DiscoverSystemInstruction/"+tc.name, func(t *testing.T) {
			_, err := DiscoverSystemInstruction(tc.workDir)
			if err == nil {
				t.Fatalf("DiscoverSystemInstruction(%q) succeeded, want error", tc.workDir)
			}
		})

		t.Run("DiscoverMemoryFiles/"+tc.name, func(t *testing.T) {
			_, err := DiscoverMemoryFiles(tc.workDir)
			if err == nil {
				t.Fatalf("DiscoverMemoryFiles(%q) succeeded, want error", tc.workDir)
			}
		})
	}
}

func TestDiscoverSystemInstructionRelativeErrorMessage(t *testing.T) {
	_, err := DiscoverSystemInstruction("relative/repo")
	if err == nil || !strings.Contains(err.Error(), "absolute path") {
		t.Fatalf("DiscoverSystemInstruction relative error = %v, want absolute path message", err)
	}
}
