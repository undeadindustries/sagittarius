package daemon

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func startPathsTestDaemon(t *testing.T) (context.Context, *Server, *client.Client, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_DIR", "")
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)

	srv, err := NewServer(ServerOptions{
		SkipLoginShellEnv: true,
		CoalesceWindow:    5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	c1, c2 := net.Pipe()
	go srv.ServeStream(ctx, c1)
	cli := client.New(c2)
	go func() { _ = cli.Serve(ctx) }()
	t.Cleanup(func() { _ = cli.Close() })

	if _, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "paths-test", Version: "1"}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	return ctx, srv, cli, home
}

func findSettingRow(t *testing.T, rows []protocol.SettingValueRow, key string) protocol.SettingValueRow {
	t.Helper()
	for _, r := range rows {
		if r.Key == key {
			return r
		}
	}
	t.Fatalf("setting row %q not found in %d rows", key, len(rows))
	return protocol.SettingValueRow{}
}

func TestDaemonSettingsPaths_GlobalDirMoveAndMoveBack(t *testing.T) {
	ctx, _, cli, home := startPathsTestDaemon(t)

	// Seed files inside canonical ~/.sagittarius.
	canonicalDir := filepath.Join(home, ".sagittarius")
	if err := os.WriteFile(filepath.Join(canonicalDir, "AGENTS.md"), []byte("global rules\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(canonicalDir, "MEMORY.md"), []byte("- (2026-12-15) remember me\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Verify initial settings/get metadata and paths rows.
	getRes, err := cli.SettingsGet(ctx, "global", "")
	if err != nil {
		t.Fatalf("SettingsGet(global): %v", err)
	}
	if getRes.GlobalDirDisplay != "~/.sagittarius" {
		t.Fatalf("initial GlobalDirDisplay = %q, want %q", getRes.GlobalDirDisplay, "~/.sagittarius")
	}
	if getRes.ProjectDirName != ".sagittarius" {
		t.Fatalf("initial ProjectDirName = %q, want %q", getRes.ProjectDirName, ".sagittarius")
	}
	gdRow := findSettingRow(t, getRes.Rows, config.GlobalDirSettingKey)
	if !gdRow.GlobalOnly || gdRow.DefinedHere || gdRow.Value != "" {
		t.Fatalf("initial paths.globalDir row = %+v, want globalOnly=true definedHere=false value=\"\"", gdRow)
	}

	// Move global dir to ~/.agent.
	setRes, err := cli.SettingsSet(ctx, protocol.SettingsSetParams{
		Scope: "global",
		Key:   config.GlobalDirSettingKey,
		Value: "~/.agent",
	})
	if err != nil {
		t.Fatalf("SettingsSet(paths.globalDir=~/.agent): %v", err)
	}
	if !setRes.RestartRequired {
		t.Fatal("expected RestartRequired=true after moving paths.globalDir")
	}
	if !strings.Contains(setRes.Notice, "~/.agent") {
		t.Fatalf("Notice = %q, want mention of ~/.agent", setRes.Notice)
	}

	customDir := filepath.Join(home, ".agent")
	if data, err := os.ReadFile(filepath.Join(customDir, "AGENTS.md")); err != nil || string(data) != "global rules\n" {
		t.Fatalf("AGENTS.md in ~/.agent = (%q, %v), want %q", string(data), err, "global rules\n")
	}
	if data, err := os.ReadFile(filepath.Join(customDir, "MEMORY.md")); err != nil || !strings.Contains(string(data), "remember me") {
		t.Fatalf("MEMORY.md in ~/.agent = (%q, %v)", string(data), err)
	}
	if _, err := os.Stat(filepath.Join(canonicalDir, config.HomePointerFileName)); err != nil {
		t.Fatalf("expected home.json in canonical dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(canonicalDir, "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("canonical settings.json should have moved out, stat err = %v", err)
	}

	// Follow-up settings/set must write to ~/.agent/settings.json (zero split-brain).
	if _, err := cli.SettingsSet(ctx, protocol.SettingsSetParams{
		Scope: "global",
		Key:   "ui.hideBanner",
		Value: "true",
	}); err != nil {
		t.Fatalf("follow-up SettingsSet(ui.hideBanner): %v", err)
	}
	if _, err := os.Stat(filepath.Join(canonicalDir, "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("split-brain: follow-up write recreated canonical settings.json (err=%v)", err)
	}
	customSettings, err := os.ReadFile(filepath.Join(customDir, "settings.json"))
	if err != nil {
		t.Fatalf("read ~/.agent/settings.json: %v", err)
	}
	if !strings.Contains(string(customSettings), `"hideBanner": true`) {
		t.Fatalf("~/.agent/settings.json missing hideBanner update:\n%s", string(customSettings))
	}

	// settings/get now reports ~/.agent.
	getAfter, err := cli.SettingsGet(ctx, "global", "")
	if err != nil {
		t.Fatalf("SettingsGet after move: %v", err)
	}
	if getAfter.GlobalDirDisplay != "~/.agent" {
		t.Fatalf("GlobalDirDisplay after move = %q, want ~/.agent", getAfter.GlobalDirDisplay)
	}
	gdAfter := findSettingRow(t, getAfter.Rows, config.GlobalDirSettingKey)
	if !gdAfter.DefinedHere || gdAfter.Value != "~/.agent" {
		t.Fatalf("paths.globalDir row after move = %+v, want DefinedHere=true Value=~/.agent", gdAfter)
	}

	// Clear paths.globalDir -> moves everything BACK to ~/.sagittarius and deletes home.json.
	clearRes, err := cli.SettingsClear(ctx, protocol.SettingsClearParams{
		Scope: "global",
		Key:   config.GlobalDirSettingKey,
	})
	if err != nil {
		t.Fatalf("SettingsClear(paths.globalDir): %v", err)
	}
	if !clearRes.RestartRequired || clearRes.Notice == "" {
		t.Fatalf("expected RestartRequired=true and Notice on clear, got %+v", clearRes)
	}
	if _, err := os.Stat(filepath.Join(canonicalDir, config.HomePointerFileName)); !os.IsNotExist(err) {
		t.Fatalf("home.json should be removed on clear, stat err = %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(canonicalDir, "AGENTS.md")); err != nil || string(data) != "global rules\n" {
		t.Fatalf("restored AGENTS.md = (%q, %v)", string(data), err)
	}
	restoredSettings, err := os.ReadFile(filepath.Join(canonicalDir, "settings.json"))
	if err != nil {
		t.Fatalf("read restored settings.json: %v", err)
	}
	if !strings.Contains(string(restoredSettings), `"hideBanner": true`) {
		t.Fatalf("restored settings.json lost hideBanner written while in ~/.agent:\n%s", string(restoredSettings))
	}
	if _, err := os.Stat(customDir); !os.IsNotExist(err) {
		t.Fatalf("empty custom dir %s should be cleaned up after move-back, stat err = %v", customDir, err)
	}
}

func TestDaemonSettingsPaths_ProjectScopeOverrideTrashAndRestore(t *testing.T) {
	ctx, srv, cli, _ := startPathsTestDaemon(t)

	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".sagittarius"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".sagittarius", "settings.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".sagittarius", "MEMORY.md"), []byte("- (2026-12-15) repo fact\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "hello.txt"), []byte("hello world\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	sess, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}

	// Verify initial project-scope row inherits default.
	getInit, err := cli.SettingsGet(ctx, "project", repo)
	if err != nil {
		t.Fatalf("SettingsGet(project): %v", err)
	}
	if getInit.ProjectDirName != ".sagittarius" {
		t.Fatalf("initial ProjectDirName = %q, want .sagittarius", getInit.ProjectDirName)
	}
	pdInit := findSettingRow(t, getInit.Rows, config.ProjectDirSettingKey)
	if pdInit.DefinedHere || !pdInit.Inherited || pdInit.Value != "" || pdInit.MergedValue != ".sagittarius" {
		t.Fatalf("initial project paths.projectDir = %+v", pdInit)
	}

	// Set project-scope override to ".custom".
	setRes, err := cli.SettingsSet(ctx, protocol.SettingsSetParams{
		Scope: "project",
		Root:  repo,
		Key:   config.ProjectDirSettingKey,
		Value: ".custom",
	})
	if err != nil {
		t.Fatalf("SettingsSet(project paths.projectDir=.custom): %v", err)
	}
	if !strings.Contains(setRes.Notice, ".custom") {
		t.Fatalf("Notice = %q, want mention of .custom", setRes.Notice)
	}

	// Zero .sagittarius/ left in repo; files live under .custom/.
	if _, err := os.Stat(filepath.Join(repo, ".sagittarius")); !os.IsNotExist(err) {
		t.Fatalf(".sagittarius should not remain in repo, stat err = %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(repo, ".custom", "MEMORY.md")); err != nil || !strings.Contains(string(data), "repo fact") {
		t.Fatalf(".custom/MEMORY.md = (%q, %v)", string(data), err)
	}

	// Live session Runner immediately tracks ".custom".
	srv.mu.Lock()
	ms := srv.sessions[sess.SessionID]
	srv.mu.Unlock()
	if ms == nil || ms.eng == nil || ms.eng.Runner.ProjectDirName() != ".custom" {
		t.Fatalf("live Runner.ProjectDirName() = %q, want .custom", ms.eng.Runner.ProjectDirName())
	}

	// settings/get reflects .custom override.
	getCustom, err := cli.SettingsGet(ctx, "project", repo)
	if err != nil {
		t.Fatalf("SettingsGet after project override: %v", err)
	}
	if getCustom.ProjectDirName != ".custom" {
		t.Fatalf("ProjectDirName = %q, want .custom", getCustom.ProjectDirName)
	}
	pdCustom := findSettingRow(t, getCustom.Rows, config.ProjectDirSettingKey)
	if !pdCustom.DefinedHere || pdCustom.Inherited || pdCustom.Value != ".custom" {
		t.Fatalf("project paths.projectDir after set = %+v", pdCustom)
	}

	// fs/trash must write under <repo>/.custom/trash and fs/list must hide .custom/trash.
	ref := protocol.FSRef{Root: repo}
	trashRes, err := cli.FSTrash(ctx, protocol.FSTrashParams{
		Ref:   ref,
		Paths: []string{"hello.txt"},
	})
	if err != nil {
		t.Fatalf("FSTrash: %v", err)
	}
	if len(trashRes.Items) != 1 {
		t.Fatalf("FSTrash items = %d, want 1", len(trashRes.Items))
	}
	if _, err := os.Stat(filepath.Join(repo, ".custom", "trash")); err != nil {
		t.Fatalf("expected .custom/trash to exist: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".sagittarius")); !os.IsNotExist(err) {
		t.Fatalf("FSTrash recreated .sagittarius (err=%v)", err)
	}

	listRes, err := cli.FSList(ctx, protocol.FSListParams{Ref: ref, Path: ".custom"})
	if err != nil {
		t.Fatalf("FSList(.custom): %v", err)
	}
	var names []string
	for _, e := range listRes.Entries {
		names = append(names, e.Name)
	}
	if slices.Contains(names, "trash") {
		t.Fatalf("FSList(.custom) exposed hidden trash dir: %v", names)
	}

	// Clear project-scope override -> moves everything back to .sagittarius.
	clearRes, err := cli.SettingsClear(ctx, protocol.SettingsClearParams{
		Scope: "project",
		Root:  repo,
		Key:   config.ProjectDirSettingKey,
	})
	if err != nil {
		t.Fatalf("SettingsClear(project paths.projectDir): %v", err)
	}
	if clearRes.Notice == "" {
		t.Fatal("expected non-empty Notice when clearing project paths.projectDir")
	}
	if _, err := os.Stat(filepath.Join(repo, ".custom")); !os.IsNotExist(err) {
		t.Fatalf(".custom should be removed after clear, stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".sagittarius", "MEMORY.md")); err != nil {
		t.Fatalf("expected .sagittarius/MEMORY.md restored: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".sagittarius", "trash")); err != nil {
		t.Fatalf("expected .sagittarius/trash restored: %v", err)
	}
	if ms.eng.Runner.ProjectDirName() != ".sagittarius" {
		t.Fatalf("live Runner.ProjectDirName() after clear = %q, want .sagittarius", ms.eng.Runner.ProjectDirName())
	}
}

func TestDaemonSettingsPaths_GlobalProjectDirMigratesRegisteredProjects(t *testing.T) {
	ctx, _, cli, _ := startPathsTestDaemon(t)

	repoA := t.TempDir()
	repoB := t.TempDir()
	repoPinned := t.TempDir()

	for _, r := range []string{repoA, repoB, repoPinned} {
		if err := os.MkdirAll(filepath.Join(r, ".sagittarius"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(r, ".sagittarius", "MEMORY.md"), []byte("- (2026-12-15) fact\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := cli.ProjectOpen(ctx, r); err != nil {
			t.Fatalf("ProjectOpen(%s): %v", r, err)
		}
	}

	// Pin repoPinned to its own per-project override ".pinned".
	if _, err := cli.SettingsSet(ctx, protocol.SettingsSetParams{
		Scope: "project",
		Root:  repoPinned,
		Key:   config.ProjectDirSettingKey,
		Value: ".pinned",
	}); err != nil {
		t.Fatalf("pin repoPinned: %v", err)
	}

	// Change global paths.projectDir to ".agent".
	setRes, err := cli.SettingsSet(ctx, protocol.SettingsSetParams{
		Scope: "global",
		Key:   config.ProjectDirSettingKey,
		Value: ".agent",
	})
	if err != nil {
		t.Fatalf("SettingsSet(global paths.projectDir=.agent): %v", err)
	}
	if !strings.Contains(setRes.Notice, "2 projects migrated") {
		t.Fatalf("Notice = %q, want mention of 2 projects migrated", setRes.Notice)
	}
	for _, r := range []string{repoA, repoB} {
		if _, err := os.Stat(filepath.Join(r, ".agent", "MEMORY.md")); err != nil {
			t.Fatalf("expected %s/.agent/MEMORY.md: %v", r, err)
		}
		if _, err := os.Stat(filepath.Join(r, ".sagittarius")); !os.IsNotExist(err) {
			t.Fatalf("expected %s/.sagittarius removed, stat err = %v", r, err)
		}
	}
	// repoPinned must remain at .pinned.
	if _, err := os.Stat(filepath.Join(repoPinned, ".pinned", "MEMORY.md")); err != nil {
		t.Fatalf("expected repoPinned/.pinned/MEMORY.md untouched: %v", err)
	}

	// Clear global paths.projectDir -> restores repoA & repoB to .sagittarius.
	clearRes, err := cli.SettingsClear(ctx, protocol.SettingsClearParams{
		Scope: "global",
		Key:   config.ProjectDirSettingKey,
	})
	if err != nil {
		t.Fatalf("SettingsClear(global paths.projectDir): %v", err)
	}
	if !strings.Contains(clearRes.Notice, "2 projects migrated") {
		t.Fatalf("clear Notice = %q, want mention of 2 projects migrated", clearRes.Notice)
	}
	for _, r := range []string{repoA, repoB} {
		if _, err := os.Stat(filepath.Join(r, ".sagittarius", "MEMORY.md")); err != nil {
			t.Fatalf("expected %s/.sagittarius/MEMORY.md restored: %v", r, err)
		}
		if _, err := os.Stat(filepath.Join(r, ".agent")); !os.IsNotExist(err) {
			t.Fatalf("expected %s/.agent removed after clear, stat err = %v", r, err)
		}
	}
	if _, err := os.Stat(filepath.Join(repoPinned, ".pinned", "MEMORY.md")); err != nil {
		t.Fatalf("expected repoPinned/.pinned/MEMORY.md still untouched: %v", err)
	}
}

func TestDaemonSettingsPaths_RejectsDuringActiveTurn(t *testing.T) {
	ctx, srv, cli, home := startPathsTestDaemon(t)

	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".sagittarius"), 0o700); err != nil {
		t.Fatal(err)
	}
	sess, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: repo})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}

	srv.mu.Lock()
	ms := srv.sessions[sess.SessionID]
	srv.mu.Unlock()
	if ms == nil {
		t.Fatal("managedSession not found")
	}

	ms.mu.Lock()
	ms.activeTurnID = "turn-busy"
	ms.mu.Unlock()
	defer func() {
		ms.mu.Lock()
		ms.activeTurnID = ""
		ms.mu.Unlock()
	}()

	cases := []struct {
		name string
		call func() error
	}{
		{
			name: "set paths.globalDir",
			call: func() error {
				_, err := cli.SettingsSet(ctx, protocol.SettingsSetParams{
					Scope: "global",
					Key:   config.GlobalDirSettingKey,
					Value: "~/.agent",
				})
				return err
			},
		},
		{
			name: "clear paths.globalDir",
			call: func() error {
				_, err := cli.SettingsClear(ctx, protocol.SettingsClearParams{
					Scope: "global",
					Key:   config.GlobalDirSettingKey,
				})
				return err
			},
		},
		{
			name: "set paths.projectDir project",
			call: func() error {
				_, err := cli.SettingsSet(ctx, protocol.SettingsSetParams{
					Scope: "project",
					Root:  repo,
					Key:   config.ProjectDirSettingKey,
					Value: ".custom",
				})
				return err
			},
		},
		{
			name: "clear paths.projectDir global",
			call: func() error {
				_, err := cli.SettingsClear(ctx, protocol.SettingsClearParams{
					Scope: "global",
					Key:   config.ProjectDirSettingKey,
				})
				return err
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			if !client.IsRPCErrorCode(err, protocol.ErrCodeTurnInProgress) {
				t.Fatalf("%s: err = %v, want ErrCodeTurnInProgress (%d)", tc.name, err, protocol.ErrCodeTurnInProgress)
			}
		})
	}

	if _, err := os.Stat(filepath.Join(home, ".agent")); !os.IsNotExist(err) {
		t.Fatalf("rejected globalDir migration created ~/.agent (err=%v)", err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".custom")); !os.IsNotExist(err) {
		t.Fatalf("rejected projectDir migration created .custom (err=%v)", err)
	}
}
