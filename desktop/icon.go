package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"log/slog"
	"math"

	"github.com/undeadindustries/sagittarius/desktop/internal/appicon"
)

// dockIconSize is the PNG edge passed to NSApplication for the live Dock tile.
const dockIconSize = 512

// dockIcon renders the full-colour gradient Dock icon at startup. Setting the
// NSApplication icon explicitly alongside the bundled Sagittarius.icns ensures
// macOS LaunchServices caches and Dark-Icon auto-bleaching never flatten the
// gradient arrow to plain white while the app is running. The menu-bar
// template icon is monochrome by design and is only used for the system tray.
func dockIcon() []byte {
	raw, err := appicon.PNG(dockIconSize)
	if err != nil {
		slog.Warn("render dock icon", "err", err)
		return nil
	}
	return raw
}

// trayColorIconSize is large enough for HiDPI panels; the tray scales it down.
const trayColorIconSize = 64

// trayColorIcon renders the full-colour icon for Linux and Windows trays,
// which show icons as-is rather than tinting a template to the panel theme.
func trayColorIcon() []byte {
	raw, err := appicon.PNG(trayColorIconSize)
	if err != nil {
		slog.Warn("render tray icon", "err", err)
		return nil
	}
	return raw
}

// buildTrayTemplateIcon generates a clean 36x36 monochrome bow-and-arrow
// template PNG for the macOS menu bar (alpha-only black pixels so macOS
// automatically adapts it to light and dark menu bars).
func buildTrayTemplateIcon() []byte {
	const size = 36
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	ink := color.NRGBA{R: 0, G: 0, B: 0, A: 235}

	putThick := func(cx, cy, radius float64) {
		minX := max(0, int(math.Floor(cx-radius-1)))
		maxX := min(size-1, int(math.Ceil(cx+radius+1)))
		minY := max(0, int(math.Floor(cy-radius-1)))
		maxY := min(size-1, int(math.Ceil(cy+radius+1)))
		for y := minY; y <= maxY; y++ {
			for x := minX; x <= maxX; x++ {
				d := math.Hypot(float64(x)+0.5-cx, float64(y)+0.5-cy)
				if d <= radius {
					img.SetNRGBA(x, y, ink)
				} else if d <= radius+0.9 {
					alpha := uint8(float64(ink.A) * (1.0 - (d-radius)/0.9))
					cur := img.NRGBAAt(x, y)
					if alpha > cur.A {
						img.SetNRGBA(x, y, color.NRGBA{A: alpha})
					}
				}
			}
		}
	}

	drawSegment := func(x0, y0, x1, y1, r float64) {
		steps := int(math.Ceil(math.Hypot(x1-x0, y1-y0) * 2))
		for i := 0; i <= steps; i++ {
			t := float64(i) / float64(max(1, steps))
			putThick(x0+(x1-x0)*t, y0+(y1-y0)*t, r)
		}
	}

	// Diagonal Sagittarius arrow (bottom-left to top-right).
	drawSegment(7, 29, 28, 8, 1.45)
	// Arrowhead.
	drawSegment(28, 8, 19.5, 8.5, 1.35)
	drawSegment(28, 8, 27.5, 16.5, 1.35)
	// Crossbar near base (classical Sagittarius glyph).
	drawSegment(10.5, 18.5, 17.5, 25.5, 1.3)

	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}
