package remote

import (
	"fmt"
	"strings"
	"testing"
)

func TestParseRemoteBrowseTokensCapsDirsFirst(t *testing.T) {
	var b strings.Builder
	b.WriteString("H\x00/home/rob\x00P\x00/home/rob/huge\x00")
	// Emit 50 files before 3 directories (including late-alphabet names).
	for i := range 50 {
		fmt.Fprintf(&b, "F\x00a-file-%03d.txt\x00", i)
	}
	b.WriteString("D\x00zzz-dir\x00")
	b.WriteString("D\x00Alpha-Dir\x00")
	b.WriteString("D\x00mmm-dir\x00")

	got := parseRemoteBrowseTokens(b.String(), 10)
	if got.Home != "/home/rob" || got.Path != "/home/rob/huge" {
		t.Fatalf("header = (%q, %q), want (/home/rob, /home/rob/huge)", got.Home, got.Path)
	}
	if len(got.Entries) != 10 {
		t.Fatalf("len(Entries) = %d, want 10", len(got.Entries))
	}
	// First 3 entries must be all 3 directories in case-insensitive order.
	wantDirs := []string{"Alpha-Dir", "mmm-dir", "zzz-dir"}
	for i, want := range wantDirs {
		if !got.Entries[i].IsDir || got.Entries[i].Name != want {
			t.Fatalf("entry[%d] = %+v, want dir %q", i, got.Entries[i], want)
		}
	}
	for i := 3; i < len(got.Entries); i++ {
		if got.Entries[i].IsDir {
			t.Fatalf("entry[%d] unexpectedly IsDir: %+v", i, got.Entries[i])
		}
	}
}
