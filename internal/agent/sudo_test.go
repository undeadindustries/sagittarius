package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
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

	app := NewApp(AppConfig{
		ProviderLabel: "test",
		Model:         "test-model",
		Settings:      docs.Global,
		Documents:     docs,
	})

	if got := app.Status().RunAsUser; got != "deploy" {
		t.Fatalf("initial Status().RunAsUser = %q, want %q", got, "deploy")
	}

	collect := func(input string) (info string, errText string) {
		t.Helper()
		ch, err := app.HandleInput(context.Background(), input)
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
	info, errText := collect("/sudo status")
	if errText != "" {
		t.Fatalf("/sudo status error = %q", errText)
	}
	if !strings.Contains(info, "sudo -u deploy") {
		t.Fatalf("/sudo status info = %q, want sudo -u deploy", info)
	}

	// Invalid username fails without mutating persisted settings.
	_, errText = collect("/sudo BAD!")
	if !strings.Contains(errText, "invalid runAsUser") {
		t.Fatalf("/sudo BAD! error = %q, want invalid runAsUser", errText)
	}
	if got := config.ResolveRunAsUser(docs.GlobalSnapshot(), docs.WorkspaceKey()); got != "deploy" {
		t.Fatalf("invalid /sudo mutated global settings to %q", got)
	}

	// Setting a new user persists globally and updates Status().RunAsUser.
	info, errText = collect("/sudo www-data")
	if errText != "" {
		t.Fatalf("/sudo www-data error = %q", errText)
	}
	if !strings.Contains(info, "www-data") || !strings.Contains(strings.ToLower(info), "restart") {
		t.Fatalf("/sudo www-data info = %q, want confirmation mentioning www-data and restart", info)
	}
	if got := app.Status().RunAsUser; got != "www-data" {
		t.Fatalf("Status().RunAsUser = %q, want www-data", got)
	}
	reloaded, err := config.LoadDocuments(workDir)
	if err != nil {
		t.Fatalf("reload docs: %v", err)
	}
	if got := config.ResolveRunAsUser(reloaded.GlobalSnapshot(), reloaded.WorkspaceKey()); got != "www-data" {
		t.Fatalf("persisted RunAsUser = %q, want www-data", got)
	}

	// Clearing via /sudo off removes persisted override and clears Status().RunAsUser.
	info, errText = collect("/sudo off")
	if errText != "" {
		t.Fatalf("/sudo off error = %q", errText)
	}
	if !strings.Contains(strings.ToLower(info), "cleared") {
		t.Fatalf("/sudo off info = %q, want cleared confirmation", info)
	}
	if got := app.Status().RunAsUser; got != "" {
		t.Fatalf("Status().RunAsUser after /sudo off = %q, want empty", got)
	}
	reloaded, err = config.LoadDocuments(workDir)
	if err != nil {
		t.Fatalf("reload docs after clear: %v", err)
	}
	if got := config.ResolveRunAsUser(reloaded.GlobalSnapshot(), reloaded.WorkspaceKey()); got != "" {
		t.Fatalf("persisted RunAsUser after /sudo off = %q, want empty", got)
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
	})

	res := app.InvokeOperation(context.Background(), []string{"sudo"}, "appuser")
	if res.Err != nil {
		t.Fatalf("InvokeOperation(sudo appuser): %v", res.Err)
	}
	if got := config.ResolveRunAsUser(docs.GlobalSnapshot(), "ssh://prod-1/srv/app"); got != "appuser" {
		t.Fatalf("remote ResolveRunAsUser = %q, want appuser", got)
	}
	if got := app.Status().RunAsUser; got != "appuser" {
		t.Fatalf("Status().RunAsUser = %q, want appuser", got)
	}
}
