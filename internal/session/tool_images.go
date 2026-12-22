package session

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/provider"
)

// toolImageMetaFromInline extracts compact metadata (MIME, byte size, pixel
// dimensions, and SHA-256 digest) for session JSONL persistence so tool-returned
// screenshots never bloat session files with multi-megabyte base64 blobs.
func toolImageMetaFromInline(images []provider.InlineData) []ToolImageMeta {
	if len(images) == 0 {
		return nil
	}
	out := make([]ToolImageMeta, 0, len(images))
	for _, img := range images {
		if len(img.Data) == 0 {
			continue
		}
		sum := sha256.Sum256(img.Data)
		out = append(out, ToolImageMeta{
			MIMEType: img.MIMEType,
			Bytes:    len(img.Data),
			Width:    img.Width,
			Height:   img.Height,
			SHA256:   hex.EncodeToString(sum[:]),
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// withOmittedToolImagesNote returns a shallow-cloned response map annotated with
// a deterministic placeholder describing tool images that were omitted from
// session JSONL replay.
func withOmittedToolImagesNote(resp map[string]any, metas []ToolImageMeta) map[string]any {
	if len(metas) == 0 {
		return resp
	}
	out := make(map[string]any, len(resp)+1)
	maps.Copy(out, resp)
	notes := make([]string, 0, len(metas))
	for _, m := range metas {
		notes = append(notes, formatToolImageReplayNote(m))
	}
	out["images_omitted"] = strings.Join(notes, "; ")
	return out
}

func formatToolImageReplayNote(m ToolImageMeta) string {
	mime := m.MIMEType
	if mime == "" {
		mime = "image"
	}
	sizeStr := formatImageByteCount(m.Bytes)
	if m.Width > 0 && m.Height > 0 {
		return fmt.Sprintf("[tool image omitted on replay: %s %dx%d, %s]", mime, m.Width, m.Height, sizeStr)
	}
	return fmt.Sprintf("[tool image omitted on replay: %s, %s]", mime, sizeStr)
}

func formatImageByteCount(n int) string {
	if n >= 1024*1024 {
		return fmt.Sprintf("%.1f MiB", float64(n)/(1024*1024))
	}
	if n >= 1024 {
		return fmt.Sprintf("%.1f KiB", float64(n)/1024)
	}
	return fmt.Sprintf("%d B", n)
}
