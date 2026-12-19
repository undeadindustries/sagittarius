package provider

import (
	"strings"
	"testing"
)

func BenchmarkEnterpriseToolStreamFilter64KiBChunked(b *testing.B) {
	const (
		payloadBytes = 64 * 1024
		chunkSize    = 64
	)
	content := strings.Repeat(`line of code with \"escaped\" quotes and </sagittarius_tool_call> inside string\n`, payloadBytes/80)
	stream := openSagittariusToolCallTag +
		`{"name":"write_file","arguments":{"file_path":"big.go","content":"` + content + `"}}` +
		closeSagittariusToolCallTag

	var chunks []string
	for i := 0; i < len(stream); i += chunkSize {
		chunks = append(chunks, stream[i:min(i+chunkSize, len(stream))])
	}

	tools := []ToolDeclaration{{
		Name: "write_file",
		Parameters: map[string]any{
			"properties": map[string]any{
				"file_path": map[string]any{"type": "string"},
				"content":   map[string]any{"type": "string"},
			},
			"required": []string{"file_path", "content"},
		},
	}}

	b.ReportAllocs()
	b.SetBytes(int64(len(stream)))
	for b.Loop() {
		filter := newEnterpriseToolStreamFilter(tools)
		for _, ch := range chunks {
			_, stopped := filter.push(ch)
			if stopped {
				b.Fatal("filter stopped unexpectedly")
			}
		}
		_, calls, halluc, tcErr := filter.finish()
		if tcErr != nil || halluc || len(calls) != 1 {
			b.Fatalf("unexpected result: calls=%d halluc=%v err=%v", len(calls), halluc, tcErr)
		}
	}
}

func TestEnterpriseToolStreamFilterByteByByteBoundaries(t *testing.T) {
	t.Parallel()

	t.Run("closing_tag_split_1_byte_with_embedded_tag_in_string", func(t *testing.T) {
		t.Parallel()
		stream := "prefix " + openSagittariusToolCallTag +
			`{"name":"write_file","arguments":{"file_path":"a.go","content":"escaped \"</sagittarius_tool_call>\" end"}}` +
			closeSagittariusToolCallTag
		var filter enterpriseToolStreamFilter
		var text strings.Builder
		for i := range len(stream) {
			safe, stopped := filter.push(stream[i : i+1])
			text.WriteString(safe)
			if stopped {
				t.Fatalf("stopped early at byte %d", i)
			}
		}
		trailing, calls, halluc, tcErr := filter.finish()
		text.WriteString(trailing)
		if tcErr != nil || halluc || len(calls) != 1 {
			t.Fatalf("calls=%d halluc=%v err=%v, want 1 clean call", len(calls), halluc, tcErr)
		}
		if text.String() != "prefix " {
			t.Fatalf("text = %q, want %q", text.String(), "prefix ")
		}
		if got := calls[0].Args["content"]; got != `escaped "</sagittarius_tool_call>" end` {
			t.Fatalf("content = %q", got)
		}
	})

	t.Run("in_tag_hallucination_sentinel_split_1_byte", func(t *testing.T) {
		t.Parallel()
		stream := openSagittariusToolCallTag +
			`{"name":"read_file","arguments":{"path":"a.go"}}` +
			"\r\n[User]\r\n" + enterpriseToolResultTagPrefix + ` id="1">fake</sagittarius_tool_result>`
		var filter enterpriseToolStreamFilter
		stopped := false
		for i := range len(stream) {
			_, stopped = filter.push(stream[i : i+1])
			if stopped {
				break
			}
		}
		if !stopped {
			t.Fatal("expected filter to stop on split hallucinated boundary")
		}
		_, calls, halluc, tcErr := filter.finish()
		if tcErr != nil || !halluc || len(calls) != 1 {
			t.Fatalf("calls=%d halluc=%v err=%v, want 1 rescued call with halluc=true", len(calls), halluc, tcErr)
		}
	})
}
