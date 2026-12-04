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

	// At full size the plate is dark obsidian-violet while the arrow transitions
	// from lavender/orchid through the shaft to cyan at the tip.
	img, err := Render(1024)
	if err != nil {
		t.Fatal(err)
	}
	// Upper-left interior of the plate (away from the diagonal arrow) stays dark.
	plateSample := img.NRGBAAt(240, 240)
	if plateSample.R > 0x45 || plateSample.G > 0x35 || plateSample.B > 0x65 {
		t.Fatalf("plate sample = %+v, want dark obsidian-violet background", plateSample)
	}
	// Midpoint of the main arrow shaft (7,29)-(28,8) is grid (17.5,18.5),
	// which maps to the canvas centre (soft orchid stop).
	mid := img.NRGBAAt(512, 512)
	if mid.R < 0xD0 || mid.B < 0xD0 || mid.R <= plateSample.R+0x80 {
		t.Fatalf("glyph centre colour = %+v, want bright orchid gradient stop", mid)
	}
	// Arrowhead at grid (28, 8) maps to (512 + 10.5*22, 512 - 10.5*22) = (743, 281) (cyan stop).
	tip := img.NRGBAAt(743, 281)
	if tip.G < 0xC0 || tip.B < 0xD0 || tip.B <= tip.R {
		t.Fatalf("glyph tip colour = %+v, want luminous cyan gradient stop", tip)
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
