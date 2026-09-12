package host

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestSocketPathFitsUnixLimit(t *testing.T) {
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	p, err := SocketPath("/home/rob/src/sagittarius", "sess-1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(p, ".sock") {
		t.Fatalf("path %q missing .sock", p)
	}
	if len(p) >= unixPathLimit {
		t.Fatalf("path length %d exceeds %d: %s", len(p), unixPathLimit, p)
	}
	if filepath.Ext(p) != ".sock" {
		t.Fatalf("ext = %q", filepath.Ext(p))
	}
}
