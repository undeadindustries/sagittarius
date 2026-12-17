package protocol_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func TestGenerateSchemaMatchesCommittedV2(t *testing.T) {
	got, err := protocol.GenerateSchema()
	if err != nil {
		t.Fatalf("GenerateSchema: %v", err)
	}

	var parsed map[string]any
	if err := json.Unmarshal(got, &parsed); err != nil {
		t.Fatalf("schema is not valid JSON: %v", err)
	}
	if parsed["protocolVersion"] != float64(protocol.ProtocolVersion) {
		t.Fatalf("protocolVersion = %v, want %d", parsed["protocolVersion"], protocol.ProtocolVersion)
	}

	schemaPath := filepath.Join("..", "..", "docs", "protocol", "schema", "v2.json")
	if os.Getenv("SAGITTARIUS_UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll(filepath.Dir(schemaPath), 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(schemaPath, got, 0o644); err != nil {
			t.Fatalf("WriteFile(%s): %v", schemaPath, err)
		}
	}

	want, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatalf("read %s: %v", schemaPath, err)
	}
	want = bytes.ReplaceAll(want, []byte("\r\n"), []byte("\n"))
	if !bytes.Equal(bytes.TrimSpace(got), bytes.TrimSpace(want)) {
		t.Fatalf("committed schema %s drifted from protocol.GenerateSchema()", schemaPath)
	}
}
