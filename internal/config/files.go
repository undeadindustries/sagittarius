package config

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Files explorer and project-trash setting keys, defaults, and bounds.
const (
	FilesUndoStepsKey          = "files.undoSteps"
	FilesTrashRetentionDaysKey = "files.trashRetentionDays"
	FilesTrashMaxMBKey         = "files.trashMaxMB"
	FilesExcludeKey            = "files.exclude"

	DefaultFilesUndoSteps = 50
	MinFilesUndoSteps     = 1
	MaxFilesUndoSteps     = 500

	DefaultFilesTrashRetentionDays = 7
	MinFilesTrashRetentionDays     = 1
	MaxFilesTrashRetentionDays     = 90

	DefaultFilesTrashMaxMB = 2048
	MinFilesTrashMaxMB     = 64
	MaxFilesTrashMaxMB     = 65536
)

// DefaultFilesExclude is the default set of entries hidden from the Desktop
// file tree and Quick Open. Cloned before returning to callers.
var DefaultFilesExclude = []string{".git", ".DS_Store", "Thumbs.db"}

// DefaultFilesExcludeCSV formats DefaultFilesExclude for string-based settings UIs.
const DefaultFilesExcludeCSV = ".git, .DS_Store, Thumbs.db"

// FilesSettings models the passthrough "files" object in settings.json.
type FilesSettings struct {
	UndoSteps          *int     `json:"undoSteps,omitempty"`
	TrashRetentionDays *int     `json:"trashRetentionDays,omitempty"`
	TrashMaxMB         *int     `json:"trashMaxMB,omitempty"`
	Exclude            []string `json:"exclude,omitempty"`
}

// Files parses the files.* section of s, returning the zero value when absent
// or malformed so an invalid user edit never blocks startup.
func (s *Settings) Files() FilesSettings {
	var fs FilesSettings
	if s == nil || s.Raw == nil {
		return fs
	}
	raw, ok := s.Raw["files"]
	if !ok || len(raw) == 0 {
		return fs
	}
	_ = json.Unmarshal(raw, &fs)
	if len(fs.Exclude) > 0 {
		cleaned := make([]string, 0, len(fs.Exclude))
		for _, g := range fs.Exclude {
			if t := strings.TrimSpace(g); t != "" {
				cleaned = append(cleaned, t)
			}
		}
		fs.Exclude = cleaned
	}
	return fs
}

// EffectiveFilesUndoSteps returns the clamped undo stack depth from s.
func (s *Settings) EffectiveFilesUndoSteps() int {
	fs := s.Files()
	if fs.UndoSteps == nil {
		return DefaultFilesUndoSteps
	}
	return clampInt(*fs.UndoSteps, MinFilesUndoSteps, MaxFilesUndoSteps)
}

// EffectiveFilesTrashRetentionDays returns the clamped project-trash retention
// window in days from s.
func (s *Settings) EffectiveFilesTrashRetentionDays() int {
	fs := s.Files()
	if fs.TrashRetentionDays == nil {
		return DefaultFilesTrashRetentionDays
	}
	return clampInt(*fs.TrashRetentionDays, MinFilesTrashRetentionDays, MaxFilesTrashRetentionDays)
}

// EffectiveFilesTrashMaxMB returns the clamped per-project trash cap in MiB.
func (s *Settings) EffectiveFilesTrashMaxMB() int {
	fs := s.Files()
	if fs.TrashMaxMB == nil {
		return DefaultFilesTrashMaxMB
	}
	return clampInt(*fs.TrashMaxMB, MinFilesTrashMaxMB, MaxFilesTrashMaxMB)
}

// EffectiveFilesExclude returns the configured exclude globs, or a clone of
// DefaultFilesExclude when files.exclude is not explicitly set.
func (s *Settings) EffectiveFilesExclude() []string {
	if s != nil && settingsHasKey(s, FilesExcludeKey) {
		return slices.Clone(s.Files().Exclude)
	}
	return slices.Clone(DefaultFilesExclude)
}

// ParseFilesUndoSteps parses and validates files.undoSteps (1..500).
func ParseFilesUndoSteps(raw string) (int, error) {
	return parseBoundedInt(raw, "files.undoSteps", MinFilesUndoSteps, MaxFilesUndoSteps)
}

// ParseFilesTrashRetentionDays parses and validates files.trashRetentionDays (1..90).
func ParseFilesTrashRetentionDays(raw string) (int, error) {
	return parseBoundedInt(raw, "files.trashRetentionDays", MinFilesTrashRetentionDays, MaxFilesTrashRetentionDays)
}

// ParseFilesTrashMaxMB parses and validates files.trashMaxMB (64..65536).
func ParseFilesTrashMaxMB(raw string) (int, error) {
	return parseBoundedInt(raw, "files.trashMaxMB", MinFilesTrashMaxMB, MaxFilesTrashMaxMB)
}

// ParseFilesExcludeCSV splits a comma-separated glob list (or JSON string array)
// into trimmed, non-empty patterns.
func ParseFilesExcludeCSV(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return []string{}
	}
	if strings.HasPrefix(trimmed, "[") {
		var arr []string
		if json.Unmarshal([]byte(trimmed), &arr) == nil {
			out := make([]string, 0, len(arr))
			for _, p := range arr {
				if t := strings.TrimSpace(p); t != "" {
					out = append(out, t)
				}
			}
			return out
		}
	}
	parts := strings.Split(trimmed, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// SetFilesUndoSteps stores n under files.undoSteps (0 clears the key).
func (s *Settings) SetFilesUndoSteps(n int) error {
	return s.setFilesIntField("undoSteps", n, MinFilesUndoSteps, MaxFilesUndoSteps)
}

// SetFilesTrashRetentionDays stores days under files.trashRetentionDays (0 clears).
func (s *Settings) SetFilesTrashRetentionDays(days int) error {
	return s.setFilesIntField("trashRetentionDays", days, MinFilesTrashRetentionDays, MaxFilesTrashRetentionDays)
}

// SetFilesTrashMaxMB stores mb under files.trashMaxMB (0 clears).
func (s *Settings) SetFilesTrashMaxMB(mb int) error {
	return s.setFilesIntField("trashMaxMB", mb, MinFilesTrashMaxMB, MaxFilesTrashMaxMB)
}

// SetFilesExclude stores globs under files.exclude as a JSON array.
func (s *Settings) SetFilesExclude(globs []string) error {
	cleaned := make([]string, 0, len(globs))
	for _, g := range globs {
		if t := strings.TrimSpace(g); t != "" {
			cleaned = append(cleaned, t)
		}
	}
	return s.mutateFilesSection(func(m map[string]json.RawMessage) error {
		b, err := json.Marshal(cleaned)
		if err != nil {
			return err
		}
		m["exclude"] = b
		return nil
	})
}

// ClearFilesField removes field from the passthrough files.* object.
func (s *Settings) ClearFilesField(field string) error {
	return s.mutateFilesSection(func(m map[string]json.RawMessage) error {
		delete(m, field)
		return nil
	})
}

func (s *Settings) setFilesIntField(field string, val, minVal, maxVal int) error {
	if val != 0 && (val < minVal || val > maxVal) {
		return fmt.Errorf("files.%s must be between %d and %d", field, minVal, maxVal)
	}
	return s.mutateFilesSection(func(m map[string]json.RawMessage) error {
		if val == 0 {
			delete(m, field)
			return nil
		}
		m[field] = json.RawMessage(strconv.Itoa(val))
		return nil
	})
}

func (s *Settings) mutateFilesSection(mutate func(map[string]json.RawMessage) error) error {
	if s == nil {
		return fmt.Errorf("mutate files section: nil settings")
	}
	if s.Raw == nil {
		s.Raw = make(map[string]json.RawMessage)
	}
	filesMap := make(map[string]json.RawMessage)
	if raw, ok := s.Raw["files"]; ok && len(raw) > 0 {
		if err := json.Unmarshal(raw, &filesMap); err != nil {
			filesMap = make(map[string]json.RawMessage)
		}
	}
	if err := mutate(filesMap); err != nil {
		return err
	}
	if len(filesMap) == 0 {
		delete(s.Raw, "files")
		return nil
	}
	b, err := json.Marshal(filesMap)
	if err != nil {
		return fmt.Errorf("encode files section: %w", err)
	}
	s.Raw["files"] = b
	return nil
}

func parseBoundedInt(raw, name string, minVal, maxVal int) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < minVal || n > maxVal {
		return 0, fmt.Errorf("%s must be an integer between %d and %d", name, minVal, maxVal)
	}
	return n, nil
}

func clampInt(v, minVal, maxVal int) int {
	if v < minVal {
		return minVal
	}
	if v > maxVal {
		return maxVal
	}
	return v
}
