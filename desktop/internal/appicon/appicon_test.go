package appicon

import (
	"bytes"
	"image/png"
	"testing"
)

func TestRenderPlateGlyphAndTransparentCorners(t *testing.T) {
	t.Parallel()

	for _, size := range []int{16, 64, 1024} {
		img, err := Render(size)
		if err != nil {
			t.Fatalf("Render(%d): %v", size, err)
		}
		if got := img.Bounds().Dx(); got != size {
			t.Fatalf("Render(%d) width = %d", size, got)
		}
		if a := img.NRGBAAt(0, 0).A; a != 0 {
			t.Fatalf("Render(%d) corner alpha = %d, want transparent (outside plate)", size, a)
		}
		if a := img.NRGBAAt(size/2, size/10*2).A; a != 0xFF {
			t.Fatalf("Render(%d) plate alpha = %d, want opaque", size, a)
		}
	}

	// At full size the glyph centre line must be white ink on the plate.
	img, err := Render(1024)
	if err != nil {
		t.Fatal(err)
	}
	// Midpoint of the main arrow shaft (7,29)-(28,8) is grid (17.5,18.5),
	// which maps to the canvas centre.
	if c := img.NRGBAAt(512, 512); c.R < 0xF0 || c.G < 0xF0 || c.B < 0xF0 {
		t.Fatalf("glyph centre colour = %+v, want white ink", c)
	}
}

func TestRenderRejectsInvalidSizes(t *testing.T) {
	t.Parallel()

	for _, size := range []int{0, 8, 4096} {
		if _, err := Render(size); err == nil {
			t.Fatalf("Render(%d) succeeded, want error", size)
		}
	}
}

func TestPNGDecodes(t *testing.T) {
	t.Parallel()

	raw, err := PNG(32)
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("png.Decode: %v", err)
	}
	if img.Bounds().Dx() != 32 {
		t.Fatalf("decoded width = %d, want 32", img.Bounds().Dx())
	}
}
