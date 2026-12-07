package session

import (
	"bufio"
	"errors"
	"io"
	"strings"
)

const (
	// sessionReadBufferBytes sizes the streaming reader used for JSONL files.
	sessionReadBufferBytes = 64 * 1024

	// sessionMaxLineBytes caps one JSONL record when loading or scanning a
	// session transcript. Inline base64 images make multi-megabyte lines normal;
	// this ceiling prevents a corrupted file from exhausting memory while
	// comfortably accommodating valid multimodal turns.
	sessionMaxLineBytes = 64 * 1024 * 1024
)

// errLineTooLong marks a single JSONL line that exceeded the caller's byte cap.
// Unlike bufio.Scanner's ErrTooLong, readBoundedLine drains the rest of the
// oversized line so callers that only need metadata or search matches can skip
// it and continue scanning subsequent records.
var errLineTooLong = errors.New("session: line exceeds size limit")

// readBoundedLine reads one newline-terminated line bounded by maxBytes.
// When a line exceeds maxBytes, the remainder of that line is discarded so the
// reader resumes cleanly at the next record boundary and errLineTooLong is
// returned. On EOF after a partial trailing line without a newline, the line
// and io.EOF are both returned.
func readBoundedLine(r *bufio.Reader, maxBytes int) (string, error) {
	var b strings.Builder
	for {
		chunk, err := r.ReadSlice('\n')
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) && !errors.Is(err, io.EOF) {
			return "", err
		}
		if b.Len()+len(chunk) > maxBytes {
			if errors.Is(err, bufio.ErrBufferFull) {
				if dErr := discardLine(r); dErr != nil {
					return "", dErr
				}
			}
			return "", errLineTooLong
		}
		b.Write(chunk)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			return strings.TrimSpace(b.String()), err
		}
		return strings.TrimSpace(b.String()), nil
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
