package daemon

import "testing"

func TestIsAtMentionAtCursor(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		input  string
		cursor int
		want   bool
	}{
		{"slash command with file mention", "/goal @internal/agent/app", len("/goal @internal/agent/app"), true},
		{"slash command with skill mention", "/plan @skill:gol", len("/plan @skill:gol"), true},
		{"bare @ after slash", "/goal @", len("/goal @"), true},
		{"plain slash command without @", "/goal status", len("/goal status"), false},
		{"email address mid-token", "/goal user@example.com", len("/goal user@example.com"), false},
		{"diff hunk @@ ignored", "/ask @@", len("/ask @@"), false},
		{"cursor before @ token", "/goal @README.md", len("/goal"), false},
		{"zero cursor", "@README.md", 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := isAtMentionAtCursor(tc.input, tc.cursor); got != tc.want {
				t.Fatalf("isAtMentionAtCursor(%q, %d) = %v, want %v", tc.input, tc.cursor, got, tc.want)
			}
		})
	}
}
