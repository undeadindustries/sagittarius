package agent

import (
	"context"
	"io/fs"
	"path/filepath"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/hooks"
	"github.com/undeadindustries/sagittarius/internal/tools"
)

type fakeRemoteHooksHost struct {
	tools.LocalHost
	info  tools.HostInfo
	root  string
	files map[string]string
}

func (f *fakeRemoteHooksHost) Info(context.Context) (tools.HostInfo, error) {
	return f.info, nil
}

func (f *fakeRemoteHooksHost) EvalSymlinks(p string) (string, error) {
	return p, nil
}

func (f *fakeRemoteHooksHost) Stat(p string) (fs.FileInfo, error) {
	if p == f.root {
		return fakeDirFileInfo(filepath.Base(p)), nil
	}
	if _, ok := f.files[p]; ok {
		return fakeRegularFileInfo(filepath.Base(p)), nil
	}
	return nil, fs.ErrNotExist
}

func (f *fakeRemoteHooksHost) ReadFile(p string) ([]byte, error) {
	if body, ok := f.files[p]; ok {
		return []byte(body), nil
	}
	return nil, fs.ErrNotExist
}

type fakeDirFileInfo string

func (n fakeDirFileInfo) Name() string     { return string(n) }
func (fakeDirFileInfo) Size() int64        { return 0 }
func (fakeDirFileInfo) Mode() fs.FileMode  { return fs.ModeDir | 0o755 }
func (fakeDirFileInfo) ModTime() time.Time { return time.Time{} }
func (fakeDirFileInfo) IsDir() bool        { return true }
func (fakeDirFileInfo) Sys() any           { return nil }

func TestAppHooksReloadHooksUsesRemoteHost(t *testing.T) {
	clientHome := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", clientHome)

	remoteRoot := "/remote/nonexistent/repo"
	remoteHost := &fakeRemoteHooksHost{
		root: remoteRoot,
		info: tools.HostInfo{
			OS:       "linux",
			Arch:     "arm64",
			Home:     "/remote",
			Hostname: "buildbox",
			IsRemote: true,
			HostID:   "buildbox",
		},
		files: map[string]string{
			filepath.Join(remoteRoot, ".sagittarius", "settings.json"): `{
  "hooks": {
    "BeforeAgent": [
      {
        "matcher": "*",
        "hooks": [
          { "name": "remote-proj-hook", "command": "echo from-remote" }
        ]
      }
    ]
  }
}`,
		},
	}

	docs, err := config.LoadDocumentsWithHost(remoteRoot, "buildbox", remoteHost)
	if err != nil {
		t.Fatalf("LoadDocumentsWithHost: %v", err)
	}
	reg := hooks.NewRegistry(clientHome, remoteRoot, filepath.Join(remoteRoot, "docs", "plans"))
	runner, err := NewRunner(RunnerConfig{
		Generator:     &fakeGenerator{},
		Model:         "test-model",
		WorkDir:       remoteRoot,
		Host:          remoteHost,
		HooksRegistry: reg,
		ApprovalMode:  ApprovalYolo,
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	app := NewApp(AppConfig{
		Runner:    runner,
		Documents: docs,
		Settings:  docs.Global,
	})

	msg, err := app.SlashHooks().ReloadHooks(testContext(t))
	if err != nil {
		t.Fatalf("ReloadHooks: %v", err)
	}
	if msg == "" {
		t.Fatal("ReloadHooks returned empty status message")
	}

	got := reg.ListHooks()
	if len(got) != 1 {
		t.Fatalf("ListHooks() = %+v, want 1 remote project hook", got)
	}
	if got[0].Name != "remote-proj-hook" || got[0].Source != hooks.SourceProject {
		t.Fatalf("reloaded hook = %+v, want remote-proj-hook (project)", got[0])
	}
}
