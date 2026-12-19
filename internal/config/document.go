package config

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
)

// configUnmarshalOpts keeps user-edited settings.json loading resilient:
// duplicate keys let the last entry win and stray invalid UTF-8 in untouched
// Raw sections does not block startup, while field matching stays strictly
// case-sensitive (the json/v2 default) so wrong-case keys round-trip via Extra.
var configUnmarshalOpts = jsonv2.JoinOptions(
	jsontext.AllowDuplicateNames(true),
	jsontext.AllowInvalidUTF8(true),
)

// configMarshalOpts writes settings.json with deterministic map key order and
// unescaped HTML characters so URLs, hooks, and prompt text stay human-readable.
var configMarshalOpts = jsonv2.JoinOptions(
	jsonv2.Deterministic(true),
	jsontext.EscapeForHTML(false),
)

// UnmarshalJSONFrom decodes the providers section and drops retired
// gemini-oauth blocks instead of preserving them in Extra.
func (ps *ProvidersSettings) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	type plain ProvidersSettings
	if err := jsonv2.UnmarshalDecode(dec, (*plain)(ps)); err != nil {
		return fmt.Errorf("decode providers section: %w", err)
	}
	if ps.Extra != nil {
		delete(ps.Extra, "gemini-oauth")
		if len(ps.Extra) == 0 {
			ps.Extra = nil
		}
	}
	return nil
}

func decodeSettingsDocument(raw []byte) (*Settings, error) {
	if len(raw) == 0 {
		return &Settings{Raw: map[string]json.RawMessage{}}, nil
	}
	var s Settings
	if err := jsonv2.Unmarshal(raw, &s, configUnmarshalOpts); err != nil {
		return nil, fmt.Errorf("decode settings.json: %w", err)
	}
	if s.Raw == nil {
		s.Raw = map[string]json.RawMessage{}
	}
	return &s, nil
}

func encodeSettingsDocument(s *Settings) ([]byte, error) {
	if s == nil {
		return []byte("{}\n"), nil
	}
	out, err := jsonv2.Marshal(s, configMarshalOpts, jsontext.WithIndent("  "))
	if err != nil {
		return nil, fmt.Errorf("encode settings.json: %w", err)
	}
	out = append(out, '\n')
	return out, nil
}

func decodeConfigFragment[T any](raw []byte) (*T, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var v T
	if err := jsonv2.Unmarshal(raw, &v, configUnmarshalOpts); err != nil {
		return nil, err
	}
	return &v, nil
}

func encodeConfigFragment[T any](v *T) (json.RawMessage, error) {
	if v == nil {
		return nil, nil
	}
	out, err := jsonv2.Marshal(v, configMarshalOpts)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(out), nil
}
