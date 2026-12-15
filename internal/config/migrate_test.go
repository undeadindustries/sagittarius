package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func mustWriteTestFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatalf("mkdir %q: %v", filepath.Dir(p), err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatalf("write %q: %v", p, err)
	}
}

func mustReadTestFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %q: %v", p, err)
	}
	return string(b)
}

func assertNotExist(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected %q not to exist, got err=%v", p, err)
	}
}

func TestMigrateGlobalDir_RoundTrip(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv(GlobalDirEnvOverride, "")

	canonical := filepath.Join(home, SagittariusDir)
	mustWriteTestFile(t, filepath.Join(canonical, "settings.json"), `{"ui":{"theme":"greyscale"}}`)
	mustWriteTestFile(t, filepath.Join(canonical, "AGENTS.md"), "# rules")
	mustWriteTestFile(t, filepath.Join(canonical, "skills", "my-skill", "SKILL.md"), "skill body")
	mustWriteTestFile(t, filepath.Join(canonical, "tmp", "slug1", "chats", "s1.jsonl"), "{}\n")
	// Live daemon socket dir must stay in canonical ~/.sagittarius/run.
	mustWriteTestFile(t, filepath.Join(canonical, "run", "daemon.lock"), "pid=1")

	// 1. ~/.sagittarius -> ~/.agent
	res1, err := MigrateGlobalDir("~/.agent")
	if err != nil {
		t.Fatalf("MigrateGlobalDir(~/.agent): %v", err)
	}
	agentDir := filepath.Join(home, ".agent")
	if !res1.Changed || res1.OldDir != canonical || res1.NewDir != agentDir {
		t.Fatalf("unexpected res1: %+v", res1)
	}
	if got := mustReadTestFile(t, filepath.Join(agentDir, "settings.json")); !strings.Contains(got, "greyscale") {
		t.Fatalf("moved settings.json = %q", got)
	}
	if got := mustReadTestFile(t, filepath.Join(agentDir, "skills", "my-skill", "SKILL.md")); got != "skill body" {
		t.Fatalf("moved skill = %q", got)
	}
	if got := mustReadTestFile(t, filepath.Join(canonical, "run", "daemon.lock")); got != "pid=1" {
		t.Fatalf("run/daemon.lock should remain untouched: %q", got)
	}
	assertNotExist(t, filepath.Join(canonical, "settings.json"))

	ptrPath, _ := HomePointerPath()
	ptr, ok := readHomePointer(ptrPath)
	if !ok || ptr.Version != 1 || ptr.GlobalDir != agentDir {
		t.Fatalf("unexpected home.json after step 1: ok=%v ptr=%+v", ok, ptr)
	}
	if resolved, err := ResolveSagittariusDir(); err != nil || resolved != agentDir {
		t.Fatalf("ResolveSagittariusDir = (%q, %v), want %q", resolved, err, agentDir)
	}

	// Same-path migration is a clean no-op.
	noopRes, err := MigrateGlobalDir("~/.agent")
	if err != nil || noopRes.Changed {
		t.Fatalf("same-path migration = (%+v, %v), want Changed=false, nil", noopRes, err)
	}

	// 2. ~/.agent -> ~/.other
	otherDir := filepath.Join(home, ".other")
	res2, err := MigrateGlobalDir(otherDir)
	if err != nil {
		t.Fatalf("MigrateGlobalDir(~/.other): %v", err)
	}
	if !res2.Changed || res2.OldDir != agentDir || res2.NewDir != otherDir {
		t.Fatalf("unexpected res2: %+v", res2)
	}
	if got := mustReadTestFile(t, filepath.Join(otherDir, "AGENTS.md")); got != "# rules" {
		t.Fatalf("moved AGENTS.md = %q", got)
	}
	// Empty ~/.agent should be removed.
	assertNotExist(t, agentDir)

	// 3. Reset back to canonical ~/.sagittarius
	res3, err := MigrateGlobalDir("")
	if err != nil {
		t.Fatalf("MigrateGlobalDir(reset): %v", err)
	}
	if !res3.Changed || res3.OldDir != otherDir || res3.NewDir != canonical {
		t.Fatalf("unexpected res3: %+v", res3)
	}
	if got := mustReadTestFile(t, filepath.Join(canonical, "settings.json")); !strings.Contains(got, "greyscale") {
		t.Fatalf("restored settings.json = %q", got)
	}
	if got := mustReadTestFile(t, filepath.Join(canonical, "tmp", "slug1", "chats", "s1.jsonl")); got != "{}\n" {
		t.Fatalf("restored chat = %q", got)
	}
	assertNotExist(t, ptrPath)
	assertNotExist(t, otherDir)
}

func TestMigrateGlobalDir_SharedTargetPreservesOtherToolFiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv(GlobalDirEnvOverride, "")

	canonical := filepath.Join(home, SagittariusDir)
	agentDir := filepath.Join(home, ".agent")

	// Pre-populate ~/.agent with another tool's files, including a sibling skill.
	mustWriteTestFile(t, filepath.Join(agentDir, "other-tool.conf"), "other=1")
	mustWriteTestFile(t, filepath.Join(agentDir, "skills", "other-skill", "README.md"), "other skill")

	// Populate ~/.sagittarius with Sagittarius files.
	mustWriteTestFile(t, filepath.Join(canonical, "settings.json"), `{}`)
	mustWriteTestFile(t, filepath.Join(canonical, "skills", "my-skill", "SKILL.md"), "sag skill")

	if _, err := MigrateGlobalDir("~/.agent"); err != nil {
		t.Fatalf("MigrateGlobalDir(~/.agent): %v", err)
	}

	// Verify both tools' files coexist and ManagedEntries recorded skills/my-skill (not whole skills).
	if got := mustReadTestFile(t, filepath.Join(agentDir, "other-tool.conf")); got != "other=1" {
		t.Fatalf("other-tool.conf corrupted: %q", got)
	}
	if got := mustReadTestFile(t, filepath.Join(agentDir, "skills", "other-skill", "README.md")); got != "other skill" {
		t.Fatalf("other-skill corrupted: %q", got)
	}
	if got := mustReadTestFile(t, filepath.Join(agentDir, "skills", "my-skill", "SKILL.md")); got != "sag skill" {
		t.Fatalf("my-skill missing: %q", got)
	}

	ptrPath, _ := HomePointerPath()
	ptr, ok := readHomePointer(ptrPath)
	if !ok {
		t.Fatal("missing home.json")
	}
	if !slices.Contains(ptr.ManagedEntries, "skills/my-skill") {
		t.Fatalf("ManagedEntries = %v, want skills/my-skill", ptr.ManagedEntries)
	}
	if slices.Contains(ptr.ManagedEntries, "skills") {
		t.Fatalf("ManagedEntries = %v must NOT claim whole shared skills dir", ptr.ManagedEntries)
	}

	// Move back to ~/.sagittarius: only Sagittarius files move; other tool's files stay untouched!
	if _, err := MigrateGlobalDir(""); err != nil {
		t.Fatalf("MigrateGlobalDir(reset): %v", err)
	}
	if got := mustReadTestFile(t, filepath.Join(canonical, "skills", "my-skill", "SKILL.md")); got != "sag skill" {
		t.Fatalf("restored my-skill = %q", got)
	}
	if got := mustReadTestFile(t, filepath.Join(agentDir, "other-tool.conf")); got != "other=1" {
		t.Fatalf("other-tool.conf should survive move-back: %q", got)
	}
	if got := mustReadTestFile(t, filepath.Join(agentDir, "skills", "other-skill", "README.md")); got != "other skill" {
		t.Fatalf("other-skill should survive move-back: %q", got)
	}
	assertNotExist(t, filepath.Join(agentDir, "skills", "my-skill"))
	assertNotExist(t, filepath.Join(agentDir, "settings.json"))
}

func TestMigrateGlobalDir_ConflictFailsClosedAndIdenticalDedupes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv(GlobalDirEnvOverride, "")

	canonical := filepath.Join(home, SagittariusDir)
	agentDir := filepath.Join(home, ".agent")

	mustWriteTestFile(t, filepath.Join(canonical, "settings.json"), `{"a":1}`)
	mustWriteTestFile(t, filepath.Join(canonical, "AGENTS.md"), "version A")
	mustWriteTestFile(t, filepath.Join(agentDir, "AGENTS.md"), "version B")

	// Conflicting AGENTS.md must fail closed before moving settings.json.
	_, err := MigrateGlobalDir("~/.agent")
	if !errors.Is(err, ErrMigrationConflict) {
		t.Fatalf("expected ErrMigrationConflict, got %v", err)
	}
	if !strings.Contains(err.Error(), "AGENTS.md") {
		t.Fatalf("conflict error should name AGENTS.md: %v", err)
	}
	if got := mustReadTestFile(t, filepath.Join(canonical, "settings.json")); got != `{"a":1}` {
		t.Fatalf("settings.json should not have moved on conflict: %q", got)
	}
	assertNotExist(t, filepath.Join(agentDir, "settings.json"))
	assertNotExist(t, filepath.Join(canonical, HomePointerFileName))

	// Make AGENTS.md byte-identical: migration should now dedupe and succeed.
	mustWriteTestFile(t, filepath.Join(agentDir, "AGENTS.md"), "version A")
	res, err := MigrateGlobalDir("~/.agent")
	if err != nil {
		t.Fatalf("MigrateGlobalDir with identical AGENTS.md: %v", err)
	}
	if !res.Changed {
		t.Fatal("expected Changed=true")
	}
	assertNotExist(t, filepath.Join(canonical, "AGENTS.md"))
	if got := mustReadTestFile(t, filepath.Join(agentDir, "AGENTS.md")); got != "version A" {
		t.Fatalf("deduped AGENTS.md = %q", got)
	}
}

func TestMigrateGlobalDir_RejectsNestedDirectories(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv(GlobalDirEnvOverride, "")

	nested := filepath.Join(home, SagittariusDir, "nested")
	if _, err := MigrateGlobalDir(nested); err == nil {
		t.Fatal("expected nested target directory to be rejected")
	}
}

func TestMigrateGlobalDir_EXDEVFallbackAndMidMoveRollback(t *testing.T) {
	t.Run("EXDEV cross-device fallback", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("SAGITTARIUS_HOME", home)
		t.Setenv(GlobalDirEnvOverride, "")

		canonical := filepath.Join(home, SagittariusDir)
		mustWriteTestFile(t, filepath.Join(canonical, "settings.json"), `{"ok":true}`)
		mustWriteTestFile(t, filepath.Join(canonical, "skills", "s1", "SKILL.md"), "hello")

		mover := osMover{
			renameFn: func(oldPath, newPath string) error {
				return &os.LinkError{Op: "rename", Old: oldPath, New: newPath, Err: syscall.EXDEV}
			},
		}
		res, err := migrateGlobalDirWithMover("~/.agent", mover)
		if err != nil {
			t.Fatalf("EXDEV migration failed: %v", err)
		}
		if !res.Changed {
			t.Fatal("expected Changed=true")
		}
		agentDir := filepath.Join(home, ".agent")
		if got := mustReadTestFile(t, filepath.Join(agentDir, "settings.json")); got != `{"ok":true}` {
			t.Fatalf("copied settings.json = %q", got)
		}
		if got := mustReadTestFile(t, filepath.Join(agentDir, "skills", "s1", "SKILL.md")); got != "hello" {
			t.Fatalf("copied skill = %q", got)
		}
		assertNotExist(t, filepath.Join(canonical, "settings.json"))
		assertNotExist(t, filepath.Join(canonical, "skills"))
	})

	t.Run("mid-move failure rolls back cleanly", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("SAGITTARIUS_HOME", home)
		t.Setenv(GlobalDirEnvOverride, "")

		canonical := filepath.Join(home, SagittariusDir)
		mustWriteTestFile(t, filepath.Join(canonical, "AGENTS.md"), "rules")
		mustWriteTestFile(t, filepath.Join(canonical, "settings.json"), `{"v":1}`)

		calls := 0
		mover := osMover{
			renameFn: func(oldPath, newPath string) error {
				calls++
				if calls == 2 {
					return errors.New("injected disk failure")
				}
				return os.Rename(oldPath, newPath)
			},
		}
		if _, err := migrateGlobalDirWithMover("~/.agent", mover); err == nil {
			t.Fatal("expected injected error")
		}
		// Both files must be restored in canonical dir, new dir removed, no home.json.
		if got := mustReadTestFile(t, filepath.Join(canonical, "AGENTS.md")); got != "rules" {
			t.Fatalf("AGENTS.md not rolled back: %q", got)
		}
		if got := mustReadTestFile(t, filepath.Join(canonical, "settings.json")); got != `{"v":1}` {
			t.Fatalf("settings.json not rolled back: %q", got)
		}
		assertNotExist(t, filepath.Join(home, ".agent"))
		assertNotExist(t, filepath.Join(canonical, HomePointerFileName))
	})
}

func TestMigrateProjectDir_LocalRoundTripAndSharedDir(t *testing.T) {
	t.Parallel()

	repo := t.TempDir()
	mustWriteTestFile(t, filepath.Join(repo, ".sagittarius", "settings.json"), `{"sagittarius":{"defaultMode":"plan"}}`)
	mustWriteTestFile(t, filepath.Join(repo, ".sagittarius", "MEMORY.md"), "- note")
	mustWriteTestFile(t, filepath.Join(repo, ".sagittarius", "skills", "local-skill", "SKILL.md"), "body")
	mustWriteTestFile(t, filepath.Join(repo, ".sagittarius", "trash", "t-abc"), "deleted")

	// Pre-populate .agent with an unrelated file from another tool.
	mustWriteTestFile(t, filepath.Join(repo, ".agent", "unrelated.txt"), "keep me")

	// 1. .sagittarius -> .agent
	res1, err := MigrateProjectDir(repo, ".sagittarius", ".agent", nil)
	if err != nil {
		t.Fatalf("MigrateProjectDir(.sagittarius -> .agent): %v", err)
	}
	if !res1.Changed {
		t.Fatal("expected Changed=true")
	}
	// Zero .sagittarius folder left in repo!
	assertNotExist(t, filepath.Join(repo, ".sagittarius"))
	if got := mustReadTestFile(t, filepath.Join(repo, ".agent", "MEMORY.md")); got != "- note" {
		t.Fatalf("moved MEMORY.md = %q", got)
	}
	if got := mustReadTestFile(t, filepath.Join(repo, ".agent", "unrelated.txt")); got != "keep me" {
		t.Fatalf("unrelated.txt lost: %q", got)
	}

	// 2. .agent -> .custom (only canonical project entries move; unrelated.txt stays in .agent)
	res2, err := MigrateProjectDir(repo, ".agent", ".custom", nil)
	if err != nil {
		t.Fatalf("MigrateProjectDir(.agent -> .custom): %v", err)
	}
	if !res2.Changed {
		t.Fatal("expected Changed=true")
	}
	if got := mustReadTestFile(t, filepath.Join(repo, ".custom", "skills", "local-skill", "SKILL.md")); got != "body" {
		t.Fatalf("moved skill = %q", got)
	}
	if got := mustReadTestFile(t, filepath.Join(repo, ".agent", "unrelated.txt")); got != "keep me" {
		t.Fatalf("unrelated.txt should stay in .agent: %q", got)
	}
	assertNotExist(t, filepath.Join(repo, ".agent", "settings.json"))

	// 3. Conflict fails closed before moving anything.
	mustWriteTestFile(t, filepath.Join(repo, ".sagittarius", "MEMORY.md"), "different memory")
	if _, err := MigrateProjectDir(repo, ".custom", ".sagittarius", nil); !errors.Is(err, ErrMigrationConflict) {
		t.Fatalf("expected ErrMigrationConflict, got %v", err)
	}
	if got := mustReadTestFile(t, filepath.Join(repo, ".custom", "settings.json")); !strings.Contains(got, "plan") {
		t.Fatalf("settings.json should not have moved on conflict: %q", got)
	}

	// 4. Remove conflicting file and migrate back to .sagittarius.
	if err := os.Remove(filepath.Join(repo, ".sagittarius", "MEMORY.md")); err != nil {
		t.Fatal(err)
	}
	res3, err := MigrateProjectDir(repo, ".custom", ".sagittarius", nil)
	if err != nil {
		t.Fatalf("MigrateProjectDir(.custom -> .sagittarius): %v", err)
	}
	if !res3.Changed {
		t.Fatal("expected Changed=true")
	}
	assertNotExist(t, filepath.Join(repo, ".custom"))
	if got := mustReadTestFile(t, filepath.Join(repo, ".sagittarius", "trash", "t-abc")); got != "deleted" {
		t.Fatalf("restored trash = %q", got)
	}
}

type fakeRemoteProjectDirFS struct {
	osProjectFS
	failOnRename int
	renameCalls  int
}

func (f *fakeRemoteProjectDirFS) Rename(oldPath, newPath string) error {
	f.renameCalls++
	if f.failOnRename > 0 && f.renameCalls == f.failOnRename {
		return errors.New("remote rename failed")
	}
	return os.Rename(oldPath, newPath)
}

type bareProjectFS struct{}

func (bareProjectFS) ReadFile(path string) ([]byte, error) { return os.ReadFile(path) }
func (bareProjectFS) WriteFile(path string, b []byte, m fs.FileMode) error {
	return os.WriteFile(path, b, m)
}
func (bareProjectFS) MkdirAll(path string, m fs.FileMode) error { return os.MkdirAll(path, m) }
func (bareProjectFS) Remove(path string) error                  { return os.Remove(path) }
func (bareProjectFS) Rename(o, n string) error                  { return os.Rename(o, n) }

func TestMigrateProjectDir_RemoteProjectDirFS(t *testing.T) {
	t.Parallel()

	t.Run("migrates and cleans empty source over ProjectDirFS", func(t *testing.T) {
		t.Parallel()
		repo := t.TempDir()
		mustWriteTestFile(t, filepath.Join(repo, ".sagittarius", "settings.json"), `{"a":1}`)
		mustWriteTestFile(t, filepath.Join(repo, ".sagittarius", "MEMORY.md"), "mem")

		rfs := &fakeRemoteProjectDirFS{}
		res, err := MigrateProjectDir(repo, ".sagittarius", ".agent", rfs)
		if err != nil {
			t.Fatalf("MigrateProjectDir remote: %v", err)
		}
		if !res.Changed || len(res.Moved) != 2 {
			t.Fatalf("unexpected remote res: %+v", res)
		}
		assertNotExist(t, filepath.Join(repo, ".sagittarius"))
		if got := mustReadTestFile(t, filepath.Join(repo, ".agent", "MEMORY.md")); got != "mem" {
			t.Fatalf("remote moved MEMORY.md = %q", got)
		}
	})

	t.Run("rolls back on mid-move remote failure", func(t *testing.T) {
		t.Parallel()
		repo := t.TempDir()
		mustWriteTestFile(t, filepath.Join(repo, ".sagittarius", "MEMORY.md"), "mem")
		mustWriteTestFile(t, filepath.Join(repo, ".sagittarius", "settings.json"), `{"a":1}`)

		rfs := &fakeRemoteProjectDirFS{failOnRename: 2}
		if _, err := MigrateProjectDir(repo, ".sagittarius", ".agent", rfs); err == nil {
			t.Fatal("expected remote rename error")
		}
		if got := mustReadTestFile(t, filepath.Join(repo, ".sagittarius", "MEMORY.md")); got != "mem" {
			t.Fatalf("MEMORY.md not rolled back: %q", got)
		}
		if got := mustReadTestFile(t, filepath.Join(repo, ".sagittarius", "settings.json")); got != `{"a":1}` {
			t.Fatalf("settings.json not rolled back: %q", got)
		}
		assertNotExist(t, filepath.Join(repo, ".agent"))
	})

	t.Run("fails closed when ProjectFS lacks ProjectDirFS", func(t *testing.T) {
		t.Parallel()
		repo := t.TempDir()
		if _, err := MigrateProjectDir(repo, ".sagittarius", ".agent", bareProjectFS{}); err == nil {
			t.Fatal("expected error when pfs does not implement ProjectDirFS")
		}
	})
}

func TestMigrateGlobalDir_RuntimeArtifactsAndPreexistingSharedDir(t *testing.T) {
	t.Run("moves runtime artifacts and preserves pre-existing skills and AGENTS.md when source had no skills", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("SAGITTARIUS_HOME", home)
		t.Setenv(GlobalDirEnvOverride, "")

		canonical := filepath.Join(home, SagittariusDir)
		agentDir := filepath.Join(home, ".agent")

		// Pre-populate ~/.agent with another tool's skills, AGENTS.md, and daemon config.
		mustWriteTestFile(t, filepath.Join(agentDir, "AGENTS.md"), "# other-tool rules")
		mustWriteTestFile(t, filepath.Join(agentDir, "skills", "other-skill", "SKILL.md"), "other tool skill")
		mustWriteTestFile(t, filepath.Join(agentDir, "daemon", "other-daemon.conf"), "port=9000")
		mustWriteTestFile(t, filepath.Join(agentDir, "rules", "style.md"), "keep rules")

		// Source ~/.sagittarius has NO skills/ and NO AGENTS.md (only settings.json).
		mustWriteTestFile(t, filepath.Join(canonical, "settings.json"), `{"ui":{"theme":"dark"}}`)

		if _, err := MigrateGlobalDir("~/.agent"); err != nil {
			t.Fatalf("MigrateGlobalDir(~/.agent): %v", err)
		}

		// Simulate runtime artifacts created while active in ~/.agent.
		mustWriteTestFile(t, filepath.Join(agentDir, "trusted_hooks.json"), `{"trusted":{"fp1":{}}}`)
		mustWriteTestFile(t, filepath.Join(agentDir, "daemon", "tls", "ca.crt"), "CERT-DATA")
		mustWriteTestFile(t, filepath.Join(agentDir, "tui-drafts", "draft-1.json"), `{"text":"wip"}`)
		mustWriteTestFile(t, filepath.Join(agentDir, "MEMORY.md"), "- learned fact")
		mustWriteTestFile(t, filepath.Join(agentDir, "skills", "my-new-skill", "SKILL.md"), "new sag skill")

		// Reset back to canonical ~/.sagittarius.
		res, err := MigrateGlobalDir("")
		if err != nil {
			t.Fatalf("MigrateGlobalDir(reset): %v", err)
		}
		if !res.Changed {
			t.Fatal("expected Changed=true on reset")
		}

		// Pre-existing files in ~/.agent MUST remain untouched.
		if got := mustReadTestFile(t, filepath.Join(agentDir, "AGENTS.md")); got != "# other-tool rules" {
			t.Fatalf("pre-existing AGENTS.md stolen or altered: %q", got)
		}
		if got := mustReadTestFile(t, filepath.Join(agentDir, "skills", "other-skill", "SKILL.md")); got != "other tool skill" {
			t.Fatalf("pre-existing skills/other-skill stolen or altered: %q", got)
		}
		if got := mustReadTestFile(t, filepath.Join(agentDir, "daemon", "other-daemon.conf")); got != "port=9000" {
			t.Fatalf("pre-existing daemon/other-daemon.conf stolen or altered: %q", got)
		}
		if got := mustReadTestFile(t, filepath.Join(agentDir, "rules", "style.md")); got != "keep rules" {
			t.Fatalf("pre-existing rules/style.md stolen or altered: %q", got)
		}

		// Newly created Sagittarius runtime artifacts MUST move back to ~/.sagittarius.
		if got := mustReadTestFile(t, filepath.Join(canonical, "trusted_hooks.json")); !strings.Contains(got, "fp1") {
			t.Fatalf("trusted_hooks.json not migrated back: %q", got)
		}
		if got := mustReadTestFile(t, filepath.Join(canonical, "daemon", "tls", "ca.crt")); got != "CERT-DATA" {
			t.Fatalf("daemon/tls/ca.crt not migrated back: %q", got)
		}
		if got := mustReadTestFile(t, filepath.Join(canonical, "tui-drafts", "draft-1.json")); !strings.Contains(got, "wip") {
			t.Fatalf("tui-drafts not migrated back: %q", got)
		}
		if got := mustReadTestFile(t, filepath.Join(canonical, "MEMORY.md")); got != "- learned fact" {
			t.Fatalf("MEMORY.md not migrated back: %q", got)
		}
		if got := mustReadTestFile(t, filepath.Join(canonical, "skills", "my-new-skill", "SKILL.md")); got != "new sag skill" {
			t.Fatalf("newly created skills/my-new-skill not migrated back: %q", got)
		}
		assertNotExist(t, filepath.Join(agentDir, "trusted_hooks.json"))
		assertNotExist(t, filepath.Join(agentDir, "daemon", "tls"))
		assertNotExist(t, filepath.Join(agentDir, "tui-drafts"))
		assertNotExist(t, filepath.Join(agentDir, "MEMORY.md"))
		assertNotExist(t, filepath.Join(agentDir, "skills", "my-new-skill"))
	})

	t.Run("deduped identical AGENTS.md in shared target is preserved on reset", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("SAGITTARIUS_HOME", home)
		t.Setenv(GlobalDirEnvOverride, "")

		canonical := filepath.Join(home, SagittariusDir)
		agentDir := filepath.Join(home, ".agent")

		mustWriteTestFile(t, filepath.Join(canonical, "settings.json"), `{}`)
		mustWriteTestFile(t, filepath.Join(canonical, "AGENTS.md"), "# shared rules")
		mustWriteTestFile(t, filepath.Join(agentDir, "AGENTS.md"), "# shared rules")

		if _, err := MigrateGlobalDir("~/.agent"); err != nil {
			t.Fatalf("MigrateGlobalDir(~/.agent): %v", err)
		}
		if _, err := MigrateGlobalDir(""); err != nil {
			t.Fatalf("MigrateGlobalDir(reset): %v", err)
		}

		// ~/.agent/AGENTS.md pre-existed in ~/.agent and must NOT be stolen on reset.
		if got := mustReadTestFile(t, filepath.Join(agentDir, "AGENTS.md")); got != "# shared rules" {
			t.Fatalf("expected pre-existing ~/.agent/AGENTS.md to remain intact, got %q", got)
		}
	})

	t.Run("manual home.json without preexistingEntries never steals shared skills or AGENTS.md", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("SAGITTARIUS_HOME", home)
		t.Setenv(GlobalDirEnvOverride, "")

		canonical := filepath.Join(home, SagittariusDir)
		agentDir := filepath.Join(home, ".agent")

		mustWriteTestFile(t, filepath.Join(agentDir, "AGENTS.md"), "# manual shared")
		mustWriteTestFile(t, filepath.Join(agentDir, "skills", "other", "SKILL.md"), "other")
		mustWriteTestFile(t, filepath.Join(agentDir, "settings.json"), `{"a":1}`)
		mustWriteTestFile(t, filepath.Join(agentDir, "trusted_hooks.json"), `{}`)
		mustWriteTestFile(t, filepath.Join(agentDir, "daemon", "tls", "server.crt"), "CRT")
		mustWriteTestFile(t, filepath.Join(agentDir, "tui-drafts", "d.json"), `{}`)

		if err := writeHomePointerAtomic(canonical, HomePointer{
			Version:   1,
			GlobalDir: agentDir,
		}); err != nil {
			t.Fatal(err)
		}

		if _, err := MigrateGlobalDir(""); err != nil {
			t.Fatalf("MigrateGlobalDir(reset): %v", err)
		}
		if got := mustReadTestFile(t, filepath.Join(agentDir, "AGENTS.md")); got != "# manual shared" {
			t.Fatalf("manual pointer reset stole AGENTS.md: %q", got)
		}
		if got := mustReadTestFile(t, filepath.Join(agentDir, "skills", "other", "SKILL.md")); got != "other" {
			t.Fatalf("manual pointer reset stole skills/other: %q", got)
		}
		if got := mustReadTestFile(t, filepath.Join(canonical, "daemon", "tls", "server.crt")); got != "CRT" {
			t.Fatalf("daemon/tls not moved back: %q", got)
		}
		if got := mustReadTestFile(t, filepath.Join(canonical, "trusted_hooks.json")); got != `{}` {
			t.Fatalf("trusted_hooks.json not moved back: %q", got)
		}
		if got := mustReadTestFile(t, filepath.Join(canonical, "tui-drafts", "d.json")); got != `{}` {
			t.Fatalf("tui-drafts not moved back: %q", got)
		}
	})
}

func TestMigrateGlobalDir_RejectsWhenEnvOverrideSet(t *testing.T) {
	home := t.TempDir()
	envDir := filepath.Join(t.TempDir(), "env-sag")
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv(GlobalDirEnvOverride, envDir)

	mustWriteTestFile(t, filepath.Join(envDir, "settings.json"), `{"env":true}`)

	_, err := MigrateGlobalDir("~/.agent")
	if err == nil {
		t.Fatalf("expected MigrateGlobalDir to fail when %s is set", GlobalDirEnvOverride)
	}
	if !strings.Contains(err.Error(), GlobalDirEnvOverride) {
		t.Fatalf("error %q should mention %s", err.Error(), GlobalDirEnvOverride)
	}
	assertNotExist(t, filepath.Join(home, SagittariusDir, HomePointerFileName))
	if got := mustReadTestFile(t, filepath.Join(envDir, "settings.json")); got != `{"env":true}` {
		t.Fatalf("env settings.json should be untouched: %q", got)
	}
}
