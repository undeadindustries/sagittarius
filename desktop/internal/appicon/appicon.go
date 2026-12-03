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
	plateTop    = color.NRGBA{R: 0x5B, G: 0x3F, B: 0xD0, A: 0xFF}
	plateBottom = color.NRGBA{R: 0x1B, G: 0x14, B: 0x46, A: 0xFF}
	glyphInk    = color.NRGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 0xFF}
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
			plateCov := coverage(roundedRectSDF(x-canvasUnits/2, y-canvasUnits/2, half, plateRadius), unitsPerPixel)
			if plateCov == 0 {
				continue
			}
			t := (y - plateInset) / (canvasUnits - 2*plateInset)
			c := lerp(plateTop, plateBottom, clamp01(t))
			if g := coverage(glyphSDF(x, y), unitsPerPixel); g > 0 {
				c = lerp(c, glyphInk, g)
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

// glyphSDF is the signed distance from canvas point (x, y) to the glyph.
func glyphSDF(x, y float64) float64 {
	// Canvas -> glyph grid, centring the glyph bounding box on the canvas.
	gx := (x-canvasUnits/2)/glyphScale + glyphCenterX
	gy := (y-canvasUnits/2)/glyphScale + glyphCenterY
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
