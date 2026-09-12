package agent

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/undeadindustries/sagittarius/internal/promptimg"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

// pullImageMentions lifts @shot.png (and similar) attachments out of the
// prompt so atmention.Expand does not reject them as binary.
func pullImageMentions(ws *tools.Workspace, text string) (string, []ui.Image) {
	if ws == nil || text == "" {
		return text, nil
	}
	var images []ui.Image
	var b strings.Builder
	i := 0
	for i < len(text) {
		if text[i] == '@' && (i == 0 || isMentionBoundary(rune(text[i-1]))) {
			end := i + 1
			for end < len(text) && !isMentionBoundary(rune(text[end])) {
				end++
			}
			token := text[i+1 : end]
			if img, ok := loadMentionImage(ws, token); ok {
				images = append(images, img)
				if b.Len() > 0 && !strings.HasSuffix(b.String(), " ") {
					b.WriteByte(' ')
				}
				b.WriteString(token)
				i = end
				continue
			}
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String(), images
}

func isMentionBoundary(r rune) bool {
	return unicode.IsSpace(r) || r == ',' || r == ';' || r == ')'
}

func loadMentionImage(ws *tools.Workspace, rel string) (ui.Image, bool) {
	rel = strings.TrimSpace(rel)
	if rel == "" || strings.Contains(rel, "..") {
		return ui.Image{}, false
	}
	ext := strings.ToLower(filepath.Ext(rel))
	switch ext {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif":
	default:
		return ui.Image{}, false
	}
	path, err := ws.ResolvePath(rel)
	if err != nil {
		return ui.Image{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return ui.Image{}, false
	}
	mime := http.DetectContentType(data)
	if strings.HasPrefix(mime, "image/webp") || ext == ".webp" {
		mime = "image/webp"
	}
	if ext == ".jpg" || ext == ".jpeg" {
		mime = "image/jpeg"
	}
	if err := promptimg.Validate(mime, len(data)); err != nil {
		return ui.Image{}, false
	}
	return ui.Image{MIMEType: mime, Data: data}, true
}
