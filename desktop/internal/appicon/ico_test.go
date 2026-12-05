package appicon

import (
	"bytes"
	"encoding/binary"
	"image/png"
	"testing"
)

func TestEncodeICOLayout(t *testing.T) {
	t.Parallel()

	frames := [][]byte{[]byte("aaaa"), []byte("bbbbbb")}
	raw, err := encodeICO([]int{16, 256}, frames)
	if err != nil {
		t.Fatalf("encodeICO: %v", err)
	}
	if got := binary.LittleEndian.Uint16(raw[2:]); got != icoTypeIcon {
		t.Fatalf("type = %d, want %d", got, icoTypeIcon)
	}
	if got := binary.LittleEndian.Uint16(raw[4:]); got != 2 {
		t.Fatalf("count = %d, want 2", got)
	}
	first := raw[icoDirHeaderLen:]
	second := raw[icoDirHeaderLen+icoEntryLen:]
	if first[0] != 16 || second[0] != 0 {
		t.Fatalf("edges = %d,%d; want 16 and 0 (=256)", first[0], second[0])
	}
	off1 := binary.LittleEndian.Uint32(first[12:])
	off2 := binary.LittleEndian.Uint32(second[12:])
	if want := uint32(icoDirHeaderLen + 2*icoEntryLen); off1 != want {
		t.Fatalf("offset1 = %d, want %d", off1, want)
	}
	if string(raw[off1:off1+4]) != "aaaa" || string(raw[off2:off2+6]) != "bbbbbb" {
		t.Fatal("payloads not at their directory offsets")
	}
}

func TestEncodeICORejectsBadInput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		sizes  []int
		frames [][]byte
	}{
		{"empty", nil, nil},
		{"mismatch", []int{16}, nil},
		{"too large", []int{512}, [][]byte{{1}}},
		{"zero", []int{0}, [][]byte{{1}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := encodeICO(tc.sizes, tc.frames); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestICOFramesDecode(t *testing.T) {
	t.Parallel()

	raw, err := ICO()
	if err != nil {
		t.Fatalf("ICO: %v", err)
	}
	n := int(binary.LittleEndian.Uint16(raw[4:]))
	if n != len(icoSizes) {
		t.Fatalf("frames = %d, want %d", n, len(icoSizes))
	}
	for i := range n {
		e := raw[icoDirHeaderLen+i*icoEntryLen:]
		size := binary.LittleEndian.Uint32(e[8:])
		off := binary.LittleEndian.Uint32(e[12:])
		cfg, err := png.DecodeConfig(bytes.NewReader(raw[off : off+size]))
		if err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		if cfg.Width != icoSizes[i] {
			t.Fatalf("frame %d width = %d, want %d", i, cfg.Width, icoSizes[i])
		}
	}
}
