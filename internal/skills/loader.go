package skills

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// FS abstracts read-only filesystem operations for skill discovery so
// workspace skills can be read through tools.Host without importing
// internal/tools.
type FS interface {
	ReadFile(path string) ([]byte, error)
	Stat(path string) (fs.FileInfo, error)
	ReadDir(path string) ([]fs.DirEntry, error)
}

type osFS struct{}

func (osFS) ReadFile(path string) ([]byte, error)       { return os.ReadFile(path) }
func (osFS) Stat(path string) (fs.FileInfo, error)      { return os.Stat(path) }
func (osFS) ReadDir(path string) ([]fs.DirEntry, error) { return os.ReadDir(path) }

// Definition describes a discovered agent skill from SKILL.md.
type Definition struct {
	Name          string
	Description   string
	Location      string
	Body          string
	Disabled      bool
	IsBuiltin     bool
	ExtensionName string
	// ProjectScoped marks skills discovered inside the workspace rather than
	// user/global directories so resource listings and remote script sync know
	// which filesystem owns Location.
	ProjectScoped bool
	// OverriddenLocations records lower-precedence skill locations shadowed by
	// this skill when multiple tiers define the same case-insensitive name.
	OverriddenLocations []string
}

var frontmatterRegex = regexp.MustCompile(`(?s)^---\r?\n(.*?)\r?\n---(?:\r?\n(.*))?$`)

// LoadFromDir discovers SKILL.md files under dir (root and one level deep) on
// the local filesystem.
func LoadFromDir(dir string) ([]Definition, error) {
	return LoadFromDirWithFS(dir, osFS{})
}

// LoadFromDirWithFS discovers SKILL.md files under dir (root and one level
// deep) using fsys (defaulting to the local OS when nil).
func LoadFromDirWithFS(dir string, fsys FS) ([]Definition, error) {
	if fsys == nil {
		fsys = osFS{}
	}
	info, err := fsys.Stat(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("stat skills dir %q: %w", dir, err)
	}
	if !info.IsDir() {
		return nil, nil
	}

	var files []string
	rootSkill := filepath.Join(dir, "SKILL.md")
	if _, err := fsys.Stat(rootSkill); err == nil {
		files = append(files, rootSkill)
	}
	entries, err := fsys.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read skills dir %q: %w", dir, err)
	}
	for _, entry := range entries {
		// Deliberately no entry.IsDir() filter: os.ReadDir reports a directory
		// symlink as ModeSymlink, so IsDir would skip a linked skill directory.
		// The Stat below follows links and fails on non-directories anyway.
		candidate := filepath.Join(dir, entry.Name(), "SKILL.md")
		if _, err := fsys.Stat(candidate); err == nil {
			files = append(files, candidate)
		}
	}

	var out []Definition
	for _, file := range files {
		def, err := LoadFromFileWithFS(file, fsys)
		if err != nil {
			continue
		}
		if def != nil {
			out = append(out, *def)
		}
	}
	return out, nil
}

// LoadFromFile parses a single SKILL.md file from the local filesystem.
func LoadFromFile(path string) (*Definition, error) {
	return LoadFromFileWithFS(path, osFS{})
}

// LoadFromFileWithFS parses a single SKILL.md file using fsys.
func LoadFromFileWithFS(path string, fsys FS) (*Definition, error) {
	if fsys == nil {
		fsys = osFS{}
	}
	data, err := fsys.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read skill file %q: %w", path, err)
	}
	match := frontmatterRegex.FindStringSubmatch(string(data))
	if match == nil {
		return nil, nil
	}
	meta := parseFrontmatter(match[1])
	if meta == nil {
		return nil, nil
	}
	body := strings.TrimSpace(match[2])
	name := sanitizeName(meta.Name)
	return &Definition{
		Name:        name,
		Description: meta.Description,
		Location:    path,
		Body:        body,
	}, nil
}

type frontmatterMeta struct {
	Name        string
	Description string
}

func parseFrontmatter(content string) *frontmatterMeta {
	name, desc := "", ""
	for line := range strings.SplitSeq(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "name:") {
			name = strings.TrimSpace(strings.TrimPrefix(trimmed, "name:"))
			continue
		}
		if strings.HasPrefix(trimmed, "description:") {
			desc = strings.TrimSpace(strings.TrimPrefix(trimmed, "description:"))
		}
	}
	if name == "" || desc == "" {
		return nil
	}
	return &frontmatterMeta{Name: name, Description: desc}
}

func sanitizeName(name string) string {
	replacer := strings.NewReplacer(":", "-", "\\", "-", "/", "-", "<", "-", ">", "-", "*", "-", "?", "-", "\"", "-", "|", "-")
	return replacer.Replace(name)
}
