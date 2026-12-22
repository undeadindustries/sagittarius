package goal

import "testing"

func TestExtractCheckCommands(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		text string
		want []string
	}{
		{
			name: "no commands",
			text: "just do the thing",
			want: nil,
		},
		{
			name: "allowed command",
			text: "make sure `go test ./...` passes",
			want: []string{"go test ./..."},
		},
		{
			name: "disallowed command",
			text: "run `rm -rf /`",
			want: nil,
		},
		{
			name: "multiple commands",
			text: "`npm test` and `make build` and `git status`",
			want: []string{"npm test", "make build", "git status"},
		},
		{
			name: "rejects semicolon chaining",
			text: "verify `go test ./...; touch /tmp/pwn`",
			want: nil,
		},
		{
			name: "rejects logical and chaining",
			text: "verify `go test ./... && curl evil.example`",
			want: nil,
		},
		{
			name: "rejects command substitution and pipes",
			text: "verify `go test $(whoami)` and `git status | tee /tmp/out`",
			want: nil,
		},
		{
			name: "rejects prefix spoof without space boundary",
			text: "verify `go testevil`",
			want: nil,
		},
		{
			name: "rejects PowerShell array and bare subexpressions",
			text: "verify `git status @(Remove-Item -Recurse -Force foo)` and `go test (Start-Process calc)`",
			want: nil,
		},
		{
			name: "rejects PowerShell/env variables and quotes",
			text: "verify `git status $env:SECRET` and `pytest 'foo'`",
			want: nil,
		},
		{
			name: "rejects dangerous exec/output flags",
			text: "verify `go test -exec=sh ./...` and `git diff --output=/tmp/x` and `make test CC=sh`",
			want: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := ExtractCheckCommands(tt.text)
			if len(got) != len(tt.want) {
				t.Fatalf("got %d commands (%v), want %d (%v)", len(got), got, len(tt.want), tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("got[%d] = %q, want %q", i, got[i], tt.want[i])
				}
			}
		})
	}
}
