package promptimg

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"testing"
)

func TestSniffAndValidate(t *testing.T) {
	t.Parallel()

	img := image.NewRGBA(image.Rect(0, 0, 16, 10))
	img.Set(0, 0, color.RGBA{R: 255, G: 128, B: 64, A: 255})

	var pngBuf, jpgBuf, gifBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	if err := jpeg.Encode(&jpgBuf, img, nil); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	if err := gif.Encode(&gifBuf, img, nil); err != nil {
		t.Fatalf("gif.Encode: %v", err)
	}

	// Minimal RIFF/WEBP VP8X header with width=256 (0xFF + 1) and height=512 (0x1FF + 1).
	webpVP8X := make([]byte, 30)
	copy(webpVP8X[0:4], "RIFF")
	copy(webpVP8X[8:12], "WEBP")
	copy(webpVP8X[12:16], "VP8X")
	// width-1 = 255 -> 0xFF, 0x00, 0x00
	webpVP8X[24], webpVP8X[25], webpVP8X[26] = 0xFF, 0x00, 0x00
	// height-1 = 511 -> 0xFF, 0x01, 0x00
	webpVP8X[27], webpVP8X[28], webpVP8X[29] = 0xFF, 0x01, 0x00

	// Minimal 25-byte RIFF/WEBP VP8L header (width=32, height=16).
	webpVP8L := make([]byte, 25)
	copy(webpVP8L[0:4], "RIFF")
	copy(webpVP8L[8:12], "WEBP")
	copy(webpVP8L[12:16], "VP8L")
	webpVP8L[20] = 0x2F
	// bits: (w-1)=31 (0x1F) | ((h-1)=15 << 14 = 0x3C000) => 0x0003C01F little-endian
	webpVP8L[21], webpVP8L[22], webpVP8L[23], webpVP8L[24] = 0x1F, 0xC0, 0x03, 0x00

	cases := []struct {
		name     string
		declared string
		data     []byte
		wantMIME string
		wantW    int
		wantH    int
		wantErr  bool
	}{
		{name: "png valid", declared: "image/png", data: pngBuf.Bytes(), wantMIME: MIMEPNG, wantW: 16, wantH: 10},
		{name: "png undeclared mime", declared: "", data: pngBuf.Bytes(), wantMIME: MIMEPNG, wantW: 16, wantH: 10},
		{name: "jpeg alias", declared: "image/jpg", data: jpgBuf.Bytes(), wantMIME: MIMEJPEG, wantW: 16, wantH: 10},
		{name: "gif valid", declared: "image/gif", data: gifBuf.Bytes(), wantMIME: MIMEGIF, wantW: 16, wantH: 10},
		{name: "webp vp8x carry boundary", declared: "image/webp", data: webpVP8X, wantMIME: MIMEWebP, wantW: 256, wantH: 512},
		{name: "webp vp8l 25-byte header", declared: "image/webp", data: webpVP8L, wantMIME: MIMEWebP, wantW: 32, wantH: 16},
		{name: "truncated jpeg magic stub rejected", declared: "image/jpeg", data: []byte{0xff, 0xd8, 0xff, 0xe0}, wantErr: true},
		{name: "truncated png magic stub rejected", declared: "image/png", data: []byte("\x89PNG\r\n\x1a\n"), wantErr: true},
		{name: "spoofed png as text", declared: "image/png", data: []byte("not a png"), wantErr: true},
		{name: "mime mismatch", declared: "image/jpeg", data: pngBuf.Bytes(), wantErr: true},
		{name: "empty", declared: "image/png", data: nil, wantErr: true},
		{name: "oversized", declared: "image/png", data: append(pngBuf.Bytes(), make([]byte, DefaultMaxBytes)...), wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mime, w, h, err := SniffAndValidate(tc.declared, tc.data)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got mime=%q %dx%d", mime, w, h)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if mime != tc.wantMIME || w != tc.wantW || h != tc.wantH {
				t.Fatalf("got (%q, %d, %d), want (%q, %d, %d)", mime, w, h, tc.wantMIME, tc.wantW, tc.wantH)
			}
		})
	}
}

func TestIsImageExtension(t *testing.T) {
	t.Parallel()
	for path, want := range map[string]bool{
		"shot.png":     true,
		"SHOT.PNG":     true,
		"a/b/c.jpg":    true,
		"a/b/c.jpeg":   true,
		"a/b/c.webp":   true,
		"a/b/c.gif":    true,
		"main.go":      false,
		"README.md":    false,
		"archive.tar":  false,
		"document.pdf": false,
	} {
		if got := IsImageExtension(path); got != want {
			t.Errorf("IsImageExtension(%q) = %v, want %v", path, got, want)
		}
	}
}
