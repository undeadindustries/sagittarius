package daemon

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// recordTranscriptFixture writes a session JSONL through the real recorder
// and loads it back, so the tests exercise the on-disk shape the daemon reads.
func recordTranscriptFixture(t *testing.T, write func(r *session.Recorder)) []protocol.TranscriptEntry {
	t.Helper()
	dir := t.TempDir()
	rec := session.NewRecorder(dir, session.NewSessionID(), session.ProjectHash(dir), "main")
	write(rec)
	loaded, err := session.LoadSession(rec.FilePath())
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	return buildTranscriptFromRecord(loaded)
}

func TestBuildTranscriptFromRecordShapes(t *testing.T) {
	exit := 3
	hugeMatch := strings.Repeat("x", 40*1024)
	entries := recordTranscriptFixture(t, func(r *session.Recorder) {
		r.RecordUserParts([]provider.Part{
			{Text: "look at this"},
			{InlineData: &provider.InlineData{MIMEType: "image/png", Data: []byte{0x89, 'P', 'N', 'G'}}},
		})
		r.RecordUserMessage("/model gemini") // slash input: hidden
		r.RecordHarnessMessage("post-write checks failed")
		r.RecordModelMessage("running checks", []provider.ToolCall{
			{ID: "c1", Name: "run_shell_command", Args: map[string]any{"command": "make test\nmore"}},
			{ID: "c2", Name: "grep_search", Args: map[string]any{"pattern": "TODO"}},
			{ID: "c3", Name: "read_file", Args: map[string]any{"file_path": "a.go"}},
		}, &session.RoundTelemetry{Reasoning: "think first"})
		r.RecordFunctionResponses([]provider.FunctionResponse{
			{CallID: "c1", Name: "run_shell_command", Response: map[string]any{"output": "FAIL", "exit_code": 3}},
			{CallID: "c2", Name: "grep_search", Response: map[string]any{"matches": hugeMatch}},
		}, []session.ToolResultTelemetry{{ID: "c1", Name: "run_shell_command", Status: "error", ExitCode: &exit}})
		r.RecordModelMessage("done", nil)
	})

	want := []struct {
		role string
		text string
	}{
		{"user", "look at this"},
		{"assistant", "running checks"},
		{"tool", "run_shell_command"},
		{"tool", "grep_search"},
		{"tool", "read_file"},
		{"assistant", "done"},
	}
	if len(entries) != len(want) {
		t.Fatalf("got %d entries, want %d: %+v", len(entries), len(want), entries)
	}
	for i, w := range want {
		if entries[i].Role != w.role || entries[i].Text != w.text {
			t.Errorf("entry %d = (%q,%q), want (%q,%q)", i, entries[i].Role, entries[i].Text, w.role, w.text)
		}
	}

	t.Run("image count", func(t *testing.T) {
		if entries[0].ImageCount != 1 {
			t.Errorf("ImageCount = %d, want 1", entries[0].ImageCount)
		}
	})
	t.Run("reasoning", func(t *testing.T) {
		if entries[1].Reasoning != "think first" {
			t.Errorf("Reasoning = %q", entries[1].Reasoning)
		}
	})
	t.Run("shell error with exit code", func(t *testing.T) {
		tool := entries[2].Tool
		if tool == nil || tool.Status != toolStatusError || tool.ExitCode == nil || *tool.ExitCode != 3 {
			t.Fatalf("shell tool = %+v", tool)
		}
		if tool.Summary != "make test …" {
			t.Errorf("Summary = %q", tool.Summary)
		}
	})
	t.Run("preview cap", func(t *testing.T) {
		tool := entries[3].Tool
		if tool == nil || !tool.Truncated || tool.Status != toolStatusDone {
			t.Fatalf("grep tool = %+v", tool)
		}
		if len(tool.ResultPreview) > maxHistoricalToolPreviewBytes+len(previewTruncatedSuffix) {
			t.Errorf("preview %d bytes exceeds cap", len(tool.ResultPreview))
		}
	})
	t.Run("missing result", func(t *testing.T) {
		tool := entries[4].Tool
		if tool == nil || tool.Status != toolStatusError || tool.ResultPreview != noToolResultText {
			t.Fatalf("read tool = %+v", tool)
		}
	})
}

func TestTranscriptPagingCoversEveryEntryOnce(t *testing.T) {
	const turns = 250
	entries := recordTranscriptFixture(t, func(r *session.Recorder) {
		for i := range turns {
			r.RecordUserMessage(fmt.Sprintf("question %d", i))
			r.RecordModelMessage(fmt.Sprintf("answer %d <&>", i), nil)
		}
	})
	if len(entries) != 2*turns {
		t.Fatalf("got %d entries, want %d", len(entries), 2*turns)
	}
	page := newTranscriptPage(entries)

	tests := []struct {
		name  string
		limit int
		max   int
	}{
		{"default limit", 0, protocol.MaxTranscriptPageBytes},
		{"small limit", 7, protocol.MaxTranscriptPageBytes},
		{"over max limit", 10_000, protocol.MaxTranscriptPageBytes},
		{"byte bound", 0, 400},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var rebuilt []protocol.TranscriptEntry
			before := len(entries)
			for before > 0 {
				got, start := page.sliceBefore(before, tc.limit, tc.max)
				if len(got) == 0 || start != before-len(got) {
					t.Fatalf("stalled: before=%d start=%d len=%d", before, start, len(got))
				}
				if len(got) > clampPageLimit(tc.limit) {
					t.Fatalf("page of %d exceeds limit", len(got))
				}
				if size := marshaledSize(t, got); len(got) > 1 && size > tc.max+len(got)+2 {
					t.Fatalf("page of %d bytes exceeds %d", size, tc.max)
				}
				rebuilt = append(append([]protocol.TranscriptEntry{}, got...), rebuilt...)
				before = start
			}
			if len(rebuilt) != len(entries) {
				t.Fatalf("rebuilt %d entries, want %d", len(rebuilt), len(entries))
			}
			for i := range entries {
				if rebuilt[i].Text != entries[i].Text {
					t.Fatalf("entry %d = %q, want %q", i, rebuilt[i].Text, entries[i].Text)
				}
			}
		})
	}
}

func TestFitEntryShrinksOversizedText(t *testing.T) {
	tests := []struct {
		name string
		text string
	}{
		{"plain", strings.Repeat("a", 3<<20)},
		{"escape heavy", strings.Repeat("<&>", 1<<20)},
		{"multibyte", strings.Repeat("é", 2<<20)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e, size := fitEntry(protocol.TranscriptEntry{Role: "assistant", Text: tc.text}, protocol.MaxTranscriptPageBytes)
			if size > protocol.MaxTranscriptPageBytes {
				t.Fatalf("size %d exceeds %d", size, protocol.MaxTranscriptPageBytes)
			}
			if !strings.HasSuffix(e.Text, displayTruncatedSuffix) {
				t.Errorf("missing truncation suffix")
			}
			if !utf8.ValidString(e.Text) {
				t.Errorf("truncation split a rune")
			}
		})
	}
}

func marshaledSize(t *testing.T, v any) int {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return len(b)
}
