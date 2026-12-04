package atmention

import (
	"bytes"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/undeadindustries/sagittarius/internal/tools"
)

const (
	// perFileCap bounds a single injected file so one large file cannot dominate
	// the context window.
	perFileCap = 256 * 1024
	// combinedCap bounds the total injected across all "@" references in one turn.
	combinedCap = 512 * 1024
)

// errBinary marks a file that contains NUL bytes and is therefore unsuitable for
// inline injection.
var errBinary = errors.New("appears to be a binary file")

// capString bounds an already-in-memory block (a skill body) the same way
// readCapped bounds a file: min(perFileCap, budget) bytes, reporting
// truncation. The cut backs off to a rune boundary so the result stays valid
// UTF-8. budget is the remaining combined byte allowance.
func capString(s string, budget int) (string, bool) {
	limit := perFileCap
	if budget < limit {
		limit = budget
	}
	if limit <= 0 {
		return "", true
	}
	if len(s) <= limit {
		return s, false
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

// readCapped reads up to min(perFileCap, budget) bytes from abs via host. It
// reports truncation when the file is larger than the cap, and rejects files
// containing NUL bytes as binary. budget is the remaining combined byte
// allowance.
func readCapped(host tools.Host, abs string, budget int) (content string, truncated bool, err error) {
	if host == nil {
		host = tools.LocalHost{}
	}
	limit := perFileCap
	if budget < limit {
		limit = budget
	}
	if limit <= 0 {
		return "", true, nil
	}

	var data []byte
	if rr, ok := host.(tools.RangeReader); ok {
		data, err = rr.ReadFileRange(abs, 0, limit+1)
		if err != nil {
			return "", false, fmt.Errorf("read: %w", err)
		}
	} else {
		data, err = host.ReadFile(abs)
		if err != nil {
			return "", false, fmt.Errorf("read: %w", err)
		}
	}
	if len(data) > limit {
		data = data[:limit]
		truncated = true
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return "", false, errBinary
	}
	return string(data), truncated, nil
}
