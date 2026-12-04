package storage_test

import (
	"path/filepath"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/storage"
)

func TestWorkspaceIdentityAndSlugs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	t.Run("parse_and_key", func(t *testing.T) {
		ws, err := storage.ParseWorkspace("ssh://dgx-spark//home/rob/src/app/../app/")
		if err != nil {
			t.Fatalf("ParseWorkspace: %v", err)
		}
		if !ws.IsRemote() || ws.HostID != "dgx-spark" || ws.Root != "/home/rob/src/app" {
			t.Fatalf("unexpected workspace: %+v", ws)
		}
		if got, want := ws.Key(), "ssh://dgx-spark/home/rob/src/app"; got != want {
			t.Fatalf("Key() = %q, want %q", got, want)
		}
		if got, want := ws.Display(), "dgx-spark:/home/rob/src/app"; got != want {
			t.Fatalf("Display() = %q, want %q", got, want)
		}
	})

	t.Run("invalid_remote_keys_rejected", func(t *testing.T) {
		for _, bad := range []string{
			"",
			"relative/path",
			"ssh://",
			"ssh:///home/rob",
			"ssh://bad..host/home/rob",
			"ssh://bad space/home/rob",
		} {
			if _, err := storage.ParseWorkspace(bad); err == nil {
				t.Errorf("ParseWorkspace(%q) succeeded, want error", bad)
			}
		}
	})

	t.Run("local_and_remote_same_path_never_collide", func(t *testing.T) {
		localDir := filepath.Join(t.TempDir(), "app")
		localSlug, err := storage.ProjectSlug(localDir)
		if err != nil {
			t.Fatalf("ProjectSlug local: %v", err)
		}
		remoteKey := "ssh://devbox" + filepath.ToSlash(localDir)
		remoteSlug, err := storage.ProjectSlug(remoteKey)
		if err != nil {
			t.Fatalf("ProjectSlug remote: %v", err)
		}
		if localSlug == remoteSlug {
			t.Fatalf("local and remote slugs collided: %q", localSlug)
		}
		if remoteSlug != "devbox-app" {
			t.Fatalf("remoteSlug = %q, want %q", remoteSlug, "devbox-app")
		}
	})
}
