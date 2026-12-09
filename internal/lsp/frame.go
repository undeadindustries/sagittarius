package lsp

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"
)

// LSP base-protocol framing (Content-Length headers followed by a JSON body).
//
// The framing is shared by the agent's diagnostics Client and the daemon's
// editor relay so both parse untrusted language-server output with the same
// bounded reader: header lines are limited by the bufio buffer, the header
// count is capped, and every body is checked against a caller-supplied
// maximum before any allocation happens.

const (
	contentLengthHeader = "Content-Length:"
	// maxFrameHeaderLines bounds how many header lines one frame may carry.
	// Real servers send one or two (Content-Length, optional Content-Type);
	// the cap stops a broken server from streaming headers forever.
	maxFrameHeaderLines = 32
)

// ErrFrameTooLarge reports a frame whose Content-Length exceeds the caller's
// maximum. The body is not read, so the stream is unusable afterwards.
var ErrFrameTooLarge = errors.New("lsp: frame exceeds maximum size")

// ErrFrameHeader reports a malformed or oversized header block.
var ErrFrameHeader = errors.New("lsp: malformed frame header")

// ReadFrame reads one Content-Length framed message body from r. Frames with
// a missing, zero, negative, or unparsable Content-Length carry no body and
// are skipped, matching the lenient behavior the diagnostics client has
// always had. A Content-Length above maxBytes returns ErrFrameTooLarge
// without allocating. io.EOF is returned only when the stream ends cleanly
// between frames.
func ReadFrame(r *bufio.Reader, maxBytes int) ([]byte, error) {
	for {
		length, err := readFrameHeader(r)
		if err != nil {
			return nil, err
		}
		if length <= 0 {
			continue
		}
		if length > maxBytes {
			return nil, fmt.Errorf("%w: %d > %d bytes", ErrFrameTooLarge, length, maxBytes)
		}
		body := make([]byte, length)
		if _, err := io.ReadFull(r, body); err != nil {
			return nil, fmt.Errorf("lsp: read frame body: %w", err)
		}
		return body, nil
	}
}

// readFrameHeader consumes one header block and returns the parsed
// Content-Length (0 when absent or invalid).
func readFrameHeader(r *bufio.Reader) (int, error) {
	length := 0
	for i := 0; ; i++ {
		if i >= maxFrameHeaderLines {
			return 0, fmt.Errorf("%w: more than %d header lines", ErrFrameHeader, maxFrameHeaderLines)
		}
		line, err := r.ReadSlice('\n')
		if err != nil {
			if errors.Is(err, bufio.ErrBufferFull) {
				return 0, fmt.Errorf("%w: header line too long", ErrFrameHeader)
			}
			if errors.Is(err, io.EOF) && i == 0 && len(line) == 0 {
				return 0, io.EOF
			}
			return 0, fmt.Errorf("lsp: read frame header: %w", err)
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			return length, nil
		}
		if v, ok := bytes.CutPrefix(line, []byte(contentLengthHeader)); ok {
			if n, convErr := strconv.Atoi(string(bytes.TrimSpace(v))); convErr == nil {
				length = n
			}
		}
	}
}

// WriteFrame writes body to w as a single Content-Length framed message. The
// header and body go out in one Write call so concurrent writers that share
// an io.Writer with its own locking cannot interleave a header with another
// message's body.
func WriteFrame(w io.Writer, body []byte) error {
	header := contentLengthHeader + " " + strconv.Itoa(len(body)) + "\r\n\r\n"
	buf := make([]byte, 0, len(header)+len(body))
	buf = append(buf, header...)
	buf = append(buf, body...)
	if _, err := w.Write(buf); err != nil {
		return fmt.Errorf("lsp: write frame: %w", err)
	}
	return nil
}
