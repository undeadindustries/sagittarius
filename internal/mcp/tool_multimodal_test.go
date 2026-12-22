package mcp

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/undeadindustries/sagittarius/internal/promptimg"
)

func makeTestPNGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 100, G: 180, B: 220, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func TestFormatCallResultMultimodal(t *testing.T) {
	t.Parallel()
	pngBytes := makeTestPNGBytes(t, 32, 24)
	b64Str := base64.StdEncoding.EncodeToString(pngBytes)

	t.Run("text and image preserves both without base64 leak", func(t *testing.T) {
		t.Parallel()
		res := formatCallResultMultimodal(&sdkmcp.CallToolResult{
			Content: []sdkmcp.Content{
				&sdkmcp.TextContent{Text: "Viewport captured"},
				&sdkmcp.ImageContent{MIMEType: "image/png", Data: pngBytes},
			},
		})
		gotText, _ := res.Data["result"].(string)
		if gotText != "Viewport captured" {
			t.Fatalf("result = %q, want %q", gotText, "Viewport captured")
		}
		if strings.Contains(gotText, b64Str) {
			t.Fatal("raw base64 leaked into result text")
		}
		if len(res.Images) != 1 {
			t.Fatalf("expected 1 image, got %d", len(res.Images))
		}
		if res.Images[0].MIMEType != "image/png" || res.Images[0].Width != 32 || res.Images[0].Height != 24 {
			t.Fatalf("unexpected image metadata: %+v", res.Images[0])
		}
	})

	t.Run("image only emits concise summary instead of raw JSON dump", func(t *testing.T) {
		t.Parallel()
		res := formatCallResultMultimodal(&sdkmcp.CallToolResult{
			Content: []sdkmcp.Content{
				&sdkmcp.ImageContent{MIMEType: "image/png", Data: pngBytes},
			},
		})
		gotText, _ := res.Data["result"].(string)
		if !strings.Contains(gotText, "[Attached 1 image(s): image/png 32x24]") {
			t.Fatalf("unexpected image-only summary: %q", gotText)
		}
		if strings.Contains(gotText, b64Str) {
			t.Fatal("image-only summary must never dump base64")
		}
		if len(res.Images) != 1 {
			t.Fatalf("expected 1 image, got %d", len(res.Images))
		}
	})

	t.Run("double-base64 server fallback succeeds", func(t *testing.T) {
		t.Parallel()
		res := formatCallResultMultimodal(&sdkmcp.CallToolResult{
			Content: []sdkmcp.Content{
				&sdkmcp.ImageContent{MIMEType: "image/png", Data: []byte(b64Str)},
			},
		})
		if len(res.Images) != 1 || !bytes.Equal(res.Images[0].Data, pngBytes) {
			t.Fatalf("expected fallback decode to recover raw PNG bytes, got %d images", len(res.Images))
		}
	})

	t.Run("embedded resource image blob extracted", func(t *testing.T) {
		t.Parallel()
		res := formatCallResultMultimodal(&sdkmcp.CallToolResult{
			Content: []sdkmcp.Content{
				&sdkmcp.EmbeddedResource{
					Resource: &sdkmcp.ResourceContents{
						URI:      "blender://viewport.png",
						MIMEType: "image/png",
						Blob:     pngBytes,
					},
				},
			},
		})
		if len(res.Images) != 1 || res.Images[0].Width != 32 {
			t.Fatalf("expected embedded resource image extracted, got %+v", res.Images)
		}
	})

	t.Run("oversized and invalid MIME rejected with warning", func(t *testing.T) {
		t.Parallel()
		oversized := append(append([]byte(nil), pngBytes...), make([]byte, promptimg.DefaultMaxBytes)...)
		res := formatCallResultMultimodal(&sdkmcp.CallToolResult{
			Content: []sdkmcp.Content{
				&sdkmcp.ImageContent{MIMEType: "image/svg+xml", Data: []byte("<svg></svg>")},
				&sdkmcp.ImageContent{MIMEType: "image/png", Data: oversized},
			},
		})
		if len(res.Images) != 0 {
			t.Fatalf("expected 0 valid images, got %d", len(res.Images))
		}
		warnings, _ := res.Data["image_warnings"].([]string)
		if len(warnings) != 2 {
			t.Fatalf("expected 2 image_warnings, got %+v", warnings)
		}
	})

	t.Run("untyped embedded resource sniffs png and binary non-image omits base64", func(t *testing.T) {
		t.Parallel()
		res := formatCallResultMultimodal(&sdkmcp.CallToolResult{
			Content: []sdkmcp.Content{
				&sdkmcp.EmbeddedResource{
					Resource: &sdkmcp.ResourceContents{
						URI:      "mcp://raw-shot",
						MIMEType: "application/octet-stream",
						Blob:     pngBytes,
					},
				},
				&sdkmcp.EmbeddedResource{
					Resource: &sdkmcp.ResourceContents{
						URI:      "mcp://mesh.bin",
						MIMEType: "application/octet-stream",
						Blob:     []byte{0x00, 0x01, 0x02, 0x03, 0xFE, 0xFF},
					},
				},
			},
		})
		if len(res.Images) != 1 || res.Images[0].MIMEType != "image/png" {
			t.Fatalf("expected untyped PNG blob to be sniffed as image/png, got %+v", res.Images)
		}
		gotText, _ := res.Data["result"].(string)
		if !strings.Contains(gotText, "[Binary resource omitted: application/octet-stream, 6 bytes]") {
			t.Fatalf("expected binary omission note, got %q", gotText)
		}
	})
}
