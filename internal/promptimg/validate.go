// Package promptimg validates inline multimodal prompt images against the
// allowed MIME set and byte-size ceiling.
package promptimg

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"path/filepath"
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

// IsImageExtension reports whether path ends with a supported image file extension.
func IsImageExtension(path string) bool {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(path))) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif":
		return true
	default:
		return false
	}
}

// SniffMIME inspects leading magic bytes and returns a canonical allowed image
// MIME type, or "" if data does not match PNG, JPEG, WebP, or GIF.
func SniffMIME(data []byte) string {
	switch {
	case len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
		return MIMEPNG
	case len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF:
		return MIMEJPEG
	case len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")):
		return MIMEWebP
	case len(data) >= 6 && (bytes.Equal(data[:6], []byte("GIF87a")) || bytes.Equal(data[:6], []byte("GIF89a"))):
		return MIMEGIF
	default:
		return ""
	}
}

// DecodeDimensions parses pixel width and height from PNG, JPEG, GIF, or WebP
// headers without decoding full pixel buffers. Returns (0, 0) when headers are
// unrecognized or truncated.
func DecodeDimensions(data []byte) (width, height int) {
	if len(data) == 0 {
		return 0, 0
	}
	if SniffMIME(data) == MIMEWebP {
		return decodeWebPDimensions(data)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0
	}
	return cfg.Width, cfg.Height
}

func decodeWebPDimensions(data []byte) (int, int) {
	if len(data) < 16 {
		return 0, 0
	}
	chunk := string(data[12:16])
	switch chunk {
	case "VP8X":
		if len(data) < 30 {
			return 0, 0
		}
		w := 1 + (int(data[24]) | int(data[25])<<8 | int(data[26])<<16)
		h := 1 + (int(data[27]) | int(data[28])<<8 | int(data[29])<<16)
		return w, h
	case "VP8L":
		if len(data) < 25 || data[20] != 0x2F {
			return 0, 0
		}
		bits := binary.LittleEndian.Uint32(data[21:25])
		w := int(bits&0x3FFF) + 1
		h := int((bits>>14)&0x3FFF) + 1
		return w, h
	case "VP8 ":
		if len(data) < 30 || data[23] != 0x9D || data[24] != 0x01 || data[25] != 0x2A {
			return 0, 0
		}
		w := int(binary.LittleEndian.Uint16(data[26:28]) & 0x3FFF)
		h := int(binary.LittleEndian.Uint16(data[28:30]) & 0x3FFF)
		return w, h
	default:
		return 0, 0
	}
}

// SniffAndValidate verifies that data is a non-empty, size-bounded, supported
// image (PNG, JPEG, WebP, or GIF) by inspecting its magic bytes and header
// dimensions against DefaultMaxBytes. Declared MIME types that disagree with
// sniffed image magic bytes and truncated/corrupt 0x0 headers are rejected.
func SniffAndValidate(declaredMIME string, data []byte) (normMIME string, width, height int, err error) {
	if len(data) == 0 {
		return "", 0, 0, fmt.Errorf("image is empty")
	}
	if len(data) > DefaultMaxBytes {
		return "", 0, 0, fmt.Errorf("image is %d bytes (max %d)", len(data), DefaultMaxBytes)
	}
	sniffed := SniffMIME(data)
	normDeclared := NormalizeMIME(declaredMIME)
	if sniffed == "" {
		if normDeclared != "" && !Allowed(normDeclared) {
			return "", 0, 0, fmt.Errorf("unsupported image type %q (want png, jpeg, webp, or gif)", declaredMIME)
		}
		return "", 0, 0, fmt.Errorf("data is not a valid png, jpeg, webp, or gif image")
	}
	if normDeclared != "" && normDeclared != "application/octet-stream" && normDeclared != sniffed {
		return "", 0, 0, fmt.Errorf("image MIME mismatch: declared %q, sniffed %q", declaredMIME, sniffed)
	}
	w, h := DecodeDimensions(data)
	if w <= 0 || h <= 0 {
		return "", 0, 0, fmt.Errorf("corrupt or truncated %s image header", sniffed)
	}
	return sniffed, w, h, nil
}
