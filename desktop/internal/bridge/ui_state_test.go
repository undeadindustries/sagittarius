package bridge

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestUIStateRoundTripAndNormalization(t *testing.T) {
	home := t.TempDir()
	t.Setenv(sagittariusHomeEnv, home)

	svc := New(LaunchFlags{}, "test")

	// Missing file returns an empty state, not an error.
	got := svc.loadUIState()
	if len(got.CollapsedProjects) != 0 {
		t.Fatalf("initial CollapsedProjects = %v, want empty", got.CollapsedProjects)
	}

	input := DesktopUIState{
		CollapsedProjects: []string{"/z/proj", "  ", "/a/proj", "/z/proj"},
		CollapsedHosts:    []string{"5090s", "local", " ", "5090s"},
	}
	if err := svc.SaveUIState(input); err != nil {
		t.Fatalf("SaveUIState: %v", err)
	}

	want := []string{"/a/proj", "/z/proj"}
	reloaded := svc.loadUIState()
	if !slices.Equal(reloaded.CollapsedProjects, want) {
		t.Fatalf("reloaded CollapsedProjects = %v, want %v", reloaded.CollapsedProjects, want)
	}
	if wantHosts := []string{"5090s", "local"}; !slices.Equal(reloaded.CollapsedHosts, wantHosts) {
		t.Fatalf("reloaded CollapsedHosts = %v, want %v", reloaded.CollapsedHosts, wantHosts)
	}

	info, err := os.Stat(filepath.Join(home, desktopUIStateFile))
	if err != nil {
		t.Fatalf("stat state file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != uiStateFilePerm {
		t.Fatalf("file perm = %o, want %o", perm, uiStateFilePerm)
	}
}
