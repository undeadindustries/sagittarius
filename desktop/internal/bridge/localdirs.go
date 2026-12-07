package bridge

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// maxLocalDirEntries caps how many children ListLocalDirs returns. The
// autocomplete dropdown shows a handful of matches; a cap keeps a huge
// directory (node_modules, ~/Library caches) from shipping megabytes of JSON
// across the Wails bridge on every keystroke.
const maxLocalDirEntries = 2000

// ListLocalDirs lists the immediate children of dirPath on this machine so the
// desktop folder autocomplete has the same data shape as remote/browse.
//
// It exists in the bridge (rather than going through the daemon) because the
// local filesystem is directly reachable from the GUI process, and the
// archtest seam forbids desktop/ from importing internal/remote. An empty
// path, "~", or a "~/" prefix resolves against the user's home directory;
// any other value must be absolute so a relative path never silently
// resolves against the GUI process's working directory.
func (s *Service) ListLocalDirs(dirPath string) (*protocol.RemoteBrowseResult, error) {
	return listLocalDirs(dirPath)
}

// listLocalDirs is the host-independent implementation behind ListLocalDirs.
func listLocalDirs(dirPath string) (*protocol.RemoteBrowseResult, error) {
	home, homeErr := os.UserHomeDir()
	target, err := resolveLocalDirPath(strings.TrimSpace(dirPath), home, homeErr)
	if err != nil {
		return nil, err
	}
	dirents, err := os.ReadDir(target)
	if err != nil {
		return nil, fmt.Errorf("list local directory %q: %w", target, err)
	}
	entries := make([]protocol.RemoteDirEntry, 0, min(len(dirents), maxLocalDirEntries))
	for _, de := range dirents {
		if len(entries) >= maxLocalDirEntries {
			break
		}
		full := filepath.Join(target, de.Name())
		entries = append(entries, protocol.RemoteDirEntry{
			Name:  de.Name(),
			Path:  full,
			IsDir: isDirEntry(de, full),
		})
	}
	sortDirEntries(entries)
	return &protocol.RemoteBrowseResult{Path: target, Home: home, Entries: entries}, nil
}

// resolveLocalDirPath expands "~" forms and enforces an absolute, cleaned path.
func resolveLocalDirPath(p, home string, homeErr error) (string, error) {
	needsHome := p == "" || p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`)
	if needsHome {
		if homeErr != nil {
			return "", fmt.Errorf("resolve home directory: %w", homeErr)
		}
		if p == "" || p == "~" {
			return filepath.Clean(home), nil
		}
		return filepath.Join(home, p[2:]), nil
	}
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("list local directory %q: %w", p, errLocalPathNotAbsolute)
	}
	return filepath.Clean(p), nil
}

// errLocalPathNotAbsolute rejects relative inputs to ListLocalDirs.
var errLocalPathNotAbsolute = errors.New("path must be absolute or start with ~")

// isDirEntry reports whether de is a directory, following symlinks so a
// symlinked project folder still autocompletes as a folder. A dangling link
// reports false rather than failing the whole listing.
func isDirEntry(de os.DirEntry, full string) bool {
	if de.IsDir() {
		return true
	}
	if de.Type()&os.ModeSymlink == 0 {
		return false
	}
	info, err := os.Stat(full)
	return err == nil && info.IsDir()
}

// sortDirEntries orders folders before files, then case-insensitively by name,
// matching the remote/browse ordering so both pickers feel identical.
func sortDirEntries(entries []protocol.RemoteDirEntry) {
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
}
