package bridge_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/desktop/internal/bridge"
)

func TestReadPromptFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		return p
	}
	tests := []struct {
		name     string
		path     string
		wantName string
		wantErr  string
	}{
		{name: "markdown ok", path: write("reviewer.md", []byte("Be terse.\n")), wantName: "reviewer"},
		{name: "at limit", path: write("big.txt", []byte(strings.Repeat("x", bridge.MaxPromptFileBytes))), wantName: "big"},
		{name: "over limit", path: write("huge.md", []byte(strings.Repeat("x", bridge.MaxPromptFileBytes+1))), wantErr: "exceeds"},
		{name: "blank", path: write("blank.md", []byte(" \n\t")), wantErr: "empty"},
		{name: "binary", path: write("bin.md", []byte{0xff, 0xfe, 0x00}), wantErr: "UTF-8"},
		{name: "directory", path: dir, wantErr: "not a regular file"},
		{name: "missing", path: filepath.Join(dir, "nope.md"), wantErr: "open nope.md"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := bridge.ReadPromptFile(tc.path)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if got.Name != tc.wantName || got.Body == "" {
				t.Fatalf("got name=%q bodyLen=%d, want name=%q", got.Name, len(got.Body), tc.wantName)
			}
		})
	}
}

type textPickerHost struct {
	mockHost
	path string
}

func (p *textPickerHost) PickTextFile(_, _ string) (string, error) { return p.path, nil }

func TestPickPromptFileCancelledReturnsZero(t *testing.T) {
	t.Parallel()
	s := bridge.New(bridge.LaunchFlags{}, "test")
	bridge.BindShell(s).AttachHost(&textPickerHost{})
	got, err := s.PickPromptFile()
	if err != nil || got != (bridge.PickedPromptFile{}) {
		t.Fatalf("cancelled pick = %+v, %v; want zero, nil", got, err)
	}
}
