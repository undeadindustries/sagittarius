package agent

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

func TestConsumeStreamSurfacesRetryNoticeAsInfo(t *testing.T) {
	t.Parallel()

	var logBuf bytes.Buffer
	r := &Runner{verboseLog: newVerboseLog(nopWriteCloser{&logBuf})}

	respCh := make(chan provider.StreamResponse, 3)
	respCh <- provider.StreamResponse{RetryNotice: "Connection to gemini dropped before a reply; retrying (1 of 2)."}
	respCh <- provider.StreamResponse{TextDelta: "hello"}
	respCh <- provider.StreamResponse{Done: true}
	close(respCh)

	out := make(chan ui.StreamEvent, 8)
	res, err := r.consumeStream(context.Background(), respCh, out, 0)
	if err != nil {
		t.Fatalf("consumeStream: %v", err)
	}
	close(out)

	if res.Text != "hello" {
		t.Fatalf("res.Text = %q, want hello", res.Text)
	}
	var gotInfo []string
	var gotText strings.Builder
	for ev := range out {
		switch ev.Type {
		case ui.StreamInfo:
			gotInfo = append(gotInfo, ev.Text)
		case ui.StreamTextDelta:
			gotText.WriteString(ev.Text)
		}
	}
	if len(gotInfo) != 1 || !strings.Contains(gotInfo[0], "retrying (1 of 2)") {
		t.Fatalf("StreamInfo events = %v, want retry notice", gotInfo)
	}
	if gotText.String() != "hello" {
		t.Fatalf("text events = %q, want hello", gotText.String())
	}
	if !strings.Contains(logBuf.String(), "retrying (1 of 2)") {
		t.Fatalf("verbose log missing retry notice: %q", logBuf.String())
	}
}
