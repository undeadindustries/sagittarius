package config

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Editor setting keys, enum values, and defaults.
const (
	// EditorMinimapKey is the global-only dotted settings key controlling code
	// minimap visibility in the desktop file editor.
	EditorMinimapKey = "editor.minimap"

	// EditorMinimapNever hides the code minimap in the desktop file editor.
	EditorMinimapNever = "never"
	// EditorMinimapAuto shows the code minimap when the desktop editor pane is wide enough.
	EditorMinimapAuto = "auto"
	// EditorMinimapAlways always shows the code minimap in the desktop file editor.
	EditorMinimapAlways = "always"
	// DefaultEditorMinimap is the default desktop editor minimap policy.
	DefaultEditorMinimap = EditorMinimapAuto
)

// EditorSettings models the passthrough "editor" object in settings.json.
type EditorSettings struct {
	Minimap string `json:"minimap,omitempty"`
}

// Editor parses the editor.* section of s, returning the zero value when absent
// or malformed so an invalid user edit never blocks startup.
func (s *Settings) Editor() EditorSettings {
	var es EditorSettings
	if s == nil || s.Raw == nil {
		return es
	}
	raw, ok := s.Raw["editor"]
	if !ok || len(raw) == 0 {
		return es
	}
	// Malformed user JSON falls back to defaults so startup never fails.
	_ = json.Unmarshal(raw, &es)
	if parsed, err := ParseEditorMinimap(es.Minimap); err == nil {
		es.Minimap = parsed
	} else {
		es.Minimap = ""
	}
	return es
}

// EffectiveEditorMinimap returns the desktop editor minimap mode from s,
// falling back to DefaultEditorMinimap when unset or invalid.
func (s *Settings) EffectiveEditorMinimap() string {
	if v := s.Editor().Minimap; v != "" {
		return v
	}
	return DefaultEditorMinimap
}

// ParseEditorMinimap validates and normalizes an editor.minimap enum value.
func ParseEditorMinimap(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case EditorMinimapNever:
		return EditorMinimapNever, nil
	case EditorMinimapAuto:
		return EditorMinimapAuto, nil
	case EditorMinimapAlways:
		return EditorMinimapAlways, nil
	default:
		return "", fmt.Errorf("editor.minimap must be %s, %s, or %s",
			EditorMinimapNever, EditorMinimapAuto, EditorMinimapAlways)
	}
}

// SetEditorMinimap validates and stores v under editor.minimap (empty clears the key).
func (s *Settings) SetEditorMinimap(v string) error {
	if strings.TrimSpace(v) == "" {
		return s.ClearEditorField("minimap")
	}
	parsed, err := ParseEditorMinimap(v)
	if err != nil {
		return err
	}
	return s.mutateEditorSection(func(m map[string]json.RawMessage) error {
		b, err := json.Marshal(parsed)
		if err != nil {
			return fmt.Errorf("encode editor.minimap: %w", err)
		}
		m["minimap"] = b
		return nil
	})
}

// ClearEditorField removes field from the passthrough editor.* object.
func (s *Settings) ClearEditorField(field string) error {
	return s.mutateEditorSection(func(m map[string]json.RawMessage) error {
		delete(m, field)
		return nil
	})
}

func (s *Settings) mutateEditorSection(mutate func(map[string]json.RawMessage) error) error {
	if s == nil {
		return fmt.Errorf("mutate editor section: nil settings")
	}
	if s.Raw == nil {
		s.Raw = make(map[string]json.RawMessage)
	}
	editorMap := make(map[string]json.RawMessage)
	if raw, ok := s.Raw["editor"]; ok && len(raw) > 0 {
		if err := json.Unmarshal(raw, &editorMap); err != nil {
			editorMap = make(map[string]json.RawMessage)
		}
	}
	if err := mutate(editorMap); err != nil {
		return err
	}
	if len(editorMap) == 0 {
		delete(s.Raw, "editor")
		return nil
	}
	b, err := json.Marshal(editorMap)
	if err != nil {
		return fmt.Errorf("encode editor section: %w", err)
	}
	s.Raw["editor"] = b
	return nil
}
