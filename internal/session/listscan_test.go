package session_test

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/session"
)

// appendRaw appends one raw JSONL line to path.
func appendRaw(t *testing.T, path, line string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open for append: %v", err)
	}
	defer func() { _ = f.Close() }()
	if _, err := fmt.Fprintln(f, line); err != nil {
		t.Fatalf("append: %v", err)
	}
}

// TestListSessionsNarrowScan pins the listing scan's behaviour now that it
// decodes only routing keys: counts, titles, $set summaries, and a $rewindTo
// that drops the first user message must all match the full LoadSession view.
func TestListSessionsNarrowScan(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		build     func(t *testing.T, rec *session.Recorder)
		wantCount int
		wantFirst string
		wantName  string
	}{
		{
			name: "large content after first user is counted not decoded",
			build: func(t *testing.T, rec *session.Recorder) {
				rec.RecordUserMessage("title prompt")
				big := strings.Repeat("x", 2<<20)
				for range 5 {
					rec.RecordModelMessage(big, nil)
					rec.RecordUserMessage("follow up " + big[:16])
				}
			},
			wantCount: 11,
			wantFirst: "title prompt",
			wantName:  "title prompt",
		},
		{
			name: "rewind dropping first user promotes later title",
			build: func(t *testing.T, rec *session.Recorder) {
				rec.RecordUserMessage("discarded prompt")
				full, err := session.LoadSession(rec.FilePath())
				if err != nil {
					t.Fatalf("LoadSession: %v", err)
				}
				appendRaw(t, rec.FilePath(), fmt.Sprintf(`{"$rewindTo":%q}`, full.Messages[0].ID))
				rec.RecordUserMessage("kept prompt")
				rec.RecordModelMessage("reply", nil)
			},
			wantCount: 2,
			wantFirst: "kept prompt",
			wantName:  "kept prompt",
		},
		{
			name: "set summary overrides display name",
			build: func(t *testing.T, rec *session.Recorder) {
				rec.RecordUserMessage("raw prompt")
				rec.RecordModelMessage("reply", nil)
				appendRaw(t, rec.FilePath(), `{"$set":{"summary":"Named chat"}}`)
			},
			wantCount: 2,
			wantFirst: "raw prompt",
			wantName:  "Named chat",
		},
		{
			name: "malformed line is skipped",
			build: func(t *testing.T, rec *session.Recorder) {
				rec.RecordUserMessage("ok prompt")
				appendRaw(t, rec.FilePath(), `{"id":"torn","type":"gemini","content":[{"text":`)
				rec.RecordModelMessage("reply", nil)
			},
			wantCount: 2,
			wantFirst: "ok prompt",
			wantName:  "ok prompt",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			rec := session.NewRecorder(dir, "scan-"+strings.ReplaceAll(tc.name, " ", "-"), session.ProjectHash(dir), "main")
			tc.build(t, rec)

			infos, err := session.ListSessions(dir, "")
			if err != nil {
				t.Fatalf("ListSessions: %v", err)
			}
			if len(infos) != 1 {
				t.Fatalf("expected 1 session, got %d", len(infos))
			}
			got := infos[0]
			if got.MessageCount != tc.wantCount {
				t.Errorf("MessageCount = %d, want %d", got.MessageCount, tc.wantCount)
			}
			if got.FirstUserMessage != tc.wantFirst {
				t.Errorf("FirstUserMessage = %q, want %q", got.FirstUserMessage, tc.wantFirst)
			}
			if got.DisplayName != tc.wantName {
				t.Errorf("DisplayName = %q, want %q", got.DisplayName, tc.wantName)
			}
		})
	}
}
