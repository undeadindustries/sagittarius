package slash_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/slash"
)

func TestSudoCommand(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		input          string
		initialUser    string
		setMsg         string
		setErr         error
		nilCallbacks   bool
		wantErrSubstr  string
		wantInfoSubstr []string
		wantSetCalled  bool
		wantSetUser    string
	}{
		{
			name:           "bare shows off when inactive",
			input:          "/sudo",
			wantInfoSubstr: []string{"off", "Usage: /sudo <user> | off | status"},
		},
		{
			name:           "status shows active user",
			input:          "/sudo status",
			initialUser:    "www-data",
			wantInfoSubstr: []string{"sudo -u www-data", "Usage: /sudo <user> | off | status"},
		},
		{
			name:           "bare shows active user",
			input:          "/sudo",
			initialUser:    "deploy",
			wantInfoSubstr: []string{"sudo -u deploy"},
		},
		{
			name:           "set valid user",
			input:          "/sudo www-data",
			setMsg:         "Saved www-data.",
			wantSetCalled:  true,
			wantSetUser:    "www-data",
			wantInfoSubstr: []string{"Saved www-data."},
		},
		{
			name:           "set valid user default confirmation when callback returns empty string",
			input:          "/sudo _apt",
			wantSetCalled:  true,
			wantSetUser:    "_apt",
			wantInfoSubstr: []string{"_apt"},
		},
		{
			name:           "off clears elevation",
			input:          "/sudo off",
			initialUser:    "www-data",
			wantSetCalled:  true,
			wantSetUser:    "",
			wantInfoSubstr: []string{"disabled"},
		},
		{
			name:           "clear clears elevation",
			input:          "/sudo clear",
			initialUser:    "www-data",
			wantSetCalled:  true,
			wantSetUser:    "",
			wantInfoSubstr: []string{"disabled"},
		},
		{
			name:          "rejects uppercase username before callback",
			input:         "/sudo Root",
			wantErrSubstr: "invalid runAsUser",
		},
		{
			name:          "rejects flag injection before callback",
			input:         "/sudo -u",
			wantErrSubstr: "invalid runAsUser",
		},
		{
			name:          "rejects shell metacharacters before callback",
			input:         "/sudo root;id",
			wantErrSubstr: "invalid runAsUser",
		},
		{
			name:          "rejects overlong username before callback",
			input:         "/sudo " + strings.Repeat("a", 33),
			wantErrSubstr: "exceeds 32 characters",
		},
		{
			name:           "rejects extra args on root",
			input:          "/sudo www-data extra",
			wantInfoSubstr: []string{"Usage: /sudo <user> | off | status"},
		},
		{
			name:           "rejects extra args on off",
			input:          "/sudo off extra",
			wantInfoSubstr: []string{"Usage: /sudo <user> | off | status"},
		},
		{
			name:           "rejects extra args on status",
			input:          "/sudo status extra",
			wantInfoSubstr: []string{"Usage: /sudo <user> | off | status"},
		},
		{
			name:          "propagates callback error",
			input:         "/sudo www-data",
			setErr:        errors.New("permission check failed"),
			wantSetCalled: true,
			wantSetUser:   "www-data",
			wantErrSubstr: "permission check failed",
		},
		{
			name:           "nil callbacks safe for status",
			input:          "/sudo status",
			nilCallbacks:   true,
			wantInfoSubstr: []string{"off"},
		},
		{
			name:          "nil SetRunAsUser returns graceful error",
			input:         "/sudo www-data",
			nilCallbacks:  true,
			wantErrSubstr: "unavailable",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			proc := slash.NewProcessor()

			var setCalled bool
			var setUser string
			deps := slash.Deps{}
			if !tc.nilCallbacks {
				deps.GetRunAsUser = func() string { return tc.initialUser }
				deps.SetRunAsUser = func(_ context.Context, user string) (string, error) {
					setCalled = true
					setUser = user
					return tc.setMsg, tc.setErr
				}
			}

			res := proc.Process(context.Background(), tc.input, deps)
			if !res.Handled {
				t.Fatalf("Process(%q) Handled=false, want true", tc.input)
			}
			if setCalled != tc.wantSetCalled {
				t.Fatalf("SetRunAsUser called=%v, want %v (res=%+v)", setCalled, tc.wantSetCalled, res)
			}
			if setCalled && setUser != tc.wantSetUser {
				t.Fatalf("SetRunAsUser user=%q, want %q", setUser, tc.wantSetUser)
			}
			if tc.wantErrSubstr != "" {
				if res.Err == nil || !strings.Contains(res.Err.Error(), tc.wantErrSubstr) {
					t.Fatalf("res.Err = %v, want substring %q", res.Err, tc.wantErrSubstr)
				}
				return
			}
			if res.Err != nil {
				t.Fatalf("unexpected error: %v", res.Err)
			}
			joined := strings.Join(res.Messages, "\n")
			for _, sub := range tc.wantInfoSubstr {
				if !strings.Contains(joined, sub) {
					t.Errorf("messages %q missing %q", joined, sub)
				}
			}
		})
	}
}

func TestSudoDocumentsFallback(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	workDir := t.TempDir()

	docs, err := config.LoadDocuments(workDir)
	if err != nil {
		t.Fatalf("LoadDocuments: %v", err)
	}
	wsKey := docs.WorkspaceKey()
	if err := docs.MutateGlobal(func(s *config.Settings) error {
		return s.SetRunAsUserForWorkspace(wsKey, "postgres")
	}); err != nil {
		t.Fatalf("MutateGlobal: %v", err)
	}

	res := slash.NewProcessor().Process(context.Background(), "/sudo", slash.Deps{Documents: docs})
	if res.Err != nil {
		t.Fatalf("unexpected error: %v", res.Err)
	}
	joined := strings.Join(res.Messages, "\n")
	if !strings.Contains(joined, "sudo -u postgres") {
		t.Fatalf("expected Documents fallback user postgres, got %q", joined)
	}
}

func TestSudoHelpAndCompletions(t *testing.T) {
	t.Parallel()
	reg := slash.NewRegistry()

	help := reg.RenderHelp()
	for _, want := range []string{"/sudo", "/sudo off", "/sudo status"} {
		if !strings.Contains(help, want) {
			t.Errorf("/help output missing %q", want)
		}
	}

	top := reg.Complete("/sud", slash.Deps{})
	if len(top.Items) != 1 || top.Items[0].Label != "sudo" || !top.Items[0].AppendSpace {
		t.Fatalf("Complete(/sud) = %+v, want single 'sudo' with AppendSpace=true", top.Items)
	}

	sub := reg.Complete("/sudo ", slash.Deps{})
	gotLabels := make([]string, 0, len(sub.Items))
	for _, item := range sub.Items {
		gotLabels = append(gotLabels, item.Label)
	}
	wantLabels := []string{"off", "status"}
	if !reflect.DeepEqual(gotLabels, wantLabels) {
		t.Fatalf("Complete('/sudo ') = %v, want %v", gotLabels, wantLabels)
	}
}

func TestSudoInvokeMatchesProcess(t *testing.T) {
	t.Parallel()
	cases := []struct {
		input string
		path  []string
		args  string
	}{
		{input: "/sudo", path: []string{"sudo"}, args: ""},
		{input: "/sudo status", path: []string{"sudo", "status"}, args: ""},
		{input: "/sudo off", path: []string{"sudo", "off"}, args: ""},
		{input: "/sudo clear", path: []string{"sudo"}, args: "clear"},
		{input: "/sudo www-data", path: []string{"sudo"}, args: "www-data"},
	}

	for _, tc := range cases {
		t.Run(tc.input, func(t *testing.T) {
			t.Parallel()
			proc := slash.NewProcessor()
			mkDeps := func() slash.Deps {
				return slash.Deps{
					GetRunAsUser: func() string { return "deploy" },
					SetRunAsUser: func(_ context.Context, user string) (string, error) {
						return "set:" + user, nil
					},
				}
			}
			gotProc := proc.Process(context.Background(), tc.input, mkDeps())
			gotInv := proc.Invoke(context.Background(), tc.path, tc.args, mkDeps())
			if !reflect.DeepEqual(gotInv, gotProc) {
				t.Fatalf("Invoke(%v, %q) = %+v, want Process(%q) = %+v", tc.path, tc.args, gotInv, tc.input, gotProc)
			}
		})
	}
}
