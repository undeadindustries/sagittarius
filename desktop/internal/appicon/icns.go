package appicon

import (
	"bytes"
	"encoding/binary"
	"fmt"
)

// icnsMagic opens every Apple Icon Image file.
const icnsMagic = "icns"

// icnsHeaderLen is the size of the file header and of each element header:
// a four-byte OSType followed by a big-endian uint32 length that includes the
// header itself.
const icnsHeaderLen = 8

// icnsElements maps PNG-capable ICNS OSTypes (macOS 10.7+) to pixel sizes.
// It mirrors what `iconutil -c icns` emits for a full .iconset, including the
// @2x Retina variants, so Finder and the Dock pick a crisp image at every
// scale.
var icnsElements = []struct {
	osType string
	size   int
}{
	{"icp4", 16},
	{"ic11", 32}, // 16x16@2x
	{"icp5", 32},
	{"ic12", 64}, // 32x32@2x
	{"ic07", 128},
	{"ic13", 256}, // 128x128@2x
	{"ic08", 256},
	{"ic14", 512}, // 256x256@2x
	{"ic09", 512},
	{"ic10", 1024}, // 512x512@2x
}

// ICNS encodes the app icon as an Apple Icon Image file.
//
// It exists so `make desktop-app` does not depend on `iconutil`. That tool is
// macOS-only and fails with a bare "Invalid Iconset" inside restricted
// sandboxes. The format is simple enough to write directly: a header followed
// by length-prefixed PNG payloads.
func ICNS() ([]byte, error) {
	cache := make(map[int][]byte, len(icnsElements))
	var body bytes.Buffer
	for _, e := range icnsElements {
		raw, ok := cache[e.size]
		if !ok {
			var err error
			raw, err = PNG(e.size)
			if err != nil {
				return nil, fmt.Errorf("render %s (%dpx): %w", e.osType, e.size, err)
			}
			cache[e.size] = raw
		}
		if err := writeICNSElement(&body, e.osType, raw); err != nil {
			return nil, err
		}
	}

	var out bytes.Buffer
	out.Grow(icnsHeaderLen + body.Len())
	if err := writeICNSElement(&out, icnsMagic, body.Bytes()); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// writeICNSElement appends one OSType + length + payload record. The length
// field counts the eight header bytes, per the ICNS layout.
func writeICNSElement(buf *bytes.Buffer, osType string, payload []byte) error {
	if len(osType) != 4 {
		return fmt.Errorf("icns OSType %q must be 4 bytes", osType)
	}
	total := uint64(icnsHeaderLen) + uint64(len(payload))
	if total > uint64(^uint32(0)) {
		return fmt.Errorf("icns element %s too large: %d bytes", osType, total)
	}
	buf.WriteString(osType)
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(total))
	buf.Write(length[:])
	buf.Write(payload)
	return nil
}
