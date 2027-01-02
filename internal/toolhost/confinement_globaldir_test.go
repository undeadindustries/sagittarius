package toolhost

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOpenSandboxFollowsHomePointerGlobalDirAndBlocksSecrets(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	ws := t.TempDir()
	canonical := filepath.Join(home, ".sagittarius")
	customGlobal := filepath.Join(home, ".agents")
	if err := os.MkdirAll(canonical, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(customGlobal, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(canonical, "home.json"), []byte(`{"version":1,"globalDir":"~/.agents"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	agentsMD := filepath.Join(customGlobal, "AGENTS.md")
	if err := os.WriteFile(agentsMD, []byte("# Remote Host Rules\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	credsJSON := filepath.Join(customGlobal, "sagittarius-credentials.json")
	if err := os.WriteFile(credsJSON, []byte(`{"secret":"no"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	sb, err := openSandbox(ws, home, true, nil)
	if err != nil {
		t.Fatalf("openSandbox: %v", err)
	}
	defer func() { _ = sb.Close() }()

	if sb.globalDir != customGlobal {
		t.Fatalf("sb.globalDir = %q, want %q", sb.globalDir, customGlobal)
	}
	// Reading top-level AGENTS.md inside custom global dir is allowed.
	if _, _, err := sb.resolveMount(agentsMD, false); err != nil {
		t.Fatalf("expected AGENTS.md readable inside redirected globalDir: %v", err)
	}
	// Writing AGENTS.md, reading credentials.json, or reading home.json MUST be denied.
	if _, _, err := sb.resolveMount(agentsMD, true); err == nil {
		t.Error("writing AGENTS.md inside globalDir must be denied")
	}
	if _, _, err := sb.resolveMount(credsJSON, false); err == nil {
		t.Error("reading sagittarius-credentials.json inside globalDir must be denied")
	}
	if _, _, err := sb.resolveMount(filepath.Join(canonical, "home.json"), false); err == nil {
		t.Error("reading home.json inside canonical .sagittarius must be denied")
	}
}
