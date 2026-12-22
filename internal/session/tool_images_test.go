package session

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"os"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/provider"
)

func TestRecordFunctionResponsesOmitsRawImageBytesFromJSONL(t *testing.T) {
	t.Parallel()
	img := image.NewRGBA(image.Rect(0, 0, 12, 8))
	img.Set(0, 0, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	raw := buf.Bytes()
	b64 := base64.StdEncoding.EncodeToString(raw)

	chatsDir := t.TempDir()
	rec := NewRecorder(chatsDir, "sess-img-test", "hash123", "main")
	rec.RecordFunctionResponses([]provider.FunctionResponse{{
		CallID:   "call_1",
		Name:     "read_file",
		Response: map[string]any{"file_path": "shot.png"},
		Images:   []provider.InlineData{{MIMEType: "image/png", Data: raw, Width: 12, Height: 8}},
	}})

	data, err := os.ReadFile(rec.FilePath())
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if strings.Contains(string(data), b64) {
		t.Fatal("session JSONL must not persist raw base64 bytes for tool-returned images")
	}
	if !strings.Contains(string(data), `"mimeType":"image/png"`) || !strings.Contains(string(data), `"width":12`) {
		t.Fatalf("expected ToolImageMeta in JSONL, got: %s", string(data))
	}

	conv, err := LoadSession(rec.FilePath())
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	history := ConvertToProviderHistory(conv)
	if len(history) != 1 || len(history[0].Parts) != 1 || history[0].Parts[0].FunctionResponse == nil {
		t.Fatalf("unexpected replayed history: %+v", history)
	}
	fr := history[0].Parts[0].FunctionResponse
	if len(fr.Images) != 0 {
		t.Fatalf("expected no replayed binary images, got %d", len(fr.Images))
	}
	note, _ := fr.Response["images_omitted"].(string)
	if !strings.Contains(note, "image/png 12x8") {
		t.Fatalf("expected omitted replay placeholder note, got: %q", note)
	}
}
