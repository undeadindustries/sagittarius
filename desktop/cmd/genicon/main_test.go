package main

import (
	"path/filepath"
	"testing"
)

func TestRunValidatesArguments(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tests := []struct {
		name               string
		icns, ico, pngPath string
		size               int
		wantErr            bool
	}{
		{name: "nothing", wantErr: true},
		{name: "png without size", pngPath: filepath.Join(dir, "a.png"), wantErr: true},
		{name: "wrong ext", ico: filepath.Join(dir, "a.png"), wantErr: true},
		{name: "png ok", pngPath: filepath.Join(dir, "b.png"), size: 64},
		{name: "ico ok", ico: filepath.Join(dir, "c.ico")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := run(tc.icns, tc.ico, tc.pngPath, tc.size)
			if (err != nil) != tc.wantErr {
				t.Fatalf("run err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}
