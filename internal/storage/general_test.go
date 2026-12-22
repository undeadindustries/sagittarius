package storage

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGeneralWorkspaceRootAndMatching(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	expectedRaw := filepath.Join(home, ".sagittarius", generalDirName)
	// IsGeneralWorkspace must not create the directory as a side effect.
	if !IsGeneralWorkspace(expectedRaw) {
		t.Fatalf("IsGeneralWorkspace(%q) = false before creation, want true", expectedRaw)
	}
	if _, err := os.Stat(expectedRaw); !os.IsNotExist(err) {
		t.Fatalf("IsGeneralWorkspace unexpectedly created directory: err=%v", err)
	}

	root, err := GeneralWorkspaceRoot()
	if err != nil {
		t.Fatalf("GeneralWorkspaceRoot: %v", err)
	}
	info, err := os.Stat(root)
	if err != nil {
		t.Fatalf("Stat(%q): %v", root, err)
	}
	if !info.IsDir() {
		t.Fatalf("%q is not a directory", root)
	}
	if !IsGeneralWorkspace(root) {
		t.Fatalf("IsGeneralWorkspace(%q) = false, want true", root)
	}
	if IsGeneralWorkspace(home) || IsGeneralWorkspace("") || IsGeneralWorkspace("ssh://dev/srv/app") {
		t.Fatal("IsGeneralWorkspace falsely matched non-general path")
	}

	// Regression: deleting ~/.sagittarius/general under a symlinked home must
	// still match the previously canonicalized path without recreating the dir.
	realHome := t.TempDir()
	linkParent := t.TempDir()
	linkHome := filepath.Join(linkParent, "home-link")
	if err := os.Symlink(realHome, linkHome); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	t.Setenv("SAGITTARIUS_HOME", linkHome)
	canonGeneral, err := GeneralWorkspaceRoot()
	if err != nil {
		t.Fatalf("GeneralWorkspaceRoot(symlink): %v", err)
	}
	if err := os.Remove(canonGeneral); err != nil {
		t.Fatalf("Remove(%q): %v", canonGeneral, err)
	}
	if !IsGeneralWorkspace(canonGeneral) {
		t.Fatalf("IsGeneralWorkspace(%q) = false after leaf deletion under symlinked home, want true", canonGeneral)
	}
}
