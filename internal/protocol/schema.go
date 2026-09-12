package protocol

import (
	"encoding/json"
	"fmt"

	"github.com/google/jsonschema-go/jsonschema"
)

// GenerateSchema returns the frozen v1 JSON Schema for the session protocol types.
func GenerateSchema() ([]byte, error) {
	opts := &jsonschema.ForOptions{IgnoreInvalidTypes: true}
	defs := map[string]any{}
	put := func(name string, s *jsonschema.Schema, err error) error {
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		defs[name] = s
		return nil
	}
	s, err := jsonschema.For[InitializeParams](opts)
	if err = put("InitializeParams", s, err); err != nil {
		return nil, err
	}
	s, err = jsonschema.For[InitializeResult](opts)
	if err = put("InitializeResult", s, err); err != nil {
		return nil, err
	}
	s, err = jsonschema.For[SessionNewParams](opts)
	if err = put("SessionNewParams", s, err); err != nil {
		return nil, err
	}
	s, err = jsonschema.For[SessionHandle](opts)
	if err = put("SessionHandle", s, err); err != nil {
		return nil, err
	}
	s, err = jsonschema.For[PromptParams](opts)
	if err = put("PromptParams", s, err); err != nil {
		return nil, err
	}
	s, err = jsonschema.For[ContentBlock](opts)
	if err = put("ContentBlock", s, err); err != nil {
		return nil, err
	}
	s, err = jsonschema.For[Update](opts)
	if err = put("Update", s, err); err != nil {
		return nil, err
	}
	s, err = jsonschema.For[ConfirmParams](opts)
	if err = put("ConfirmParams", s, err); err != nil {
		return nil, err
	}
	s, err = jsonschema.For[ConfirmResult](opts)
	if err = put("ConfirmResult", s, err); err != nil {
		return nil, err
	}
	s, err = jsonschema.For[AskParams](opts)
	if err = put("AskParams", s, err); err != nil {
		return nil, err
	}
	s, err = jsonschema.For[AskResult](opts)
	if err = put("AskResult", s, err); err != nil {
		return nil, err
	}
	doc := map[string]any{
		"$schema":         "https://json-schema.org/draft/2020-12/schema",
		"$id":             "https://undeadindustries.com/sagittarius/protocol/v1.json",
		"title":           "Sagittarius Session Protocol",
		"protocolVersion": ProtocolVersion,
		"$defs":           defs,
	}
	return json.MarshalIndent(doc, "", "  ")
}
