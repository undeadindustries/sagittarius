package session_test

import (
	"strings"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/session"
)

func TestFormatSessionList_ShortAndStandardIDs(t *testing.T) {
	t.Parallel()

	ts := time.Now().UTC().Format(time.RFC3339)
	cases := []struct {
		name        string
		id          string
		wantBracket string
		isCurrent   bool
	}{
		{
			name:        "empty session ID (len 0)",
			id:          "",
			wantBracket: "[]",
		},
		{
			name:        "single-char session ID (len 1)",
			id:          "x",
			wantBracket: "[x]",
		},
		{
			name:        "pinned short session ID (len 4)",
			id:          "run1",
			wantBracket: "[run1]",
			isCurrent:   true,
		},
		{
			name:        "exact prefix length session ID (len 8)",
			id:          "12345678",
			wantBracket: "[12345678]",
		},
		{
			name:        "UUID session ID (len 36)",
			id:          "550e8400-e29b-41d4-a716-446655440000",
			wantBracket: "[550e8400]",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := session.FormatSessionList([]session.SessionInfo{{
				Index:            1,
				ID:               tc.id,
				DisplayName:      "Test session",
				LastUpdated:      ts,
				IsCurrentSession: tc.isCurrent,
			}})
			if !strings.Contains(got, tc.wantBracket) {
				t.Fatalf("FormatSessionList(%q) = %q, want substring %q", tc.id, got, tc.wantBracket)
			}
			if tc.isCurrent && !strings.Contains(got, ", current)") {
				t.Fatalf("FormatSessionList(%q) missing current marker: %q", tc.id, got)
			}
		})
	}

	t.Run("empty list", func(t *testing.T) {
		t.Parallel()
		got := session.FormatSessionList(nil)
		if got != "No previous sessions found for this project." {
			t.Fatalf("FormatSessionList(nil) = %q", got)
		}
	})
}
