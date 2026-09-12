package protocol_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/protocol"
)

func TestDefaultMaxImageBytesMatchesConfig(t *testing.T) {
	if protocol.DefaultMaxImageBytes != 5*1024*1024 {
		t.Fatalf("DefaultMaxImageBytes = %d, want 5 MiB", protocol.DefaultMaxImageBytes)
	}
}

func TestGenerateSchemaMatchesCheckedIn(t *testing.T) {
	got, err := protocol.GenerateSchema()
	if err != nil {
		t.Fatalf("GenerateSchema: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(got, &parsed); err != nil {
		t.Fatalf("schema is not JSON: %v", err)
	}
	if parsed["protocolVersion"] != float64(protocol.ProtocolVersion) {
		t.Fatalf("schema protocolVersion = %v, want %d", parsed["protocolVersion"], protocol.ProtocolVersion)
	}
	wantPath := filepath.Join("..", "..", "docs", "protocol", "schema", "v1.json")
	want, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatalf("read %s: %v (run sagittarius protocol schema > %s)", wantPath, err, wantPath)
	}
	if !bytes.Equal(bytes.TrimSpace(got), bytes.TrimSpace(want)) {
		t.Fatalf("checked-in schema does not match GenerateSchema(); regenerate docs/protocol/schema/v1.json")
	}
}
