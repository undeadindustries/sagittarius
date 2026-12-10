// Package promptimg validates inline multimodal prompt images against the
// allowed MIME set and byte-size ceiling.
package promptimg

import (
	"fmt"
	"strings"
)

// DefaultMaxBytes is the default per-image byte ceiling (5 MiB).
const DefaultMaxBytes = 5 * 1024 * 1024

// Allowed image and inline document MIME types.
const (
	MIMEPNG  = "image/png"
	MIMEJPEG = "image/jpeg"
	MIMEWebP = "image/webp"
	MIMEGIF  = "image/gif"
	MIMEPDF  = "application/pdf"
)

var allowedMIMEs = map[string]struct{}{
	MIMEPNG:  {},
	MIMEJPEG: {},
	MIMEWebP: {},
	MIMEGIF:  {},
}

// NormalizeMIME canonicalizes an image MIME string (aliasing image/jpg to
// image/jpeg).
func NormalizeMIME(mime string) string {
	mime = strings.ToLower(strings.TrimSpace(mime))
	if mime == "image/jpg" {
		return MIMEJPEG
	}
	return mime
}

// Allowed reports whether mime is in the supported image allowlist.
func Allowed(mime string) bool {
	_, ok := allowedMIMEs[NormalizeMIME(mime)]
	return ok
}

// Validate checks mime against the allowlist and size against DefaultMaxBytes.
func Validate(mime string, size int) error {
	return ValidateCap(mime, size, DefaultMaxBytes)
}

// ValidateCap checks mime against the allowlist and size against maxBytes
// (falling back to DefaultMaxBytes when maxBytes <= 0).
func ValidateCap(mime string, size, maxBytes int) error {
	norm := NormalizeMIME(mime)
	if _, ok := allowedMIMEs[norm]; !ok {
		return fmt.Errorf("unsupported image type %q (want png, jpeg, webp, or gif)", mime)
	}
	if size <= 0 {
		return fmt.Errorf("image is empty")
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	if size > maxBytes {
		return fmt.Errorf("image is %d bytes (max %d)", size, maxBytes)
	}
	return nil
}

// AllowedInlineMIME reports whether mime is a supported inline binary
// attachment (image or PDF document).
func AllowedInlineMIME(mime string) bool {
	norm := NormalizeMIME(mime)
	if norm == MIMEPDF {
		return true
	}
	_, ok := allowedMIMEs[norm]
	return ok
}

// ValidateInline checks an inline multimodal attachment (image or PDF) against
// the allowed MIME set and DefaultMaxBytes ceiling.
func ValidateInline(mime string, size int) error {
	norm := NormalizeMIME(mime)
	if !AllowedInlineMIME(norm) {
		return fmt.Errorf("unsupported attachment type %q (want png, jpeg, webp, gif, or pdf)", mime)
	}
	if size <= 0 {
		return fmt.Errorf("attachment is empty")
	}
	if size > DefaultMaxBytes {
		return fmt.Errorf("attachment is %d bytes (max %d)", size, DefaultMaxBytes)
	}
	return nil
}
