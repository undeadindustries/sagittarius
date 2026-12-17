package agent

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/hooks"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

func TestAppSudoWiringAndPersistence(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	workDir := t.TempDir()

	docs, err := config.LoadDocuments(workDir)
	if err != nil {
		t.Fatalf("LoadDocuments: %v", err)
	}
	wsKey := docs.WorkspaceKey()
	if err := docs.MutateGlobal(func(s *config.Settings) error {
		return s.SetRunAsUserForWorkspace(wsKey, "deploy")
	}); err != nil {
		t.Fatalf("seed runAsUser: %v", err)
	}

	// Standalone App with an active elevated host reports its bound RunAsUser,
	// and does not falsely rewrite Status().RunAsUser before restart.
	app := NewApp(AppConfig{
		ProviderLabel: "test",
		Model:         "test-model",
		Settings:      docs.Global,
		Documents:     docs,
		RunAsUser:     "deploy",
	})

	if got := app.Status().RunAsUser; got != "deploy" {
		t.Fatalf("initial Status().RunAsUser = %q, want %q", got, "deploy")
	}

	collect := func(target *App, input string) (info string, errText string) {
		t.Helper()
		ch, err := target.HandleInput(context.Background(), input)
		if err != nil {
			t.Fatalf("HandleInput(%q): %v", input, err)
		}
		var infos, errs strings.Builder
		for ev := range ch {
			switch ev.Type {
			case ui.StreamInfo:
				infos.WriteString(ev.Text)
			case ui.StreamError:
				if ev.Err != nil {
					errs.WriteString(ev.Err.Error())
				} else {
					errs.WriteString(ev.Text)
				}
			}
		}
		return infos.String(), errs.String()
	}

	// Status reports pre-configured user.
	info, errText := collect(app, "/sudo status")
	if errText != "" {
		t.Fatalf("/sudo status error = %q", errText)
	}
	if !strings.Contains(info, "sudo -u deploy") {
		t.Fatalf("/sudo status info = %q, want sudo -u deploy", info)
	}

	// Invalid username fails without mutating persisted settings.
	_, errText = collect(app, "/sudo BAD!")
	if !strings.Contains(errText, "invalid runAsUser") {
		t.Fatalf("/sudo BAD! error = %q, want invalid runAsUser", errText)
	}
	if got := config.ResolveRunAsUser(docs.GlobalSnapshot(), docs.WorkspaceKey()); got != "deploy" {
		t.Fatalf("invalid /sudo mutated global settings to %q", got)
	}

	// Setting a new user persists globally, while Status().RunAsUser stays
	// truthful to the live Host ("deploy") until restart.
	info, errText = collect(app, "/sudo www-data")
	if errText != "" {
		t.Fatalf("/sudo www-data error = %q", errText)
	}
	if !strings.Contains(info, "www-data") || !strings.Contains(strings.ToLower(info), "restart") {
		t.Fatalf("/sudo www-data info = %q, want confirmation mentioning www-data and restart", info)
	}
	if got := app.Status().RunAsUser; got != "deploy" {
		t.Fatalf("Status().RunAsUser = %q, want active host user deploy (not unrecycled www-data)", got)
	}
	reloaded, err := config.LoadDocuments(workDir)
	if err != nil {
		t.Fatalf("reload docs: %v", err)
	}
	if got := config.ResolveRunAsUser(reloaded.GlobalSnapshot(), reloaded.WorkspaceKey()); got != "www-data" {
		t.Fatalf("persisted RunAsUser = %q, want www-data", got)
	}

	// Clearing via /sudo off removes persisted override without misreporting live Host.
	info, errText = collect(app, "/sudo off")
	if errText != "" {
		t.Fatalf("/sudo off error = %q", errText)
	}
	if !strings.Contains(strings.ToLower(info), "cleared") {
		t.Fatalf("/sudo off info = %q, want cleared confirmation", info)
	}
	if got := app.Status().RunAsUser; got != "deploy" {
		t.Fatalf("Status().RunAsUser after standalone /sudo off = %q, want active host user deploy", got)
	}
	reloaded, err = config.LoadDocuments(workDir)
	if err != nil {
		t.Fatalf("reload docs after clear: %v", err)
	}
	if got := config.ResolveRunAsUser(reloaded.GlobalSnapshot(), reloaded.WorkspaceKey()); got != "" {
		t.Fatalf("persisted RunAsUser after /sudo off = %q, want empty", got)
	}

	// Plain unprivileged standalone App (no RunAsUser / LocalHost) reports empty badge.
	plainApp := NewApp(AppConfig{
		ProviderLabel: "test",
		Model:         "test-model",
		Settings:      docs.Global,
		Documents:     docs,
	})
	if got := plainApp.Status().RunAsUser; got != "" {
		t.Fatalf("unprivileged Status().RunAsUser = %q, want empty", got)
	}
	_, errText = collect(plainApp, "/sudo www-data")
	if errText != "" {
		t.Fatalf("plainApp /sudo www-data error = %q", errText)
	}
	if got := plainApp.Status().RunAsUser; got != "" {
		t.Fatalf("unprivileged Status().RunAsUser after /sudo = %q, want empty until restart", got)
	}
}

func TestAppSudoDelegatesToCustomCallback(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	workDir := t.TempDir()

	docs, err := config.LoadDocuments(workDir)
	if err != nil {
		t.Fatalf("LoadDocuments: %v", err)
	}
	var gotUser string
	app := NewApp(AppConfig{
		ProviderLabel: "test",
		Model:         "test-model",
		Settings:      docs.Global,
		Documents:     docs,
		SetRunAsUser: func(_ context.Context, user string) (string, error) {
			gotUser = user
			return "delegated to daemon: " + user, nil
		},
	})

	res := app.InvokeOperation(context.Background(), []string{"sudo"}, "appuser")
	if res.Err != nil {
		t.Fatalf("InvokeOperation(sudo appuser): %v", res.Err)
	}
	if gotUser != "appuser" {
		t.Fatalf("custom SetRunAsUser received %q, want appuser", gotUser)
	}
	if len(res.Messages) == 0 || !strings.Contains(res.Messages[0], "delegated to daemon: appuser") {
		t.Fatalf("InvokeOperation messages = %v, want delegated confirmation", res.Messages)
	}
	// Default persistence must NOT have run behind the callback's back.
	if persisted := config.ResolveRunAsUser(docs.GlobalSnapshot(), docs.WorkspaceKey()); persisted != "" {
		t.Fatalf("delegated /sudo unexpectedly persisted %q locally", persisted)
	}
}

func TestAppSudoRemoteWorkspaceKey(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	docs, err := config.LoadDocumentsWithHost("/srv/app", "prod-1", nil)
	if err != nil {
		t.Fatalf("LoadDocumentsWithHost: %v", err)
	}
	app := NewApp(AppConfig{
		ProviderLabel: "test",
		Model:         "test-model",
		Settings:      docs.Global,
		Documents:     docs,
		RunAsUser:     "initial",
	})

	res := app.InvokeOperation(context.Background(), []string{"sudo"}, "appuser")
	if res.Err != nil {
		t.Fatalf("InvokeOperation(sudo appuser): %v", res.Err)
	}
	if got := config.ResolveRunAsUser(docs.GlobalSnapshot(), "ssh://prod-1/srv/app"); got != "appuser" {
		t.Fatalf("remote ResolveRunAsUser = %q, want appuser", got)
	}
	// Standalone App keeps Status().RunAsUser truthful to the active Host.
	if got := app.Status().RunAsUser; got != "initial" {
		t.Fatalf("Status().RunAsUser = %q, want initial", got)
	}
}

type localElevatedStubHost struct {
	tools.LocalHost
	readPaths []string
}

func (h *localElevatedStubHost) Info(context.Context) (tools.HostInfo, error) {
	return tools.HostInfo{OS: "linux", Arch: "amd64", IsRemote: false, HostID: "must-not-become-ssh"}, nil
}

func (h *localElevatedStubHost) ReadFile(path string) ([]byte, error) {
	h.readPaths = append(h.readPaths, path)
	return os.ReadFile(path)
}

func (h *localElevatedStubHost) WriteFile(path string, data []byte, perm fs.FileMode) error {
	return os.WriteFile(path, data, perm)
}

func TestReloadHooksDoesNotSynthesizeSSHKeyForLocalSudoHost(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	workDir := t.TempDir()

	projDir := filepath.Join(workDir, ".sagittarius")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "settings.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}

	stub := &localElevatedStubHost{}
	runner, err := NewRunner(RunnerConfig{
		Model:         "test-model",
		WorkDir:       workDir,
		Host:          stub,
		HooksRegistry: hooks.NewRegistry(home, workDir, ""),
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	docs, err := config.LoadDocuments(workDir)
	if err != nil {
		t.Fatalf("LoadDocuments: %v", err)
	}
	app := NewApp(AppConfig{
		Runner:    runner,
		Settings:  docs.Global,
		Documents: docs,
	})

	ah := &appHooks{app: app}
	msg, err := ah.ReloadHooks(context.Background())
	if err != nil {
		t.Fatalf("ReloadHooks: %v", err)
	}
	if !strings.Contains(msg, "reloaded") {
		t.Fatalf("ReloadHooks msg = %q", msg)
	}
	if len(stub.readPaths) == 0 {
		t.Fatal("expected ReloadHooks to read project settings through elevated local host")
	}
}
