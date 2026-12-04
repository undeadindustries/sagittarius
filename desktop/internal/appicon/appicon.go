// Package appicon renders the full-colour Sagittarius application icon.
//
// The icon is drawn procedurally (signed-distance shapes with analytic
// anti-aliasing) so the repository carries no binary art: `make desktop-app`
// renders an .iconset from it and converts it with iconutil, and the running
// app uses the same artwork for its Dock icon. It shares the bow-and-arrow
// glyph geometry with the monochrome menu-bar template icon.
package appicon

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
)

// Geometry is authored on a 1024-unit canvas, the largest macOS icon size,
// following Apple's icon grid: an 824-unit plate inset 100 units per side.
const (
	canvasUnits   = 1024.0
	plateInset    = 100.0
	plateRadius   = 185.0
	glyphScale    = 22.0 // canvas units per glyph-grid unit
	glyphCenterX  = 17.5 // glyph bounding-box centre on its grid
	glyphCenterY  = 18.5
	minRenderSize = 16
	maxRenderSize = 2048
)

var (
	plateTop     = color.NRGBA{R: 0x1C, G: 0x15, B: 0x33, A: 0xFF}
	plateBottom  = color.NRGBA{R: 0x0B, G: 0x09, B: 0x14, A: 0xFF}
	ambientGlow  = color.NRGBA{R: 0x6D, G: 0x28, B: 0xD9, A: 0xFF}
	rimHighlight = color.NRGBA{R: 0xA7, G: 0x8B, B: 0xFA, A: 0xFF}

	// Three-stop TUI brand gradient from arrow tail (lavender-violet) through
	// crossbar/shaft (soft orchid) to arrowhead (sky-cyan).
	glyphStopTail = color.NRGBA{R: 0xA7, G: 0x8B, B: 0xFA, A: 0xFF}
	glyphStopMid  = color.NRGBA{R: 0xF0, G: 0xAB, B: 0xFC, A: 0xFF}
	glyphStopHead = color.NRGBA{R: 0x67, G: 0xE8, B: 0xF9, A: 0xFF}
	glyphCoreTint = color.NRGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 0xFF}
)

// segment is a capsule stroke in glyph-grid units.
type segment struct{ x0, y0, x1, y1, r float64 }

// glyph mirrors buildTrayTemplateIcon: diagonal arrow, two-stroke head, and
// the crossbar of the classical Sagittarius sign.
var glyph = []segment{
	{7, 29, 28, 8, 1.45},
	{28, 8, 19.5, 8.5, 1.35},
	{28, 8, 27.5, 16.5, 1.35},
	{10.5, 18.5, 17.5, 25.5, 1.3},
}

// Render draws the icon at size×size pixels. Sizes outside [16, 2048] are
// rejected because they are never valid macOS icon representations.
func Render(size int) (*image.NRGBA, error) {
	if size < minRenderSize || size > maxRenderSize {
		return nil, fmt.Errorf("icon size %d outside [%d, %d]", size, minRenderSize, maxRenderSize)
	}
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	unitsPerPixel := canvasUnits / float64(size)
	half := (canvasUnits - 2*plateInset) / 2
	for py := range size {
		for px := range size {
			// Sample at the pixel centre, in canvas units.
			x := (float64(px) + 0.5) * unitsPerPixel
			y := (float64(py) + 0.5) * unitsPerPixel
			plateDist := roundedRectSDF(x-canvasUnits/2, y-canvasUnits/2, half, plateRadius)
			plateCov := coverage(plateDist, unitsPerPixel)
			if plateCov == 0 {
				continue
			}
			t := (y - plateInset) / (canvasUnits - 2*plateInset)
			c := lerp(plateTop, plateBottom, clamp01(t))

			// Soft ambient violet glow behind the upper-right half of the plate.
			glowDist := math.Hypot(x-548.0, y-476.0)
			if glowDist < 380.0 {
				w := 1.0 - glowDist/380.0
				c = lerp(c, ambientGlow, 0.18*w*w)
			}

			// Subtle inner bevel highlight around the squircle rim.
			if plateDist > -12.0 && plateDist <= 0.5 {
				rim := clamp01(1.0 + plateDist/12.0)
				c = lerp(c, rimHighlight, 0.16*rim*rim)
			}

			gx := (x-canvasUnits/2)/glyphScale + glyphCenterX
			gy := (y-canvasUnits/2)/glyphScale + glyphCenterY
			arrowCol := glyphGradient(gx, gy)
			gDist := glyphSDFGrid(gx, gy)

			// Soft outer bloom around the arrow strokes.
			if gDist > 0 && gDist < 46.0 {
				b := 1.0 - gDist/46.0
				c = lerp(c, arrowCol, 0.24*b*b)
			}

			if g := coverage(gDist, unitsPerPixel); g > 0 {
				ink := arrowCol
				if gDist < -8.0 {
					core := clamp01((-gDist - 8.0) / 18.0)
					ink = lerp(ink, glyphCoreTint, 0.14*core)
				}
				c = lerp(c, ink, g)
			}
			c.A = uint8(math.Round(255 * plateCov))
			img.SetNRGBA(px, py, c)
		}
	}
	return img, nil
}

// PNG renders the icon and encodes it as PNG.
func PNG(size int) ([]byte, error) {
	img, err := Render(size)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, fmt.Errorf("encode %dpx icon: %w", size, err)
	}
	return buf.Bytes(), nil
}

// roundedRectSDF is the signed distance from (x, y) to a square of half-size
// half and corner radius r centred on the origin (negative inside).
func roundedRectSDF(x, y, half, r float64) float64 {
	qx := math.Abs(x) - half + r
	qy := math.Abs(y) - half + r
	outside := math.Hypot(math.Max(qx, 0), math.Max(qy, 0))
	inside := math.Min(math.Max(qx, qy), 0)
	return outside + inside - r
}

// glyphGradient interpolates the 3-stop TUI gradient along the main arrow
// axis from tail (7, 29) to tip (28, 8).
func glyphGradient(gx, gy float64) color.NRGBA {
	const (
		x0, y0 = 7.0, 29.0
		dx, dy = 21.0, -21.0
		lenSq  = dx*dx + dy*dy
	)
	u := clamp01(((gx-x0)*dx + (gy-y0)*dy) / lenSq)
	if u <= 0.5 {
		return lerp(glyphStopTail, glyphStopMid, u*2.0)
	}
	return lerp(glyphStopMid, glyphStopHead, (u-0.5)*2.0)
}

// glyphSDFGrid is the signed distance in canvas units from glyph-grid point (gx, gy).
func glyphSDFGrid(gx, gy float64) float64 {
	best := math.Inf(1)
	for _, s := range glyph {
		best = math.Min(best, capsuleSDF(gx, gy, s))
	}
	return best * glyphScale
}

// capsuleSDF is the signed distance from (x, y) to a rounded stroke.
func capsuleSDF(x, y float64, s segment) float64 {
	dx, dy := s.x1-s.x0, s.y1-s.y0
	t := clamp01(((x-s.x0)*dx + (y-s.y0)*dy) / (dx*dx + dy*dy))
	return math.Hypot(x-(s.x0+t*dx), y-(s.y0+t*dy)) - s.r
}

// coverage converts a signed distance into pixel coverage over a one-pixel
// anti-aliasing ramp.
func coverage(sdf, unitsPerPixel float64) float64 {
	return clamp01(0.5 - sdf/unitsPerPixel)
}

func clamp01(v float64) float64 { return math.Max(0, math.Min(1, v)) }

func lerp(a, b color.NRGBA, t float64) color.NRGBA {
	mix := func(p, q uint8) uint8 { return uint8(math.Round(float64(p) + (float64(q)-float64(p))*t)) }
	return color.NRGBA{R: mix(a.R, b.R), G: mix(a.G, b.G), B: mix(a.B, b.B), A: 0xFF}
}
