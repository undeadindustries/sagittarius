package daemon

import (
	"testing"

	"github.com/undeadindustries/sagittarius/internal/slash"
)

func TestOperationAllowedMidTurn(t *testing.T) {
	ops := slash.NewRegistry().Operations()
	tests := []struct {
		name string
		path []string
		want bool
	}{
		{name: "stats parent is mid-turn safe", path: []string{"stats"}, want: true},
		{name: "goal status subcommand is safe", path: []string{"goal", "status"}, want: true},
		{name: "goal parent alone is not", path: []string{"goal"}, want: false},
		{name: "chat rename is gated", path: []string{"chat", "rename"}, want: false},
		{name: "case and spaces are ignored", path: []string{" Goal ", "PAUSE"}, want: true},
		{name: "clear is gated", path: []string{"clear"}, want: false},
		{name: "unknown command passes through", path: []string{"no-such-command"}, want: true},
		{name: "extra args after a safe path keep it safe", path: []string{"chat", "debug", "extra"}, want: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := operationAllowedMidTurn(ops, tc.path); got != tc.want {
				t.Fatalf("operationAllowedMidTurn(%q) = %v, want %v", tc.path, got, tc.want)
			}
		})
	}
}
