package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMigrateGlobalDirMovesPlansAndPreservesThirdPartyPlans(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv(GlobalDirEnvOverride, "")

	oldDir := filepath.Join(home, SagittariusDir)
	customDir := filepath.Join(home, ".agents")

	// Seed a Sagittarius plan in ~/.sagittarius/plans/myproj/a.md.
	if err := os.MkdirAll(filepath.Join(oldDir, "plans", "myproj"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldDir, "plans", "myproj", "a.md"), []byte("# Plan A"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Seed a third-party plan already present in ~/.agents/plans/external.md.
	if err := os.MkdirAll(filepath.Join(customDir, "plans"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customDir, "plans", "external.md"), []byte("# External"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Migrate ~/.sagittarius -> ~/.agents.
	if _, err := MigrateGlobalDir(customDir); err != nil {
		t.Fatalf("MigrateGlobalDir to custom: %v", err)
	}
	if raw, err := os.ReadFile(filepath.Join(customDir, "plans", "myproj", "a.md")); err != nil || string(raw) != "# Plan A" {
		t.Fatalf("expected migrated plan under customDir: err=%v raw=%q", err, string(raw))
	}

	// Migrate back ~/.agents -> ~/.sagittarius: Sagittarius's myproj/ moves back,
	// while the preexisting third-party external.md stays untouched in ~/.agents/plans/.
	if _, err := MigrateGlobalDir(""); err != nil {
		t.Fatalf("MigrateGlobalDir back to default: %v", err)
	}
	if raw, err := os.ReadFile(filepath.Join(oldDir, "plans", "myproj", "a.md")); err != nil || string(raw) != "# Plan A" {
		t.Fatalf("expected myproj plan moved back to default: err=%v raw=%q", err, string(raw))
	}
	if raw, err := os.ReadFile(filepath.Join(customDir, "plans", "external.md")); err != nil || string(raw) != "# External" {
		t.Fatalf("third-party file in ~/.agents/plans/ must remain untouched: err=%v raw=%q", err, string(raw))
	}
}

func TestMigrateProjectDirMovesFallbackPlans(t *testing.T) {
	wsRoot := t.TempDir()
	oldPlans := filepath.Join(wsRoot, SagittariusDir, "plans")
	if err := os.MkdirAll(oldPlans, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldPlans, "fallback.md"), []byte("# Fallback"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := MigrateProjectDir(wsRoot, SagittariusDir, ".agents", nil); err != nil {
		t.Fatalf("MigrateProjectDir: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(wsRoot, ".agents", "plans", "fallback.md"))
	if err != nil || string(raw) != "# Fallback" {
		t.Fatalf("expected fallback plan moved to .agents/plans: err=%v raw=%q", err, string(raw))
	}
}
