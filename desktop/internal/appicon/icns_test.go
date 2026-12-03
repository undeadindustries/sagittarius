package appicon

import (
	"bytes"
	"encoding/binary"
	"image/png"
	"testing"
)

// TestICNSLayout walks the encoded file the way macOS does. Every element
// must have a known OSType, a length that includes its header, and a PNG
// payload at the size that type promises. Element lengths must add up to the
// file header's total.
func TestICNSLayout(t *testing.T) {
	t.Parallel()
	raw, err := ICNS()
	if err != nil {
		t.Fatalf("ICNS: %v", err)
	}
	if got := string(raw[:4]); got != icnsMagic {
		t.Fatalf("magic = %q, want %q", got, icnsMagic)
	}
	if got := binary.BigEndian.Uint32(raw[4:8]); int(got) != len(raw) {
		t.Fatalf("header length = %d, file is %d bytes", got, len(raw))
	}

	want := make(map[string]int, len(icnsElements))
	for _, e := range icnsElements {
		want[e.osType] = e.size
	}
	seen := make(map[string]bool, len(icnsElements))
	for off := icnsHeaderLen; off < len(raw); {
		if len(raw)-off < icnsHeaderLen {
			t.Fatalf("truncated element header at offset %d", off)
		}
		osType := string(raw[off : off+4])
		n := int(binary.BigEndian.Uint32(raw[off+4 : off+8]))
		if n < icnsHeaderLen || off+n > len(raw) {
			t.Fatalf("%s: bad length %d at offset %d", osType, n, off)
		}
		size, ok := want[osType]
		if !ok {
			t.Fatalf("unexpected OSType %q", osType)
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(raw[off+icnsHeaderLen : off+n]))
		if err != nil {
			t.Fatalf("%s: payload is not PNG: %v", osType, err)
		}
		if cfg.Width != size || cfg.Height != size {
			t.Fatalf("%s: %dx%d, want %dx%d", osType, cfg.Width, cfg.Height, size, size)
		}
		seen[osType] = true
		off += n
	}
	if len(seen) != len(icnsElements) {
		t.Fatalf("saw %d element types, want %d", len(seen), len(icnsElements))
	}
}

func TestWriteICNSElementRejectsBadOSType(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	if err := writeICNSElement(&buf, "ic1", nil); err == nil {
		t.Fatal("3-byte OSType accepted")
	}
}
