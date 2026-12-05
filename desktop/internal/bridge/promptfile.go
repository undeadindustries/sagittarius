package bridge

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// MaxPromptFileBytes mirrors customprompt.MaxPromptBytes (64 KiB). The desktop
// module may not import internal packages, so the cap is duplicated here to
// fail fast in the UI; the daemon still enforces its own limit on save.
const MaxPromptFileBytes = 64 << 10

// PickedPromptFile is a system prompt file the user chose in the native
// chooser. Body is read on the desktop machine, so imports work the same for
// local and SSH-remote sessions (a daemon-side importPath would resolve on
// the remote host instead).
type PickedPromptFile struct {
	// Name is the file's base name without extension, a suggested prompt name.
	Name string `json:"name"`
	Body string `json:"body"`
}

// PickPromptFile opens the native file chooser for a Markdown or text file and
// returns its contents. A cancelled chooser returns a zero value and nil.
func (s *Service) PickPromptFile() (PickedPromptFile, error) {
	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host == nil {
		return PickedPromptFile{}, errors.New("host UI not initialized")
	}
	path, err := host.PickTextFile("Import System Prompt", "Import")
	if err != nil {
		return PickedPromptFile{}, fmt.Errorf("pick prompt file: %w", err)
	}
	if path == "" {
		return PickedPromptFile{}, nil
	}
	return ReadPromptFile(path)
}

// ReadPromptFile reads a prompt file with the same rules the daemon applies:
// a regular file, at most MaxPromptFileBytes, valid UTF-8, and not blank.
func ReadPromptFile(path string) (PickedPromptFile, error) {
	base := filepath.Base(path)
	f, err := os.Open(path)
	if err != nil {
		return PickedPromptFile{}, fmt.Errorf("open %s: %w", base, err)
	}
	defer func() { _ = f.Close() }() // read-only handle; close errors carry no data loss
	info, err := f.Stat()
	if err != nil {
		return PickedPromptFile{}, fmt.Errorf("stat %s: %w", base, err)
	}
	if !info.Mode().IsRegular() {
		return PickedPromptFile{}, fmt.Errorf("%s is not a regular file", base)
	}
	// Read one byte past the cap so a file that grew after Stat is still caught.
	raw, err := io.ReadAll(io.LimitReader(f, MaxPromptFileBytes+1))
	if err != nil {
		return PickedPromptFile{}, fmt.Errorf("read %s: %w", base, err)
	}
	if len(raw) > MaxPromptFileBytes {
		return PickedPromptFile{}, fmt.Errorf("%s exceeds the %d KiB prompt limit", base, MaxPromptFileBytes>>10)
	}
	if !utf8.Valid(raw) {
		return PickedPromptFile{}, fmt.Errorf("%s is not UTF-8 text", base)
	}
	body := string(raw)
	if strings.TrimSpace(body) == "" {
		return PickedPromptFile{}, fmt.Errorf("%s is empty", base)
	}
	return PickedPromptFile{Name: strings.TrimSuffix(base, filepath.Ext(base)), Body: body}, nil
}
