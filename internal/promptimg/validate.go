package promptimg

import (
	"fmt"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/protocol"
)

// MaxBytes is the compiled-in image cap.
var MaxBytes = protocol.DefaultMaxImageBytes

var allowed = map[string]struct{}{
	protocol.MIMEPNG:  {},
	protocol.MIMEJPEG: {},
	protocol.MIMEWebP: {},
	protocol.MIMEGIF:  {},
}

// Validate checks MIME allowlist and size against the compiled-in cap.
func Validate(mime string, size int) error {
	return ValidateCap(mime, size, MaxBytes)
}

// ValidateCap checks MIME allowlist and size against maxBytes.
func ValidateCap(mime string, size, maxBytes int) error {
	mime = strings.ToLower(strings.TrimSpace(mime))
	if mime == "image/jpg" {
		mime = protocol.MIMEJPEG
	}
	if _, ok := allowed[mime]; !ok {
		return fmt.Errorf("unsupported image type %q (want png, jpeg, webp, or gif)", mime)
	}
	if size <= 0 {
		return fmt.Errorf("image is empty")
	}
	if maxBytes <= 0 {
		maxBytes = MaxBytes
	}
	if size > maxBytes {
		return fmt.Errorf("image is %d bytes (max %d)", size, maxBytes)
	}
	return nil
}

// Allowed reports whether mime is in the allowlist (after aliasing image/jpg).
func Allowed(mime string) bool {
	mime = strings.ToLower(strings.TrimSpace(mime))
	if mime == "image/jpg" {
		mime = protocol.MIMEJPEG
	}
	_, ok := allowed[mime]
	return ok
}
