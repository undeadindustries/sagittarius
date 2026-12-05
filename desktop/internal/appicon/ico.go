package appicon

import (
	"bytes"
	"encoding/binary"
	"fmt"
)

// icoSizes are the frames Windows Explorer, the taskbar, and Alt-Tab ask for.
// 256 is the largest size the ICO directory can describe.
var icoSizes = []int{16, 32, 48, 256}

// icoTypeIcon is the ICONDIR type field for .ico (2 would be .cur).
const icoTypeIcon = 1

// icoDirHeaderLen and icoEntryLen are the fixed ICONDIR and ICONDIRENTRY sizes.
const (
	icoDirHeaderLen = 6
	icoEntryLen     = 16
	icoMaxEdge      = 256
	icoBitsPerPixel = 32
)

// ICO encodes the app icon as a Windows icon file with PNG-compressed frames.
//
// It exists so Windows builds can embed and ship an icon without ImageMagick
// or other host tools. PNG frames inside ICO are supported since Windows
// Vista, which keeps the encoder to a header, a directory, and payloads.
func ICO() ([]byte, error) {
	frames := make([][]byte, len(icoSizes))
	for i, size := range icoSizes {
		raw, err := PNG(size)
		if err != nil {
			return nil, fmt.Errorf("render ico frame %dpx: %w", size, err)
		}
		frames[i] = raw
	}
	return encodeICO(icoSizes, frames)
}

// encodeICO writes the ICONDIR, one ICONDIRENTRY per frame, then the payloads.
// It is split from ICO so the container layout can be tested with tiny frames.
func encodeICO(sizes []int, frames [][]byte) ([]byte, error) {
	if len(sizes) != len(frames) || len(sizes) == 0 {
		return nil, fmt.Errorf("ico: %d sizes for %d frames", len(sizes), len(frames))
	}
	var buf bytes.Buffer
	header := [icoDirHeaderLen]byte{}
	binary.LittleEndian.PutUint16(header[2:], icoTypeIcon)
	binary.LittleEndian.PutUint16(header[4:], uint16(len(frames))) //nolint:gosec // len bounded by icoSizes
	buf.Write(header[:])

	offset := icoDirHeaderLen + icoEntryLen*len(frames)
	for i, size := range sizes {
		if size < 1 || size > icoMaxEdge {
			return nil, fmt.Errorf("ico: frame edge %d outside [1, %d]", size, icoMaxEdge)
		}
		var entry [icoEntryLen]byte
		// A zero width/height byte means 256 in the ICO format.
		edge := byte(size % icoMaxEdge) //nolint:gosec // size checked above
		entry[0], entry[1] = edge, edge
		binary.LittleEndian.PutUint16(entry[4:], 1) // colour planes
		binary.LittleEndian.PutUint16(entry[6:], icoBitsPerPixel)
		binary.LittleEndian.PutUint32(entry[8:], uint32(len(frames[i]))) //nolint:gosec // PNG frames are far below 4 GiB
		binary.LittleEndian.PutUint32(entry[12:], uint32(offset))        //nolint:gosec // same bound
		buf.Write(entry[:])
		offset += len(frames[i])
	}
	for _, f := range frames {
		buf.Write(f)
	}
	return buf.Bytes(), nil
}
