package agent

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/storage"
)

func TestApplyScopedSetting_PathMigrationRollbackOnConflict(t *testing.T) {
	t.Run("globalDir rolls back moved files, home.json, and loader path on mid-flight version conflict", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("SAGITTARIUS_HOME", home)
		t.Setenv(config.GlobalDirEnvOverride, "")

		canonical := filepath.Join(home, config.SagittariusDir)
		agentDir := filepath.Join(home, ".agent")
		if err := os.MkdirAll(filepath.Join(canonical, "skills", "s1"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(canonical, "settings.json"), []byte(`{"ui":{"theme":"default"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(canonical, "skills", "s1", "SKILL.md"), []byte("skill-content"), 0o600); err != nil {
			t.Fatal(err)
		}

		reg, err := config.NewStoreRegistry(nil)
		if err != nil {
			t.Fatalf("NewStoreRegistry: %v", err)
		}
		docs, release, err := reg.OpenDocuments("")
		if err != nil {
			t.Fatalf("OpenDocuments: %v", err)
		}
		defer release()

		startVer := docs.GlobalVersion()
		origGlobalPath := docs.GlobalPath()

		hookRan := false
		afterPathMigrateHookForTesting = func() {
			hookRan = true
			// Confirm MigrateGlobalDir genuinely moved files and wrote home.json before conflict.
			if _, statErr := os.Stat(filepath.Join(agentDir, "skills", "s1", "SKILL.md")); statErr != nil {
				t.Errorf("expected skill to be in %s before conflict: %v", agentDir, statErr)
			}
			if _, statErr := os.Stat(filepath.Join(canonical, config.HomePointerFileName)); statErr != nil {
				t.Errorf("expected home.json to exist before conflict: %v", statErr)
			}
			// Advance GlobalStore version concurrently so MutateGlobalIfVersion(startVer) fails.
			if _, _, mErr := reg.Global().Mutate(0, func(s *config.Settings) error {
				return s.SetUITheme("greyscale")
			}); mErr != nil {
				t.Errorf("concurrent global mutate: %v", mErr)
			}
		}
		t.Cleanup(func() { afterPathMigrateHookForTesting = nil })

		_, err = ApplyScopedSettingWithResult(t.Context(), docs, config.ScopeGlobal, startVer, config.GlobalDirSettingKey, "~/.agent")
		if !errors.Is(err, config.ErrSettingsConflict) {
			t.Fatalf("expected ErrSettingsConflict, got %v", err)
		}
		if !hookRan {
			t.Fatal("expected mid-flight hook to execute")
		}

		// Verify full rollback: files back in canonical, no home.json, no ~/.agent, loader path restored, concurrent write preserved.
		if _, err := os.Lstat(filepath.Join(canonical, config.HomePointerFileName)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("expected home.json to be rolled back, got err=%v", err)
		}
		if _, err := os.Lstat(agentDir); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("expected %s to be removed on rollback, got err=%v", agentDir, err)
		}
		gotSkill, err := os.ReadFile(filepath.Join(canonical, "skills", "s1", "SKILL.md"))
		if err != nil || string(gotSkill) != "skill-content" {
			t.Fatalf("canonical skill after rollback = (%q, %v)", gotSkill, err)
		}
		if docs.GlobalPath() != origGlobalPath {
			t.Fatalf("docs.GlobalPath() = %q, want restored %q", docs.GlobalPath(), origGlobalPath)
		}
		rawSettings, err := os.ReadFile(filepath.Join(canonical, "settings.json"))
		if err != nil {
			t.Fatalf("read canonical settings.json: %v", err)
		}
		if !strings.Contains(string(rawSettings), "greyscale") || strings.Contains(string(rawSettings), ".agent") {
			t.Fatalf("unexpected canonical settings.json after rollback: %s", string(rawSettings))
		}
	})

	t.Run("global projectDir rolls back active and registered project directories on mid-flight conflict", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("SAGITTARIUS_HOME", home)
		t.Setenv(config.GlobalDirEnvOverride, "")

		repoA := t.TempDir()
		repoB := t.TempDir()
		for _, repo := range []string{repoA, repoB} {
			if err := os.MkdirAll(filepath.Join(repo, ".sagittarius"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(repo, ".sagittarius", "MEMORY.md"), []byte("memo"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := storage.ProjectSlug(repo); err != nil {
				t.Fatalf("register project %s: %v", repo, err)
			}
		}

		reg, err := config.NewStoreRegistry(nil)
		if err != nil {
			t.Fatalf("NewStoreRegistry: %v", err)
		}
		docs, release, err := reg.OpenDocuments(repoA)
		if err != nil {
			t.Fatalf("OpenDocuments: %v", err)
		}
		defer release()

		startVer := docs.GlobalVersion()
		afterPathMigrateHookForTesting = func() {
			// Both repos have already migrated to .agent on disk before MutateGlobalIfVersion runs.
			for _, repo := range []string{repoA, repoB} {
				if _, statErr := os.Stat(filepath.Join(repo, ".agent", "MEMORY.md")); statErr != nil {
					t.Errorf("expected %s/.agent/MEMORY.md before conflict: %v", repo, statErr)
				}
			}
			_, _, _ = reg.Global().Mutate(0, func(s *config.Settings) error {
				return s.SetUITheme("greyscale")
			})
		}
		t.Cleanup(func() { afterPathMigrateHookForTesting = nil })

		_, err = ApplyScopedSettingWithResult(t.Context(), docs, config.ScopeGlobal, startVer, config.ProjectDirSettingKey, ".agent")
		if !errors.Is(err, config.ErrSettingsConflict) {
			t.Fatalf("expected ErrSettingsConflict, got %v", err)
		}

		for _, repo := range []string{repoA, repoB} {
			if _, err := os.Lstat(filepath.Join(repo, ".agent")); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("expected %s/.agent to be rolled back, got err=%v", repo, err)
			}
			got, err := os.ReadFile(filepath.Join(repo, ".sagittarius", "MEMORY.md"))
			if err != nil || string(got) != "memo" {
				t.Fatalf("restored %s/.sagittarius/MEMORY.md = (%q, %v)", repo, got, err)
			}
		}
		if docs.ProjectDirName() != config.SagittariusDir {
			t.Fatalf("docs.ProjectDirName() = %q, want %q", docs.ProjectDirName(), config.SagittariusDir)
		}
	})

	t.Run("project-scoped projectDir rolls back project directory on mid-flight project version conflict", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("SAGITTARIUS_HOME", home)
		t.Setenv(config.GlobalDirEnvOverride, "")

		repo := t.TempDir()
		if err := os.MkdirAll(filepath.Join(repo, ".sagittarius"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, ".sagittarius", "settings.json"), []byte(`{"sagittarius":{"defaultMode":"ask"}}`), 0o600); err != nil {
			t.Fatal(err)
		}

		reg, err := config.NewStoreRegistry(nil)
		if err != nil {
			t.Fatalf("NewStoreRegistry: %v", err)
		}
		docs, release, err := reg.OpenDocuments(repo)
		if err != nil {
			t.Fatalf("OpenDocuments: %v", err)
		}
		defer release()

		docs2, release2, err := reg.OpenDocuments(repo)
		if err != nil {
			t.Fatalf("OpenDocuments(2): %v", err)
		}
		defer release2()

		startProjVer := docs.ProjectVersion()
		afterPathMigrateHookForTesting = func() {
			if _, statErr := os.Stat(filepath.Join(repo, ".agent", "settings.json")); statErr != nil {
				t.Errorf("expected %s/.agent/settings.json before conflict: %v", repo, statErr)
			}
			// Advance ProjectStore version via docs2 (temporarily writing to .sagittarius is fine; version bumps in memory).
			_ = docs2.MutateProject(func(p, _ *config.Settings) error {
				if p.Sagittarius == nil {
					p.Sagittarius = &config.SagittariusSettings{}
				}
				p.Sagittarius.DefaultMode = "plan"
				return nil
			})
			// Remove the file docs2 wrote at .sagittarius/settings.json so rollback from .agent -> .sagittarius has no conflict.
			_ = os.RemoveAll(filepath.Join(repo, ".sagittarius"))
		}
		t.Cleanup(func() { afterPathMigrateHookForTesting = nil })

		_, err = ApplyScopedSettingWithResult(t.Context(), docs, config.ScopeProject, startProjVer, config.ProjectDirSettingKey, ".agent")
		if !errors.Is(err, config.ErrSettingsConflict) {
			t.Fatalf("expected ErrSettingsConflict, got %v", err)
		}

		if _, err := os.Lstat(filepath.Join(repo, ".agent")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("expected %s/.agent to be rolled back, got err=%v", repo, err)
		}
		got, err := os.ReadFile(filepath.Join(repo, ".sagittarius", "settings.json"))
		if err != nil || !strings.Contains(string(got), "ask") {
			t.Fatalf("restored .sagittarius/settings.json = (%q, %v)", got, err)
		}
		gSnap, _ := reg.Global().Snapshot()
		if _, hasOverride := gSnap.ProjectDirOverride(docs.WorkspaceKey()); hasOverride {
			t.Fatal("expected no projectDirOverride committed in GlobalStore after conflict")
		}
	})
}
