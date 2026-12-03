package bridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	sagittariusHomeEnv = "SAGITTARIUS_HOME"
	sagittariusDirName = ".sagittarius"
	desktopUIStateFile = "desktop-ui.json"
	uiStateDirPerm     = 0o700
	uiStateFilePerm    = 0o600
)

// DesktopUIState persists desktop-only presentation preferences (such as which
// sidebar project groups are collapsed) across app restarts. Storing this in
// ~/.sagittarius/desktop-ui.json rather than WKWebView localStorage ensures
// state survives bundle rebuilds and relocations while respecting
// SAGITTARIUS_HOME in tests.
type DesktopUIState struct {
	CollapsedProjects []string `json:"collapsedProjects"`
}

func desktopUIStatePath() (string, error) {
	if env := strings.TrimSpace(os.Getenv(sagittariusHomeEnv)); env != "" {
		return filepath.Join(env, desktopUIStateFile), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve user home for desktop ui state: %w", err)
	}
	return filepath.Join(home, sagittariusDirName, desktopUIStateFile), nil
}

func normalizeUIState(in DesktopUIState) DesktopUIState {
	seen := make(map[string]struct{}, len(in.CollapsedProjects))
	out := make([]string, 0, len(in.CollapsedProjects))
	for _, root := range in.CollapsedProjects {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		if _, dup := seen[root]; dup {
			continue
		}
		seen[root] = struct{}{}
		out = append(out, root)
	}
	sort.Strings(out)
	return DesktopUIState{CollapsedProjects: out}
}

func loadUIStateFromPath(path string) (DesktopUIState, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DesktopUIState{CollapsedProjects: []string{}}, nil
		}
		return DesktopUIState{}, fmt.Errorf("read desktop ui state: %w", err)
	}
	var st DesktopUIState
	if err := json.Unmarshal(raw, &st); err != nil {
		return DesktopUIState{}, fmt.Errorf("decode desktop ui state: %w", err)
	}
	return normalizeUIState(st), nil
}

func saveUIStateToPath(path string, st DesktopUIState) error {
	norm := normalizeUIState(st)
	data, err := json.MarshalIndent(norm, "", "  ")
	if err != nil {
		return fmt.Errorf("encode desktop ui state: %w", err)
	}
	data = append(data, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, uiStateDirPerm); err != nil {
		return fmt.Errorf("create desktop ui state dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, "desktop-ui-*.tmp")
	if err != nil {
		return fmt.Errorf("create desktop ui state temp file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if err := tmp.Chmod(uiStateFilePerm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod desktop ui state temp file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write desktop ui state temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close desktop ui state temp file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("replace desktop ui state file: %w", err)
	}
	cleanup = false
	return nil
}
