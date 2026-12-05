package toolhost

import (
	"path/filepath"
	"testing"
)

func TestIsProtectedHostWriteAliases(t *testing.T) {
	root := filepath.Join(string(filepath.Separator), "repo")
	tests := []struct {
		name  string
		rel   []string
		globs []string
		want  bool
	}{
		{"git config", []string{".git", "config"}, nil, true},
		{"upper-case hook", []string{".GIT", "hooks", "pre-commit"}, nil, true},
		{"trailing dot git dir", []string{".git.", "config"}, nil, true},
		{"stream on config", []string{".git", "config:evil"}, nil, true},
		{"glob matches folded case", []string{"Secrets", "Prod.env"}, []string{"secrets/*.env"}, true},
		{"git objects allowed", []string{".git", "objects", "ab"}, nil, false},
		{"source allowed", []string{"src", "main.go"}, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			abs := filepath.Join(append([]string{root}, tt.rel...)...)
			if got := isProtectedHostWrite(root, abs, tt.globs); got != tt.want {
				t.Fatalf("isProtectedHostWrite(%q) = %v, want %v", abs, got, tt.want)
			}
		})
	}
}
