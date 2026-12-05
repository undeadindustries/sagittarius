package winpty

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf16"
)

// decodeBlock splits an environment block back into entries, verifying the
// double-NUL terminator.
func decodeBlock(t *testing.T, block []uint16) []string {
	t.Helper()
	if len(block) < 2 || block[len(block)-1] != 0 || block[len(block)-2] != 0 {
		t.Fatalf("block %v lacks double NUL terminator", block)
	}
	body := string(utf16.Decode(block[:len(block)-2]))
	if body == "" {
		return nil
	}
	return strings.Split(body, "\x00")
}

func TestEnvBlock(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		env        []string
		systemRoot string
		want       []string
	}{
		{name: "nil inherits", env: nil, want: nil},
		{name: "empty still terminated", env: []string{}, want: nil},
		{name: "adds SYSTEMROOT", env: []string{"PATH=C:\\bin"}, systemRoot: `C:\Windows`, want: []string{`PATH=C:\bin`, `SYSTEMROOT=C:\Windows`}},
		{name: "keeps caller SYSTEMROOT", env: []string{"SystemRoot=D:\\Win"}, systemRoot: `C:\Windows`, want: []string{`SystemRoot=D:\Win`}},
		{name: "case-insensitive dedupe last wins", env: []string{"Path=a", "PATH=b"}, want: []string{"PATH=b"}},
		{name: "drive cwd entries kept", env: []string{`=C:=C:\src`, "X=1"}, want: []string{`=C:=C:\src`, "X=1"}},
		{name: "malformed dropped", env: []string{"NOEQUALS", "", "=", "Y=2"}, want: []string{"Y=2"}},
		{name: "embedded NUL dropped", env: []string{"A=x\x00B=y", "C=3"}, want: []string{"C=3"}},
		{name: "unicode preserved", env: []string{"NAME=Zoë 🚀"}, want: []string{"NAME=Zoë 🚀"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			block := envBlock(tt.env, tt.systemRoot)
			if tt.env == nil {
				if block != nil {
					t.Fatalf("envBlock(nil) = %v, want nil", block)
				}
				return
			}
			if got := decodeBlock(t, block); !slices.Equal(got, tt.want) {
				t.Fatalf("envBlock(%q) = %q, want %q", tt.env, got, tt.want)
			}
		})
	}
}
