package session_test

import (
	"os"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
)

func TestCompactionRoundTripAndMultipleMarkers(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	rec := session.NewRecorder(dir, "compact-sess-1", session.ProjectHash(dir), "main")

	// Turn 1 & Turn 2 (4 provider messages before compaction).
	rec.RecordUserMessage("turn 1 user")
	rec.RecordModelMessage("turn 1 model", nil)
	rec.RecordUserMessage("turn 2 user")
	rec.RecordModelMessage("turn 2 model", nil)

	// First compaction keeps the last 2 raw messages (Turn 2).
	rec.RecordCompaction("<state_snapshot>first</state_snapshot>", 2, "auto")

	// Turn 3 after first compaction.
	rec.RecordUserMessage("turn 3 user")
	rec.RecordModelMessage("turn 3 model", nil)

	// Second compaction supersedes the first, keeping only Turn 3 (2 messages).
	rec.RecordCompaction("<state_snapshot>second</state_snapshot>", 2, "manual")

	// Turn 4 recorded after the second compaction.
	rec.RecordUserMessage("turn 4 user")

	loaded, err := session.LoadSession(rec.FilePath())
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}

	// Raw transcript records remain intact for UI history, search, and ATIF export.
	if len(loaded.Messages) != 7 {
		t.Fatalf("raw Messages = %d, want 7 (full transcript intact)", len(loaded.Messages))
	}
	if loaded.LastCompaction == nil {
		t.Fatal("expected LastCompaction to be populated")
	}
	if loaded.LastCompaction.Summary != "<state_snapshot>second</state_snapshot>" {
		t.Fatalf("LastCompaction.Summary = %q", loaded.LastCompaction.Summary)
	}

	// Provider history uses the second compaction: [summary, ack, turn3_u, turn3_m, turn4_u].
	history := session.ConvertToProviderHistory(loaded)
	if len(history) != 5 {
		t.Fatalf("provider history len = %d, want 5; got %+v", len(history), history)
	}
	if !strings.Contains(history[0].Parts[0].Text, "<state_snapshot>second</state_snapshot>") {
		t.Fatalf("history[0] missing second summary: %q", history[0].Parts[0].Text)
	}
	if strings.Contains(history[0].Parts[0].Text, "<state_snapshot>first</state_snapshot>") {
		t.Fatalf("history[0] should not contain superseded first summary")
	}
	if history[1].Role != provider.RoleModel {
		t.Fatalf("history[1] role = %q, want model ack", history[1].Role)
	}
	if history[2].Parts[0].Text != "turn 3 user" ||
		history[3].Parts[0].Text != "turn 3 model" ||
		history[4].Parts[0].Text != "turn 4 user" {
		t.Fatalf("unexpected tail/post messages: %+v", history[2:])
	}

	// Fast metadata listing scan ignores $compact without error and still counts raw messages.
	infos, err := session.ListSessions(dir, "")
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(infos) != 1 || infos[0].MessageCount != 7 {
		t.Fatalf("ListSessions = %+v, want 1 session with 7 messages", infos)
	}
}

func TestCompactionSnapsForwardOverToolPairs(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	rec := session.NewRecorder(dir, "compact-tools-1", session.ProjectHash(dir), "main")

	// Turn 1: user -> model(functionCall) -> user(functionResponse) -> model(text) (4 messages)
	rec.RecordUserMessage("read main.go")
	rec.RecordModelMessage("", []provider.ToolCall{{ID: "c1", Name: "read_file", Args: map[string]any{"path": "main.go"}}})
	rec.RecordFunctionResponses([]provider.FunctionResponse{{CallID: "c1", Name: "read_file", Response: map[string]any{"output": "package main"}}})
	rec.RecordModelMessage("read it", nil)

	// Turn 2: user -> model (2 messages)
	rec.RecordUserMessage("now build it")
	rec.RecordModelMessage("built", nil)

	// Suppose Keep=4 lands on index 2 (the functionResponse of Turn 1).
	// ConvertToProviderHistory must snap forward to index 4 ("now build it") so
	// history never starts on an orphaned functionResponse or model turn.
	rec.RecordCompaction("<state_snapshot>snap</state_snapshot>", 4, "auto")

	loaded, err := session.LoadSession(rec.FilePath())
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	history := session.ConvertToProviderHistory(loaded)
	// Expect [summary, ack, "now build it", "built"] = 4 messages.
	if len(history) != 4 {
		t.Fatalf("history len = %d, want 4; got %+v", len(history), history)
	}
	if history[2].Parts[0].Text != "now build it" {
		t.Fatalf("expected snapped boundary at 'now build it', got %+v", history[2])
	}
}

func TestCompactionMalformedMarkerFallsBackAndRewindClearsMarker(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	rec := session.NewRecorder(dir, "compact-fallback-1", session.ProjectHash(dir), "main")
	rec.RecordUserMessage("msg 1")
	rec.RecordModelMessage("reply 1", nil)

	// Append a malformed $compact (keep exceeds available messages) and an unknown $-record.
	f, err := os.OpenFile(rec.FilePath(), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	_, err = f.WriteString("{\"$compact\":{\"timestamp\":\"2026-12-08T00:00:00Z\",\"summary\":\"s\",\"keep\":99,\"reason\":\"auto\"}}\n")
	if err != nil {
		t.Fatalf("WriteString: %v", err)
	}
	_, err = f.WriteString("{\"$futureUnknownKey\":{\"foo\":\"bar\"}}\n")
	if err != nil {
		t.Fatalf("WriteString unknown: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	loaded, err := session.LoadSession(rec.FilePath())
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	history := session.ConvertToProviderHistory(loaded)
	if len(history) != 2 || history[0].Parts[0].Text != "msg 1" {
		t.Fatalf("expected fallback to full replay of 2 messages, got %+v", history)
	}

	// Now write a valid compaction followed by a $rewindTo before it; rewind must clear it.
	rec.RecordUserMessage("msg 2")
	rec.RecordModelMessage("reply 2", nil)
	rec.RecordCompaction("<state_snapshot>valid</state_snapshot>", 2, "auto")

	loaded2, err := session.LoadSession(rec.FilePath())
	if err != nil {
		t.Fatalf("LoadSession 2: %v", err)
	}
	// Rewind to message index 2 ("msg 2"), which precedes the valid compaction at index 4.
	f2, err := os.OpenFile(rec.FilePath(), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("OpenFile 2: %v", err)
	}
	_, err = f2.WriteString("{\"$rewindTo\":\"" + loaded2.Messages[2].ID + "\"}\n")
	if err != nil {
		t.Fatalf("WriteString rewind: %v", err)
	}
	if err := f2.Close(); err != nil {
		t.Fatalf("Close 2: %v", err)
	}

	loaded3, err := session.LoadSession(rec.FilePath())
	if err != nil {
		t.Fatalf("LoadSession 3: %v", err)
	}
	if loaded3.LastCompaction != nil {
		t.Fatalf("expected rewind past compaction marker to clear LastCompaction, got %+v", loaded3.LastCompaction)
	}
	history3 := session.ConvertToProviderHistory(loaded3)
	if len(history3) != 2 || history3[0].Parts[0].Text != "msg 1" {
		t.Fatalf("expected rewound full history of 2 messages, got %+v", history3)
	}
}
