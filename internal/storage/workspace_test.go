package storage_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/storage"
)

func TestWorkspaceIdentityAndSlugs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	t.Run("parse_and_key", func(t *testing.T) {
		ws, err := storage.ParseWorkspace("ssh://dev-server//home/alice/src/app/../app/")
		if err != nil {
			t.Fatalf("ParseWorkspace: %v", err)
		}
		if !ws.IsRemote() || ws.HostID != "dev-server" || ws.Root != "/home/alice/src/app" {
			t.Fatalf("unexpected workspace: %+v", ws)
		}
		if got, want := ws.Key(), "ssh://dev-server/home/alice/src/app"; got != want {
			t.Fatalf("Key() = %q, want %q", got, want)
		}
		if got, want := ws.Display(), "dev-server:/home/alice/src/app"; got != want {
			t.Fatalf("Display() = %q, want %q", got, want)
		}
	})

	t.Run("invalid_remote_keys_rejected", func(t *testing.T) {
		for _, bad := range []string{
			"",
			"relative/path",
			"ssh://",
			"ssh:///home/alice",
			"ssh://bad..host/home/alice",
			"ssh://bad space/home/alice",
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
		remoteKey := "ssh://devbox/" + strings.TrimPrefix(filepath.ToSlash(localDir), "/")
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
