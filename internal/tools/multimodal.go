package tools

import (
	"fmt"
	"path/filepath"

	"github.com/undeadindustries/sagittarius/internal/promptimg"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

// maxLivePreviewImageBytes caps the total raw image bytes forwarded on a single
// StreamToolResult event for Desktop thumbnail previews so large multi-image
// batches never stall the IPC stream.
const maxLivePreviewImageBytes = 2 * 1024 * 1024

// validateToolImages enforces promptimg MIME/size invariants on every image
// returned by a MultimodalTool and constructs bounded ui.ToolImage previews for
// live TUI/Desktop tool cards.
func validateToolImages(
	raw []provider.InlineData,
	result map[string]any,
	ws *Workspace,
) (validated []provider.InlineData, previews []ui.ToolImage, warnings []string) {
	if len(raw) == 0 {
		return nil, nil, nil
	}

	var relPath string
	if fp, ok := result["file_path"].(string); ok && fp != "" {
		relPath = fp
		if ws != nil {
			if abs, err := ws.ResolvePath(fp); err == nil {
				if rel, rErr := ws.RelativePath(abs); rErr == nil && rel != "" && rel != "." {
					relPath = filepath.ToSlash(rel)
				}
			}
		}
	}

	previewBudget := maxLivePreviewImageBytes
	for _, img := range raw {
		mime, w, h, err := promptimg.SniffAndValidate(img.MIMEType, img.Data)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("skipped invalid tool image: %v", err))
			continue
		}
		if w == 0 {
			w = img.Width
		}
		if h == 0 {
			h = img.Height
		}
		validated = append(validated, provider.InlineData{
			MIMEType: mime,
			Data:     img.Data,
			Width:    w,
			Height:   h,
		})
		preview := ui.ToolImage{
			MIMEType: mime,
			Width:    w,
			Height:   h,
			Bytes:    len(img.Data),
			Path:     relPath,
		}
		if len(img.Data) <= previewBudget {
			preview.Data = img.Data
			previewBudget -= len(img.Data)
		}
		previews = append(previews, preview)
	}
	return validated, previews, warnings
}
