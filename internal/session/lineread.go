package session

import (
	"bufio"
	"bytes"
	"errors"
	"io"
)

const (
	// sessionReadBufferBytes sizes the streaming reader used for JSONL files.
	sessionReadBufferBytes = 64 * 1024

	// maxRetainedSessionScratchCap caps the reusable line scratch buffer kept
	// across reads so rare multi-megabyte multimodal turns do not pin RAM.
	maxRetainedSessionScratchCap = 256 * 1024

	// sessionMaxLineBytes caps one JSONL record when loading or scanning a
	// session transcript. Inline base64 images make multi-megabyte lines normal;
	// this ceiling prevents a corrupted file from exhausting memory while
	// comfortably accommodating valid multimodal turns.
	sessionMaxLineBytes = 64 * 1024 * 1024
)

// errLineTooLong marks a single JSONL line that exceeded the caller's byte cap.
// Unlike bufio.Scanner's ErrTooLong, readBoundedLineSlice drains the rest of
// the oversized line so callers that only need metadata or search matches can
// skip it and continue scanning subsequent records.
var errLineTooLong = errors.New("session: line exceeds size limit")

// readBoundedLineSlice reads one newline-terminated line bounded by maxBytes.
// Lines fitting within r's internal buffer (<= 64 KiB) take the zero-copy
// ReadSlice fast path and return a trimmed borrowed slice valid until the next
// read on r. Larger lines spill into *scratch, which callers reuse across
// iterations. When a line exceeds maxBytes, the remainder of that line is
// discarded so the reader resumes cleanly at the next record boundary and
// errLineTooLong is returned. On EOF after a partial trailing line without a
// newline, both the line and io.EOF are returned.
func readBoundedLineSlice(r *bufio.Reader, scratch *[]byte, maxBytes int) ([]byte, error) {
	if cap(*scratch) > maxRetainedSessionScratchCap {
		*scratch = nil
	}

	frag, err := r.ReadSlice('\n')
	if !errors.Is(err, bufio.ErrBufferFull) {
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if len(frag) > maxBytes {
			return nil, errLineTooLong
		}
		return bytes.TrimSpace(frag), err
	}

	if len(frag) > maxBytes {
		if dErr := discardLine(r); dErr != nil {
			return nil, dErr
		}
		return nil, errLineTooLong
	}

	buf := (*scratch)[:0]
	buf = append(buf, frag...)
	for {
		frag, err = r.ReadSlice('\n')
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) && !errors.Is(err, io.EOF) {
			*scratch = buf
			return nil, err
		}
		if len(buf)+len(frag) > maxBytes {
			*scratch = buf
			if errors.Is(err, bufio.ErrBufferFull) {
				if dErr := discardLine(r); dErr != nil {
					return nil, dErr
				}
			}
			return nil, errLineTooLong
		}
		buf = append(buf, frag...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			*scratch = buf
			return bytes.TrimSpace(buf), err
		}
	}
}

// discardLine consumes bytes up to and including the next newline so the reader
// resumes at a record boundary. Returns any non-EOF read error.
func discardLine(r *bufio.Reader) error {
	for {
		_, err := r.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err == nil || errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
}
