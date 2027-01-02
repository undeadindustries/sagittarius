package agent

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/skills"
	"github.com/undeadindustries/sagittarius/internal/tools"
)

type fakeRemoteSkillHost struct {
	tools.LocalHost
	info            tools.HostInfo
	denyMkdirPrefix string
	written         map[string][]byte
	files           map[string][]byte
}

func (h *fakeRemoteSkillHost) Info(_ context.Context) (tools.HostInfo, error) {
	return h.info, nil
}

func (h *fakeRemoteSkillHost) ReadFile(p string) ([]byte, error) {
	if h.files != nil {
		if b, ok := h.files[p]; ok {
			return b, nil
		}
	}
	return nil, fs.ErrNotExist
}

func (h *fakeRemoteSkillHost) Stat(p string) (fs.FileInfo, error) {
	if h.files != nil {
		if _, ok := h.files[p]; ok {
			return nil, nil
		}
	}
	return nil, fs.ErrNotExist
}

func (h *fakeRemoteSkillHost) MkdirAll(p string, _ fs.FileMode) error {
	if h.denyMkdirPrefix != "" && strings.HasPrefix(p, h.denyMkdirPrefix) {
		return errors.New("read-only file system")
	}
	return nil
}

func (h *fakeRemoteSkillHost) WriteFile(p string, data []byte, _ fs.FileMode) error {
	if h.written == nil {
		h.written = make(map[string][]byte)
	}
	h.written[p] = append([]byte(nil), data...)
	return nil
}

func TestRemoteGlobalAgentsDedupCustomGlobalDirAndHostFraming(t *testing.T) {
	home := t.TempDir()
	localAgentsDir := filepath.Join(home, ".sagittarius")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("SAGITTARIUS_HOME", "")
	t.Setenv("SAGITTARIUS_DIR", localAgentsDir)
	if err := os.MkdirAll(localAgentsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	localText := "# Global Rules\nAlways run tests."
	if err := os.WriteFile(filepath.Join(localAgentsDir, "AGENTS.md"), []byte(localText+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Identical remote global AGENTS.md (dotfile-synced) is deduplicated.
	hostSame := &fakeRemoteSkillHost{
		info: tools.HostInfo{
			OS:        "linux",
			Home:      "/home/rob",
			GlobalDir: "/home/rob/.agents",
			IsRemote:  true,
			HostID:    "spark1",
		},
		files: map[string][]byte{
			"/home/rob/.agents/AGENTS.md": []byte("# Global Rules\r\nAlways run tests.\r\n"),
		},
	}
	renderedSame, pathsSame, err := DiscoverSystemInstructionAndFilesWithHostAndDir("/home/rob/src/app", ".sagittarius", hostSame)
	if err != nil {
		t.Fatalf("Discover (same): %v", err)
	}
	if len(pathsSame) != 1 {
		t.Fatalf("expected identical remote AGENTS.md deduplicated, got paths=%v", pathsSame)
	}
	if !strings.Contains(renderedSame, "(local client)") {
		t.Errorf("expected (local client) origin label on remote session, got:\n%s", renderedSame)
	}

	// 2. Distinct remote global AGENTS.md under custom GlobalDir is included with (remote host) label.
	hostDiff := &fakeRemoteSkillHost{
		info: tools.HostInfo{
			OS:        "linux",
			Home:      "/home/rob",
			GlobalDir: "/home/rob/.agents",
			IsRemote:  true,
			HostID:    "spark1",
		},
		files: map[string][]byte{
			"/home/rob/.agents/AGENTS.md": []byte("# Spark1 Hardware\nNever kill vLLM on port 8000.\n"),
		},
	}
	renderedDiff, pathsDiff, err := DiscoverSystemInstructionAndFilesWithHostAndDir("/home/rob/src/app", ".sagittarius", hostDiff)
	if err != nil {
		t.Fatalf("Discover (diff): %v", err)
	}
	if len(pathsDiff) != 2 || pathsDiff[1] != "ssh://spark1/home/rob/.agents/AGENTS.md" {
		t.Fatalf("pathsDiff = %v, want local + ssh://spark1/home/rob/.agents/AGENTS.md", pathsDiff)
	}
	if !strings.Contains(renderedDiff, "(remote host)") || !strings.Contains(renderedDiff, "Never kill vLLM") {
		t.Errorf("expected remote host framed content, got:\n%s", renderedDiff)
	}
}

func TestHostSkillSyncerFallsBackToTempDirAndSanitizesSlug(t *testing.T) {
	t.Parallel()

	skillDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: My Skill/v2\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(skillDir, "references"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "references", "guide.md"), []byte("# Guide\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	host := &fakeRemoteSkillHost{
		info: tools.HostInfo{
			OS:        "linux",
			Home:      "/var/www",
			GlobalDir: "/var/www/.sagittarius",
			TempDir:   "/tmp/sagittarius-33",
			IsRemote:  true,
			HostID:    "prod-web",
		},
		denyMkdirPrefix: "/var/www",
	}

	syncer := newHostSkillSyncer(host)
	remoteDir, err := syncer(skills.Definition{Name: "My Skill/v2"}, skillDir)
	if err != nil {
		t.Fatalf("syncer fallback failed: %v", err)
	}
	if !strings.HasPrefix(remoteDir, "/tmp/sagittarius-33/skills-cache/my-skill-v2-") {
		t.Fatalf("remoteDir = %q, want fallback under /tmp/sagittarius-33/skills-cache/my-skill-v2-*", remoteDir)
	}
	if _, ok := host.written[remoteDir+"/references/guide.md"]; !ok {
		t.Fatalf("expected guide.md written to %s, got keys=%v", remoteDir, host.written)
	}
}
