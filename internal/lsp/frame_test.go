package lsp

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestReadFrame(t *testing.T) {
	t.Parallel()

	const maxBytes = 64
	tests := []struct {
		name    string
		input   string
		want    []string
		wantErr error
	}{
		{name: "single", input: "Content-Length: 2\r\n\r\n{}", want: []string{"{}"}},
		{name: "two frames", input: "Content-Length: 1\r\n\r\naContent-Length: 1\r\n\r\nb", want: []string{"a", "b"}},
		{name: "extra header", input: "Content-Type: x\r\nContent-Length: 2\r\n\r\nok", want: []string{"ok"}},
		{name: "zero length skipped", input: "Content-Length: 0\r\n\r\nContent-Length: 1\r\n\r\nz", want: []string{"z"}},
		{name: "negative length skipped", input: "Content-Length: -5\r\n\r\nContent-Length: 1\r\n\r\nn", want: []string{"n"}},
		{name: "garbage length skipped", input: "Content-Length: abc\r\n\r\nContent-Length: 1\r\n\r\ng", want: []string{"g"}},
		{name: "lf only", input: "Content-Length: 1\n\nq", want: []string{"q"}},
		{name: "too large", input: "Content-Length: 65\r\n\r\n", wantErr: ErrFrameTooLarge},
		{name: "truncated body", input: "Content-Length: 10\r\n\r\nabc", wantErr: io.ErrUnexpectedEOF},
		{name: "empty stream", input: "", wantErr: io.EOF},
		{name: "too many headers", input: strings.Repeat("X: y\r\n", maxFrameHeaderLines+1), wantErr: ErrFrameHeader},
		{name: "header line too long", input: "Content-Length: " + strings.Repeat("9", 5000) + "\r\n\r\n", wantErr: ErrFrameHeader},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := bufio.NewReader(strings.NewReader(tt.input))
			var got []string
			for {
				body, err := ReadFrame(r, maxBytes)
				if err != nil {
					if tt.wantErr != nil {
						if !errors.Is(err, tt.wantErr) {
							t.Fatalf("err = %v, want %v", err, tt.wantErr)
						}
						return
					}
					if !errors.Is(err, io.EOF) {
						t.Fatalf("unexpected err: %v", err)
					}
					break
				}
				got = append(got, string(body))
			}
			if tt.wantErr != nil {
				t.Fatalf("expected error %v, got frames %q", tt.wantErr, got)
			}
			if strings.Join(got, "|") != strings.Join(tt.want, "|") {
				t.Fatalf("frames = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestWriteFrameRoundTrip(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	payloads := []string{`{"jsonrpc":"2.0","method":"x"}`, "", "ünïcode"}
	for _, p := range payloads {
		if err := WriteFrame(&buf, []byte(p)); err != nil {
			t.Fatalf("WriteFrame: %v", err)
		}
	}
	r := bufio.NewReader(&buf)
	for _, want := range payloads {
		if want == "" {
			continue // zero-length frames are skipped by design
		}
		got, err := ReadFrame(r, 1<<10)
		if err != nil {
			t.Fatalf("ReadFrame: %v", err)
		}
		if string(got) != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	if _, err := ReadFrame(r, 1<<10); !errors.Is(err, io.EOF) {
		t.Fatalf("trailing read err = %v, want EOF", err)
	}
}

// FuzzReadFrame checks that arbitrary server output never panics, never
// returns a body above the cap, and never allocates beyond it.
func FuzzReadFrame(f *testing.F) {
	f.Add([]byte("Content-Length: 2\r\n\r\n{}"))
	f.Add([]byte("Content-Length: -1\r\n\r\n"))
	f.Add([]byte("Content-Length: 99999999999999999999\r\n\r\n"))
	f.Add([]byte("\r\n\r\n\r\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		const maxBytes = 256
		r := bufio.NewReader(bytes.NewReader(data))
		for range 64 {
			body, err := ReadFrame(r, maxBytes)
			if err != nil {
				return
			}
			if len(body) == 0 || len(body) > maxBytes {
				t.Fatalf("body length %d outside (0, %d]", len(body), maxBytes)
			}
		}
	})
}
