package config

import (
	"encoding/json"
	"testing"
)

func TestEditorLSPSettingsRoundTrip(t *testing.T) {
	t.Parallel()

	s, err := decodeConfigFragment[SagittariusSettings]([]byte(`{"editorLsp":{"enabled":false,"future":1}}`))
	if err != nil {
		t.Fatalf("decodeConfigFragment: %v", err)
	}
	if s.EditorLSP == nil || s.EditorLSP.Enabled == nil || *s.EditorLSP.Enabled {
		t.Fatalf("EditorLSP = %+v, want enabled=false", s.EditorLSP)
	}
	if _, ok := s.Extra["editorLsp"]; ok {
		t.Fatal("editorLsp leaked into Extra")
	}
	raw, err := encodeConfigFragment(s)
	if err != nil {
		t.Fatalf("encodeConfigFragment: %v", err)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("unmarshal serialized: %v", err)
	}
	reparsed, err := decodeConfigFragment[EditorLSPSettings](obj["editorLsp"])
	if err != nil {
		t.Fatalf("decodeConfigFragment(editorLsp): %v", err)
	}
	if reparsed == nil || reparsed.Enabled == nil || *reparsed.Enabled {
		t.Fatalf("reserialized = %+v", reparsed)
	}
	if reparsed.Extra["future"] == nil {
		t.Fatal("unknown key dropped on round trip")
	}
}

func TestMarshalEditorLSPSettingsOmitsEmpty(t *testing.T) {
	t.Parallel()
	raw, err := encodeConfigFragment(&SagittariusSettings{EditorLSP: &EditorLSPSettings{}})
	if err != nil {
		t.Fatalf("encodeConfigFragment: %v", err)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, ok := obj["editorLsp"]; ok {
		t.Fatalf("raw = %s, want empty editorLsp omitted", raw)
	}
}

func TestEditorLSPEnabledMerge(t *testing.T) {
	t.Parallel()

	on, off := true, false
	withLSP := func(v *bool) *Settings {
		return &Settings{Sagittarius: &SagittariusSettings{EditorLSP: &EditorLSPSettings{Enabled: v}}}
	}
	tests := []struct {
		name    string
		global  *Settings
		project *Settings
		want    bool
	}{
		{name: "nothing set defaults on", want: true},
		{name: "empty blocks default on", global: withLSP(nil), project: withLSP(nil), want: true},
		{name: "global off", global: withLSP(&off), want: false},
		{name: "project opts out", global: withLSP(&on), project: withLSP(&off), want: false},
		{name: "project re-enables", global: withLSP(&off), project: withLSP(&on), want: true},
		{name: "unset project keeps global off", global: withLSP(&off), project: withLSP(nil), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := EditorLSPEnabled(mergeSettings(tt.global, tt.project)); got != tt.want {
				t.Fatalf("EditorLSPEnabled = %v, want %v", got, tt.want)
			}
		})
	}
}
