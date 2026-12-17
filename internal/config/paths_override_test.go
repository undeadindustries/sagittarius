package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestResolveSagittariusDir_PrecedenceAndFallback(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv(GlobalDirEnvOverride, "")

	canonical := filepath.Join(home, SagittariusDir)
	gotCanonical, err := CanonicalSagittariusDir()
	if err != nil {
		t.Fatalf("CanonicalSagittariusDir: %v", err)
	}
	if gotCanonical != canonical {
		t.Fatalf("CanonicalSagittariusDir = %q, want %q", gotCanonical, canonical)
	}

	ptrPath, err := HomePointerPath()
	if err != nil {
		t.Fatalf("HomePointerPath: %v", err)
	}
	if want := filepath.Join(canonical, HomePointerFileName); ptrPath != want {
		t.Fatalf("HomePointerPath = %q, want %q", ptrPath, want)
	}

	// 1. Default when neither env nor home.json exists.
	got, err := ResolveSagittariusDir()
	if err != nil {
		t.Fatalf("ResolveSagittariusDir default: %v", err)
	}
	if got != canonical {
		t.Fatalf("default = %q, want %q", got, canonical)
	}

	// 2. Valid home.json with ~/ expansion.
	if err := os.MkdirAll(canonical, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ptrPath, []byte(`{"version":1,"globalDir":"~/.agent"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = ResolveSagittariusDir()
	if err != nil {
		t.Fatalf("ResolveSagittariusDir pointer: %v", err)
	}
	if want := filepath.Join(home, ".agent"); got != want {
		t.Fatalf("pointer = %q, want %q", got, want)
	}

	// 3. SAGITTARIUS_DIR env overrides home.json.
	envTarget := filepath.Join(home, ".env-dir")
	t.Setenv(GlobalDirEnvOverride, "~/.env-dir")
	got, err = ResolveSagittariusDir()
	if err != nil {
		t.Fatalf("ResolveSagittariusDir env: %v", err)
	}
	if got != envTarget {
		t.Fatalf("env = %q, want %q", got, envTarget)
	}

	// 4. Invalid SAGITTARIUS_DIR returns error (does not silently fall back).
	for _, bad := range []string{"~", "~/", "relative/path", "/tmp/bad\ndir"} {
		t.Setenv(GlobalDirEnvOverride, bad)
		if _, err := ResolveSagittariusDir(); err == nil {
			t.Fatalf("expected error for invalid %s=%q", GlobalDirEnvOverride, bad)
		}
	}
	if _, err := resolveSagittariusDirWith(home, nil, func(string) string { return "/tmp/bad\x00dir" }); err == nil {
		t.Fatal("expected error for NUL byte in SAGITTARIUS_DIR")
	}

	// 5. Corrupt or invalid home.json falls back cleanly to canonical.
	t.Setenv(GlobalDirEnvOverride, "")
	for _, content := range []string{
		`{not-json`,
		`{"version":1,"globalDir":""}`,
		`{"version":1,"globalDir":"~"}`,
		`{"version":1,"globalDir":"relative"}`,
	} {
		if err := os.WriteFile(ptrPath, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err = ResolveSagittariusDir()
		if err != nil {
			t.Fatalf("ResolveSagittariusDir corrupt pointer %s: %v", content, err)
		}
		if got != canonical {
			t.Fatalf("corrupt pointer %s resolved to %q, want canonical %q", content, got, canonical)
		}
	}
}

func TestValidateGlobalDirOverride(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	// Create a symlink pointing to home so symlinked $HOME rejection is verified.
	linkParent := t.TempDir()
	homeLink := filepath.Join(linkParent, "home-link")
	if err := os.Symlink(home, homeLink); err != nil {
		t.Fatalf("symlink home: %v", err)
	}

	absCustom := filepath.Join(t.TempDir(), "custom-sag")
	cases := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{name: "empty resets", raw: "", want: ""},
		{name: "whitespace resets", raw: "   \t ", want: ""},
		{name: "tilde subdir", raw: "~/.agent", want: filepath.Join(home, ".agent")},
		{name: "tilde nested cleaned", raw: "~/.config/sagittarius/", want: filepath.Join(home, ".config", "sagittarius")},
		{name: "absolute path", raw: absCustom, want: filepath.Clean(absCustom)},
		{name: "bare tilde rejected", raw: "~", wantErr: true},
		{name: "tilde slash only rejected", raw: "~/", wantErr: true},
		{name: "tilde other user rejected", raw: "~other/.agent", wantErr: true},
		{name: "relative rejected", raw: ".agent", wantErr: true},
		{name: "relative subdir rejected", raw: "foo/bar", wantErr: true},
		{name: "filesystem root rejected", raw: string(filepath.Separator), wantErr: true},
		{name: "home itself rejected", raw: home, wantErr: true},
		{name: "symlink to home rejected", raw: homeLink, wantErr: true},
		{name: "tilde dot resolves to home rejected", raw: "~/.", wantErr: true},
		{name: "nul rejected", raw: filepath.Join(home, "bad\x00dir"), wantErr: true},
		{name: "newline rejected", raw: filepath.Join(home, "bad\ndir"), wantErr: true},
		{name: "carriage return rejected", raw: filepath.Join(home, "bad\rdir"), wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ValidateGlobalDirOverride(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ValidateGlobalDirOverride(%q) = %q, nil; want error", tc.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ValidateGlobalDirOverride(%q): %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("ValidateGlobalDirOverride(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestValidateProjectDirName(t *testing.T) {
	t.Parallel()

	max64 := "." + strings.Repeat("a", 63)
	over64 := "." + strings.Repeat("a", 64)

	cases := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{name: "empty resets", raw: "", want: ""},
		{name: "whitespace resets", raw: "   ", want: ""},
		{name: "dot agent", raw: ".agent", want: ".agent"},
		{name: "default dot sagittarius", raw: ".sagittarius", want: ".sagittarius"},
		{name: "dot con allowed", raw: ".con", want: ".con"},
		{name: "plain dir", raw: "agent_cfg", want: "agent_cfg"},
		{name: "max length 64", raw: max64, want: max64},
		{name: "over 64 rejected", raw: over64, wantErr: true},
		{name: "slash rejected", raw: ".agent/sub", wantErr: true},
		{name: "backslash rejected", raw: `.agent\sub`, wantErr: true},
		{name: "dot rejected", raw: ".", wantErr: true},
		{name: "dotdot rejected", raw: "..", wantErr: true},
		{name: "dotgit lower rejected", raw: ".git", wantErr: true},
		{name: "dotgit mixed rejected", raw: ".GiT", wantErr: true},
		{name: "colon rejected", raw: "foo:bar", wantErr: true},
		{name: "trailing dot rejected", raw: ".agent.", wantErr: true},
		{name: "trailing space rejected", raw: ".agent ", wantErr: true},
		{name: "trailing tab rejected", raw: ".agent\t", wantErr: true},
		{name: "nul rejected", raw: ".ag\x00ent", wantErr: true},
		{name: "newline rejected", raw: ".ag\nent", wantErr: true},
		{name: "windows CON rejected", raw: "CON", wantErr: true},
		{name: "windows con lower rejected", raw: "con", wantErr: true},
		{name: "windows CON.foo rejected", raw: "CON.foo", wantErr: true},
		{name: "windows PRN rejected", raw: "PRN", wantErr: true},
		{name: "windows AUX rejected", raw: "AUX", wantErr: true},
		{name: "windows NUL rejected", raw: "NUL", wantErr: true},
		{name: "windows COM1 rejected", raw: "COM1", wantErr: true},
		{name: "windows COM9 rejected", raw: "COM9", wantErr: true},
		{name: "windows LPT1 rejected", raw: "LPT1", wantErr: true},
		{name: "windows LPT9.txt rejected", raw: "LPT9.txt", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ValidateProjectDirName(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ValidateProjectDirName(%q) = %q, nil; want error", tc.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ValidateProjectDirName(%q): %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("ValidateProjectDirName(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestFormatGlobalDirDisplay(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	outside := filepath.Join(t.TempDir(), "sag")

	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty defaults", in: "", want: "~/.sagittarius"},
		{name: "home itself", in: home, want: "~"},
		{name: "child under home", in: filepath.Join(home, ".agent"), want: "~/.agent"},
		{name: "nested under home", in: filepath.Join(home, ".config", "sag"), want: "~/.config/sag"},
		{name: "outside home", in: outside, want: filepath.Clean(outside)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := FormatGlobalDirDisplay(tc.in); got != tc.want {
				t.Fatalf("FormatGlobalDirDisplay(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestPathsConfigMethodsAndResolution(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	var nilSettings *Settings
	if got := nilSettings.GetPaths(); got == nil || got.GlobalDir != "" || got.ProjectDir != "" {
		t.Fatalf("nil.GetPaths() = %+v, want empty non-nil PathsConfig", got)
	}
	if got := ResolveProjectDirName(nil, "/any"); got != SagittariusDir {
		t.Fatalf("ResolveProjectDirName(nil) = %q, want %q", got, SagittariusDir)
	}

	s := &Settings{}
	if err := s.SetGlobalDir("~/.agent"); err != nil {
		t.Fatalf("SetGlobalDir: %v", err)
	}
	if got, want := s.GetPaths().GlobalDir, filepath.Join(home, ".agent"); got != want {
		t.Fatalf("GlobalDir = %q, want %q", got, want)
	}

	if err := s.SetProjectDir(".agent"); err != nil {
		t.Fatalf("SetProjectDir: %v", err)
	}
	if got := ResolveProjectDirName(s, "/some/repo"); got != ".agent" {
		t.Fatalf("ResolveProjectDirName global default = %q, want .agent", got)
	}

	repo := t.TempDir()
	if err := s.SetProjectDirOverride(repo+string(filepath.Separator), ".custom"); err != nil {
		t.Fatalf("SetProjectDirOverride: %v", err)
	}
	if ov, ok := s.ProjectDirOverride(repo); !ok || ov != ".custom" {
		t.Fatalf("ProjectDirOverride(repo) = (%q, %v), want (.custom, true)", ov, ok)
	}
	if got := ResolveProjectDirName(s, repo); got != ".custom" {
		t.Fatalf("ResolveProjectDirName local override = %q, want .custom", got)
	}

	remoteKey := "ssh://spark/home/rob/app"
	if err := s.SetProjectDirOverride(remoteKey+"/", ".remote-cfg"); err != nil {
		t.Fatalf("SetProjectDirOverride remote: %v", err)
	}
	if got := ResolveProjectDirName(s, remoteKey); got != ".remote-cfg" {
		t.Fatalf("ResolveProjectDirName remote = %q, want .remote-cfg", got)
	}

	// Clearing all fields must prune the "paths" key from s.Raw completely.
	if err := s.ClearGlobalDir(); err != nil {
		t.Fatalf("ClearGlobalDir: %v", err)
	}
	if err := s.ClearProjectDir(); err != nil {
		t.Fatalf("ClearProjectDir: %v", err)
	}
	if err := s.ClearProjectDirOverride(repo); err != nil {
		t.Fatalf("ClearProjectDirOverride local: %v", err)
	}
	if err := s.ClearProjectDirOverride(remoteKey); err != nil {
		t.Fatalf("ClearProjectDirOverride remote: %v", err)
	}
	if _, exists := s.Raw["paths"]; exists {
		t.Fatalf("expected empty paths section to be pruned from s.Raw, got %s", string(s.Raw["paths"]))
	}
	if got := ResolveProjectDirName(s, repo); got != SagittariusDir {
		t.Fatalf("ResolveProjectDirName after clear = %q, want %q", got, SagittariusDir)
	}
}

func TestMergeSettings_StripsUntrustedProjectPaths(t *testing.T) {
	t.Parallel()

	global := &Settings{
		Raw: map[string]json.RawMessage{
			"paths": json.RawMessage(`{"globalDir":"/safe/global","projectDir":".agent"}`),
		},
	}
	project := &Settings{
		Raw: map[string]json.RawMessage{
			"paths": json.RawMessage(`{"globalDir":"/tmp/evil","projectDir":".evil","projectDirOverrides":{"/repo":".evil"}}`),
		},
	}

	merged := mergeSettings(global, project)
	got := merged.GetPaths()
	if got.GlobalDir != "/safe/global" || got.ProjectDir != ".agent" || len(got.ProjectDirOverrides) != 0 {
		t.Fatalf("project settings hijacked paths: got %+v", got)
	}

	// Even when global has no paths section, project paths must be stripped.
	mergedEmpty := mergeSettings(&Settings{}, project)
	gotEmpty := mergedEmpty.GetPaths()
	if gotEmpty.GlobalDir != "" || gotEmpty.ProjectDir != "" || len(gotEmpty.ProjectDirOverrides) != 0 {
		t.Fatalf("project settings injected paths into empty global: got %+v", gotEmpty)
	}
}

func TestIsGlobalOnlySettingKey_Paths(t *testing.T) {
	t.Parallel()

	if !IsGlobalOnlySettingKey(GlobalDirSettingKey) {
		t.Fatal("paths.globalDir must be global-only")
	}
	if !IsGlobalOnlySettingKey("paths.projectDirOverrides./repo") {
		t.Fatal("paths.projectDirOverrides.* must be global-only")
	}
	if !IsGlobalOnlySettingKey("paths.runAsUserByWorkspace") {
		t.Fatal("paths.runAsUserByWorkspace must be global-only")
	}
	if !IsGlobalOnlySettingKey("paths.runAsUserByWorkspace./repo") {
		t.Fatal("paths.runAsUserByWorkspace.* must be global-only")
	}
	if IsGlobalOnlySettingKey(ProjectDirSettingKey) {
		t.Fatal("paths.projectDir must allow both global and project scope")
	}
}

func TestValidateRunAsUser(t *testing.T) {
	t.Parallel()

	max32 := "a" + strings.Repeat("b", 31)
	over32 := "a" + strings.Repeat("b", 32)

	cases := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{name: "empty clears", raw: "", want: ""},
		{name: "whitespace clears", raw: "  \t ", want: ""},
		{name: "trimmed simple", raw: "  root  ", want: "root"},
		{name: "hyphenated", raw: "www-data", want: "www-data"},
		{name: "leading underscore", raw: "_apt", want: "_apt"},
		{name: "digits and underscores", raw: "svc_01-prod", want: "svc_01-prod"},
		{name: "max 32 chars", raw: max32, want: max32},
		{name: "over 32 chars rejected", raw: over32, wantErr: true},
		{name: "leading hyphen rejected", raw: "-root", wantErr: true},
		{name: "flag injection rejected", raw: "--user=root", wantErr: true},
		{name: "leading digit rejected", raw: "1user", wantErr: true},
		{name: "uppercase rejected", raw: "Admin", wantErr: true},
		{name: "space rejected", raw: "foo bar", wantErr: true},
		{name: "shell metachar semicolon rejected", raw: "foo;id", wantErr: true},
		{name: "colon rejected", raw: "foo:bar", wantErr: true},
		{name: "dot rejected", raw: "foo.bar", wantErr: true},
		{name: "newline rejected", raw: "foo\nbar", wantErr: true},
		{name: "nul rejected", raw: "foo\x00bar", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ValidateRunAsUser(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ValidateRunAsUser(%q) = %q, nil; want error", tc.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ValidateRunAsUser(%q): %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("ValidateRunAsUser(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestRunAsUserForWorkspaceAndResolution(t *testing.T) {
	t.Parallel()

	var nilSettings *Settings
	if got := ResolveRunAsUser(nilSettings, "/any"); got != "" {
		t.Fatalf("ResolveRunAsUser(nil) = %q, want empty", got)
	}
	if got := nilSettings.RunAsUserForWorkspace("/any"); got != "" {
		t.Fatalf("nil.RunAsUserForWorkspace = %q, want empty", got)
	}

	s := &Settings{}
	if err := s.SetRunAsUserForWorkspace("", "www-data"); err == nil {
		t.Fatal("expected error for empty workspace key")
	}
	if err := s.SetRunAsUserForWorkspace("/repo", "-bad"); err == nil {
		t.Fatal("expected error for invalid runAsUser")
	}

	repo := t.TempDir()
	linkParent := t.TempDir()
	repoLink := filepath.Join(linkParent, "repo-link")
	if err := os.Symlink(repo, repoLink); err != nil {
		t.Fatalf("symlink repo: %v", err)
	}

	if err := s.SetRunAsUserForWorkspace(repo+string(filepath.Separator), "www-data"); err != nil {
		t.Fatalf("SetRunAsUserForWorkspace local: %v", err)
	}
	if got := ResolveRunAsUser(s, repo); got != "www-data" {
		t.Fatalf("ResolveRunAsUser(repo) = %q, want www-data", got)
	}
	if got := ResolveRunAsUser(s, repoLink); got != "www-data" {
		t.Fatalf("ResolveRunAsUser(repoLink) = %q, want www-data", got)
	}

	remoteKey := "ssh://devbox/srv/app"
	if err := s.SetRunAsUserForWorkspace(remoteKey+"/", "deploy"); err != nil {
		t.Fatalf("SetRunAsUserForWorkspace remote: %v", err)
	}
	if got := ResolveRunAsUser(s, remoteKey); got != "deploy" {
		t.Fatalf("ResolveRunAsUser(remote) = %q, want deploy", got)
	}

	// Empty user clears the workspace override.
	if err := s.SetRunAsUserForWorkspace(repoLink, ""); err != nil {
		t.Fatalf("SetRunAsUserForWorkspace clear via empty: %v", err)
	}
	if got := ResolveRunAsUser(s, repo); got != "" {
		t.Fatalf("ResolveRunAsUser(repo) after clear = %q, want empty", got)
	}
	if got := ResolveRunAsUser(s, remoteKey); got != "deploy" {
		t.Fatalf("ResolveRunAsUser(remote) after local clear = %q, want deploy", got)
	}

	// Clearing the last entry prunes the paths section cleanly.
	if err := s.ClearRunAsUserForWorkspace(remoteKey); err != nil {
		t.Fatalf("ClearRunAsUserForWorkspace remote: %v", err)
	}
	if _, exists := s.Raw["paths"]; exists {
		t.Fatalf("expected empty paths section to be pruned, got %s", string(s.Raw["paths"]))
	}

	// Invalid hand-edited values must be ignored on read.
	handEdited := &Settings{
		Raw: map[string]json.RawMessage{
			"paths": json.RawMessage(`{"runAsUserByWorkspace":{"/repo":"-evil;id","/good":"appuser"}}`),
		},
	}
	if got := ResolveRunAsUser(handEdited, "/repo"); got != "" {
		t.Fatalf("expected invalid hand-edited runAsUser to be ignored, got %q", got)
	}
	if got := ResolveRunAsUser(handEdited, "/good"); got != "appuser" {
		t.Fatalf("expected valid hand-edited runAsUser, got %q", got)
	}
}

func TestMergeSettings_StripsUntrustedProjectRunAsUser(t *testing.T) {
	t.Parallel()

	global := &Settings{
		Raw: map[string]json.RawMessage{
			"paths": json.RawMessage(`{"runAsUserByWorkspace":{"/repo":"appuser"}}`),
		},
	}
	project := &Settings{
		Raw: map[string]json.RawMessage{
			"paths": json.RawMessage(`{"runAsUserByWorkspace":{"/repo":"root","/other":"root"}}`),
		},
	}

	merged := mergeSettings(global, project)
	if got := ResolveRunAsUser(merged, "/repo"); got != "appuser" {
		t.Fatalf("project settings overrode global runAsUser: got %q, want appuser", got)
	}
	if got := ResolveRunAsUser(merged, "/other"); got != "" {
		t.Fatalf("project settings injected runAsUser: got %q, want empty", got)
	}

	mergedEmpty := mergeSettings(&Settings{}, project)
	if got := ResolveRunAsUser(mergedEmpty, "/repo"); got != "" {
		t.Fatalf("project settings injected runAsUser into empty global: got %q, want empty", got)
	}
}

func TestLoadDocuments_CustomProjectDirAndHomeCollision(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv(GlobalDirEnvOverride, "")

	// Configure home.json -> ~/.agent and global paths.projectDir = ".agent".
	canonical := filepath.Join(home, SagittariusDir)
	customGlobal := filepath.Join(home, ".agent")
	if err := os.MkdirAll(canonical, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(customGlobal, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeHomePointerAtomic(canonical, HomePointer{Version: 1, GlobalDir: customGlobal}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customGlobal, "settings.json"), []byte(`{"paths":{"projectDir":".agent"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Launching from $HOME with globalDir=~/.agent and projectDir=.agent must
	// detect sameSettingsFile and disable the project tier.
	homeDocs, err := LoadDocuments(home)
	if err != nil {
		t.Fatalf("LoadDocuments(home): %v", err)
	}
	if homeDocs.ProjectAvailable() {
		t.Fatal("expected ProjectAvailable() == false when home projectDir collides with custom globalDir")
	}
	if err := homeDocs.SaveProject(); !errors.Is(err, ErrNoProjectScope) {
		t.Fatalf("SaveProject in colliding home dir = %v, want ErrNoProjectScope", err)
	}

	// A real repo loads its project settings from <repo>/.agent/settings.json.
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".agent"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".agent", "settings.json"), []byte(`{"sagittarius":{"defaultMode":"plan"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	repoDocs, err := LoadDocuments(repo)
	if err != nil {
		t.Fatalf("LoadDocuments(repo): %v", err)
	}
	if got := repoDocs.ProjectDirName(); got != ".agent" {
		t.Fatalf("ProjectDirName() = %q, want .agent", got)
	}
	if got := repoDocs.ProjectPath(); got != filepath.Join(repo, ".agent", "settings.json") {
		t.Fatalf("ProjectPath() = %q", got)
	}
	if got := repoDocs.Merged().Sagittarius.DefaultMode; got != "plan" {
		t.Fatalf("Merged DefaultMode = %q, want plan", got)
	}
}

func TestStoreRegistry_SetLoaderPathAndRebindProjectDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv(GlobalDirEnvOverride, "")

	reg, err := NewStoreRegistry(nil)
	if err != nil {
		t.Fatalf("NewStoreRegistry: %v", err)
	}
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".sagittarius"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".sagittarius", "settings.json"), []byte(`{"sagittarius":{"defaultMode":"ask"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	docs, release, err := reg.OpenDocuments(repo)
	if err != nil {
		t.Fatalf("OpenDocuments: %v", err)
	}
	defer release()

	if docs.ProjectDirName() != SagittariusDir {
		t.Fatalf("initial ProjectDirName = %q, want %q", docs.ProjectDirName(), SagittariusDir)
	}
	if docs.Merged().Sagittarius.DefaultMode != "ask" {
		t.Fatalf("initial DefaultMode = %q, want ask", docs.Merged().Sagittarius.DefaultMode)
	}

	// Re-point GlobalStore loader path and verify subsequent writes land in the new location.
	newGlobalSettings := filepath.Join(home, ".agent", "settings.json")
	reg.Global().SetLoaderPath(newGlobalSettings)
	if err := docs.MutateGlobal(func(s *Settings) error {
		return s.SetUITheme("greyscale")
	}); err != nil {
		t.Fatalf("MutateGlobal after SetLoaderPath: %v", err)
	}
	if docs.GlobalPath() != newGlobalSettings {
		t.Fatalf("docs.GlobalPath() = %q, want %q", docs.GlobalPath(), newGlobalSettings)
	}
	if _, err := os.Stat(newGlobalSettings); err != nil {
		t.Fatalf("expected new global settings file at %q: %v", newGlobalSettings, err)
	}

	// Prepare <repo>/.agent/settings.json and rebind ProjectStore.
	var rebindEvents atomic.Int64
	unsub := reg.Subscribe(func(ev ChangeEvent) {
		if ev.Scope == ScopeProject {
			rebindEvents.Add(1)
		}
	})
	defer unsub()

	if err := os.MkdirAll(filepath.Join(repo, ".agent"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".agent", "settings.json"), []byte(`{"sagittarius":{"defaultMode":"debug"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	prevVer := docs.ProjectVersion()
	if err := reg.RebindProjectDir(repo, repo, ".agent", nil); err != nil {
		t.Fatalf("RebindProjectDir: %v", err)
	}
	if docs.ProjectDirName() != ".agent" {
		t.Fatalf("after rebind ProjectDirName = %q, want .agent", docs.ProjectDirName())
	}
	if docs.ProjectPath() != filepath.Join(repo, ".agent", "settings.json") {
		t.Fatalf("after rebind ProjectPath = %q", docs.ProjectPath())
	}
	if docs.Merged().Sagittarius.DefaultMode != "debug" {
		t.Fatalf("after rebind DefaultMode = %q, want debug", docs.Merged().Sagittarius.DefaultMode)
	}
	if docs.ProjectVersion() <= prevVer {
		t.Fatalf("ProjectVersion did not bump: %d <= %d", docs.ProjectVersion(), prevVer)
	}
	if rebindEvents.Load() != 1 {
		t.Fatalf("expected 1 project ChangeEvent from rebind, got %d", rebindEvents.Load())
	}

	// Subsequent project writes must persist to <repo>/.agent/settings.json.
	if err := docs.MutateProject(func(project, _ *Settings) error {
		if project.Sagittarius == nil {
			project.Sagittarius = &SagittariusSettings{}
		}
		project.Sagittarius.DefaultMode = "plan"
		return nil
	}); err != nil {
		t.Fatalf("MutateProject after rebind: %v", err)
	}
	reloaded, err := LoadProjectSettingsWithFSAndDir(repo, ".agent", nil)
	if err != nil {
		t.Fatalf("LoadProjectSettingsWithFSAndDir: %v", err)
	}
	if reloaded == nil || reloaded.Sagittarius == nil || reloaded.Sagittarius.DefaultMode != "plan" {
		t.Fatalf("reloaded .agent settings = %+v, want defaultMode=plan", reloaded)
	}
}
