package session

import (
	"testing"

	"github.com/undeadindustries/sagittarius/internal/provider"
)

func seamUser(text string) MessageRecord {
	return MessageRecord{Type: MessageTypeUser, Content: []Part{{Text: text}}}
}

func seamModel(text string) MessageRecord {
	return MessageRecord{Type: MessageTypeModel, Content: []Part{{Text: text}}}
}

func seamCall(id, name string) MessageRecord {
	return MessageRecord{Type: MessageTypeModel, Content: []Part{{FunctionCall: &FunctionCallPart{ID: id, Name: name}}}}
}

func seamResponse(id, name string) MessageRecord {
	return MessageRecord{Type: MessageTypeUser, Content: []Part{{FunctionResponse: &FuncResponsePart{ID: id, Name: name, Response: map[string]any{"output": "ok"}}}}}
}

// TestConvertCompactedHistorySeam pins the tail/post seam rules: resumed
// history must never open on a model turn or orphaned tool result after the
// summary, and a kept tail ending in a tool call must be followed by its
// response. Unsatisfiable markers report ok=false so the caller replays the
// full transcript instead.
func TestConvertCompactedHistorySeam(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		messages []MessageRecord
		marker   CompactionMarker
		wantOK   bool
		// wantTexts lists the expected text of each non-summary message in
		// order; tool parts render as "call:<name>" / "resp:<name>".
		wantTexts []string
	}{
		{
			name: "summary only, post opens on user",
			messages: []MessageRecord{
				seamUser("old"), seamModel("old reply"),
				seamUser("new"), seamModel("new reply"),
			},
			marker:    CompactionMarker{Summary: "s", Keep: 0, MessageIndex: 2},
			wantOK:    true,
			wantTexts: []string{"new", "new reply"},
		},
		{
			name: "summary only, post opens on model snaps forward",
			messages: []MessageRecord{
				seamUser("old"),
				seamModel("dangling reply"), seamUser("next"), seamModel("next reply"),
			},
			marker:    CompactionMarker{Summary: "s", Keep: 0, MessageIndex: 1},
			wantOK:    true,
			wantTexts: []string{"next", "next reply"},
		},
		{
			name: "summary only, post opens on orphan response snaps forward",
			messages: []MessageRecord{
				seamUser("old"), seamCall("c1", "read_file"),
				seamResponse("c1", "read_file"), seamModel("done"), seamUser("next"),
			},
			marker:    CompactionMarker{Summary: "s", Keep: 0, MessageIndex: 2},
			wantOK:    true,
			wantTexts: []string{"next"},
		},
		{
			name: "summary only, post never reaches a user turn",
			messages: []MessageRecord{
				seamUser("old"), seamCall("c1", "read_file"),
				seamResponse("c1", "read_file"), seamModel("done"),
			},
			marker: CompactionMarker{Summary: "s", Keep: 0, MessageIndex: 2},
			wantOK: false,
		},
		{
			name: "no summary, empty snapped tail, post opens on model snaps forward",
			messages: []MessageRecord{
				seamUser("old"), seamModel("old reply"),
				seamModel("dangling"), seamUser("next"),
			},
			marker:    CompactionMarker{Keep: 1, MessageIndex: 2},
			wantOK:    true,
			wantTexts: []string{"next"},
		},
		{
			name: "no summary, kept tail joins post unchanged",
			messages: []MessageRecord{
				seamUser("old"),
				seamModel("reply"), seamUser("next"),
			},
			marker:    CompactionMarker{Keep: 1, MessageIndex: 1},
			wantOK:    true,
			wantTexts: []string{"old", "reply", "next"},
		},
		{
			name: "tail ends in call answered by post",
			messages: []MessageRecord{
				seamUser("read it"), seamCall("c1", "read_file"),
				seamResponse("c1", "read_file"), seamModel("done"),
			},
			marker:    CompactionMarker{Summary: "s", Keep: 2, MessageIndex: 2},
			wantOK:    true,
			wantTexts: []string{"read it", "call:read_file", "resp:read_file", "done"},
		},
		{
			name: "tail ends in call, post missing response",
			messages: []MessageRecord{
				seamUser("read it"), seamCall("c1", "read_file"),
				seamUser("new question"),
			},
			marker: CompactionMarker{Summary: "s", Keep: 2, MessageIndex: 2},
			wantOK: false,
		},
		{
			name: "tail ends in call, post answers a different call",
			messages: []MessageRecord{
				seamUser("read it"), seamCall("c1", "read_file"),
				seamResponse("c2", "read_file"),
			},
			marker: CompactionMarker{Summary: "s", Keep: 2, MessageIndex: 2},
			wantOK: false,
		},
		{
			name: "tail ends in call, post empty",
			messages: []MessageRecord{
				seamUser("read it"), seamCall("c1", "read_file"),
			},
			marker: CompactionMarker{Summary: "s", Keep: 2, MessageIndex: 2},
			wantOK: false,
		},
		{
			name: "tail ends in call, name match without ids",
			messages: []MessageRecord{
				seamUser("read it"), seamCall("", "read_file"),
				seamResponse("", "read_file"),
			},
			marker:    CompactionMarker{Summary: "s", Keep: 2, MessageIndex: 2},
			wantOK:    true,
			wantTexts: []string{"read it", "call:read_file", "resp:read_file"},
		},
		{
			name: "tail without calls, post opens on orphan response",
			messages: []MessageRecord{
				seamUser("hello"), seamModel("hi"),
				seamResponse("c9", "read_file"),
			},
			marker: CompactionMarker{Summary: "s", Keep: 2, MessageIndex: 2},
			wantOK: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			marker := tc.marker
			got, ok := convertCompactedHistory(tc.messages, &marker)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v (history %+v)", ok, tc.wantOK, got)
			}
			if !ok {
				if got != nil {
					t.Fatalf("history = %+v, want nil when ok=false", got)
				}
				return
			}
			if marker.Summary != "" {
				const summaryPrefixLen = 2 // [summary, ack]
				if len(got) < summaryPrefixLen {
					t.Fatalf("history len = %d, want summary prefix", len(got))
				}
				got = got[summaryPrefixLen:]
			}
			if len(got) != len(tc.wantTexts) {
				t.Fatalf("history len = %d, want %d: %+v", len(got), len(tc.wantTexts), got)
			}
			for i, m := range got {
				if label := seamLabel(m); label != tc.wantTexts[i] {
					t.Errorf("history[%d] = %q, want %q", i, label, tc.wantTexts[i])
				}
			}
		})
	}
}

// seamLabel renders the first part of m as a short comparable label.
func seamLabel(m provider.Message) string {
	if len(m.Parts) == 0 {
		return ""
	}
	p := m.Parts[0]
	switch {
	case p.FunctionCall != nil:
		return "call:" + p.FunctionCall.Name
	case p.FunctionResponse != nil:
		return "resp:" + p.FunctionResponse.Name
	default:
		return p.Text
	}
}
