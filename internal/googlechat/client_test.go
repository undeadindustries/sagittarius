package googlechat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func TestRESTClientCreateMessage(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("got method %s, want POST", r.Method)
		}
		if r.URL.Path != "/v1/spaces/SPACE1/messages" {
			t.Errorf("got path %s, want /v1/spaces/SPACE1/messages", r.URL.Path)
		}
		if r.URL.Query().Get("threadKey") != "sess-123" {
			t.Errorf("got threadKey %q, want sess-123", r.URL.Query().Get("threadKey"))
		}

		var in Message
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		if in.Text != "hello world" {
			t.Errorf("got text %q, want hello world", in.Text)
		}

		resp := Message{
			Name: "spaces/SPACE1/messages/msg-1",
			Text: in.Text,
			Thread: &Thread{
				Name: "spaces/SPACE1/threads/th-1",
			},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer ts.Close()

	client := NewRESTClient(ts.Client(), ts.URL)
	msg := &Message{
		Text: "hello world",
		Thread: &Thread{
			ThreadKey: "sess-123",
		},
	}

	created, err := client.CreateMessage(t.Context(), "spaces/SPACE1", msg)
	if err != nil {
		t.Fatalf("CreateMessage failed: %v", err)
	}
	if created.Name != "spaces/SPACE1/messages/msg-1" {
		t.Errorf("got name %q, want spaces/SPACE1/messages/msg-1", created.Name)
	}
}

func TestRESTClientPatchMessageClearsCardsV2(t *testing.T) {
	var rawBody []byte
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch {
			t.Errorf("got method %s, want PATCH", r.Method)
		}
		if r.URL.Path != "/v1/spaces/SPACE1/messages/msg-1" {
			t.Errorf("got path %s, want /v1/spaces/SPACE1/messages/msg-1", r.URL.Path)
		}
		if r.URL.Query().Get("updateMask") != "text,cardsV2" {
			t.Errorf("got updateMask %q, want text,cardsV2", r.URL.Query().Get("updateMask"))
		}
		var err error
		rawBody, err = io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}

		resp := Message{
			Name: "spaces/SPACE1/messages/msg-1",
			Text: "updated",
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer ts.Close()

	client := NewRESTClient(ts.Client(), ts.URL)
	msg := &Message{
		Text: "updated",
	}

	updated, err := client.PatchMessage(t.Context(), "spaces/SPACE1/messages/msg-1", msg, "text,cardsV2")
	if err != nil {
		t.Fatalf("PatchMessage failed: %v", err)
	}
	if updated.Text != "updated" {
		t.Errorf("got text %q, want updated", updated.Text)
	}
	if !strings.Contains(string(rawBody), `"cardsV2":[]`) {
		t.Errorf("expected ForceSendFields to emit empty cardsV2 array, got %s", string(rawBody))
	}
}

func TestRESTClientDeleteMessage(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			t.Errorf("got method %s, want DELETE", r.Method)
		}
		if r.URL.Path != "/v1/spaces/SPACE1/messages/msg-1" {
			t.Errorf("got path %s, want /v1/spaces/SPACE1/messages/msg-1", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer ts.Close()

	client := NewRESTClient(ts.Client(), ts.URL)
	err := client.DeleteMessage(t.Context(), "spaces/SPACE1/messages/msg-1")
	if err != nil {
		t.Fatalf("DeleteMessage failed: %v", err)
	}
}

func TestRESTClientRetriesOn429(t *testing.T) {
	var attempts atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) < 3 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":429,"message":"rate limit"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(Message{Name: "spaces/SPACE1/messages/msg-retry", Text: "ok"})
	}))
	defer ts.Close()

	client := NewRESTClient(ts.Client(), ts.URL)
	msg, err := client.CreateMessage(t.Context(), "spaces/SPACE1", &Message{Text: "ok"})
	if err != nil {
		t.Fatalf("CreateMessage after 429 retries failed: %v", err)
	}
	if msg.Name != "spaces/SPACE1/messages/msg-retry" {
		t.Errorf("got name %q, want spaces/SPACE1/messages/msg-retry", msg.Name)
	}
	if attempts.Load() != 3 {
		t.Errorf("got %d attempts, want 3", attempts.Load())
	}
}

func TestRESTClientDownloadAttachment(t *testing.T) {
	wantBytes := []byte("\x89PNG\r\n\x1a\nfake-png-bytes")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/spaces/SPACE1/messages/msg-1/attachments/att-1":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"spaces/SPACE1/messages/msg-1/attachments/att-1","contentType":"image/png","attachmentDataRef":{"resourceName":"media-res-1"}}`))
		case "/v1/media/media-res-1":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(wantBytes)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	client := NewRESTClient(ts.Client(), ts.URL)

	t.Run("resolves metadata and downloads bytes", func(t *testing.T) {
		got, ct, err := client.DownloadAttachment(t.Context(), "spaces/SPACE1/messages/msg-1/attachments/att-1", "", 1024)
		if err != nil {
			t.Fatalf("DownloadAttachment: %v", err)
		}
		if ct != "image/png" {
			t.Errorf("contentType = %q, want image/png", ct)
		}
		if !bytes.Equal(got, wantBytes) {
			t.Errorf("bytes mismatch: got %q, want %q", got, wantBytes)
		}
	})

	t.Run("enforces maxBytes cap", func(t *testing.T) {
		_, _, err := client.DownloadAttachment(t.Context(), "", "media-res-1", 4)
		if err == nil || !strings.Contains(err.Error(), "maximum size") {
			t.Fatalf("expected max size error, got %v", err)
		}
	})

	t.Run("rejects path traversal and query injection in resourceName", func(t *testing.T) {
		for _, bad := range []string{
			"../../spaces/OTHER/messages/SECRET",
			"media/../secret",
			"media/res?alt=json",
			"media/res#frag",
			"media/res%2fsecret",
			"/leading-slash",
			"trailing-slash/",
		} {
			if _, _, err := client.DownloadAttachment(t.Context(), "", bad, 1024); err == nil {
				t.Errorf("DownloadAttachment(%q) succeeded, want traversal/validation error", bad)
			}
		}
	})
}

func TestToSDKCardSkipsEmptyButtonListWidget(t *testing.T) {
	sdk := toSDKCardWithID(CardV2{
		CardID: "ask-0",
		Card: &Card{
			Header: &CardHeader{Title: "Question"},
			Sections: []Section{{
				Header:  "Open-ended question?",
				Widgets: []Widget{{ButtonList: &ButtonList{Buttons: nil}}},
			}},
		},
	})
	if sdk.Card == nil || len(sdk.Card.Sections) != 1 {
		t.Fatalf("expected 1 section, got %+v", sdk.Card)
	}
	widgets := sdk.Card.Sections[0].Widgets
	if len(widgets) != 1 || widgets[0].TextParagraph == nil {
		t.Fatalf("expected fallback TextParagraph instead of empty {} widget, got %+v", widgets)
	}
}

func TestSpaceRateLimiterRespectsContextAndBurst(t *testing.T) {
	lim := newSpaceRateLimiter(40*time.Millisecond, 2)
	if err := lim.wait(t.Context(), "spaces/S1"); err != nil {
		t.Fatalf("burst 1: %v", err)
	}
	if err := lim.wait(t.Context(), "spaces/S1"); err != nil {
		t.Fatalf("burst 2: %v", err)
	}
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := lim.wait(canceledCtx, "spaces/S1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait on canceled ctx = %v, want context.Canceled", err)
	}
}

func TestSplitMarkdownMessage(t *testing.T) {
	t.Run("closes and reopens fenced code blocks across chunks", func(t *testing.T) {
		body := "Intro line\n```luau\n" +
			strings.Repeat("local x = 1234567890\n", 8) +
			"```\nOutro line"
		chunks := SplitMarkdownMessage(body, 90, 90)
		if len(chunks) < 2 {
			t.Fatalf("expected >= 2 chunks, got %d", len(chunks))
		}
		for i, c := range chunks {
			if len(c) > 90 {
				t.Errorf("chunk %d length %d exceeds 90 bytes: %q", i, len(c), c)
			}
			if !utf8.ValidString(c) {
				t.Errorf("chunk %d is invalid UTF-8", i)
			}
			if strings.Count(c, "```")%2 != 0 {
				t.Errorf("chunk %d has unbalanced code fences:\n%s", i, c)
			}
		}
		if !strings.Contains(chunks[1], "```luau") {
			t.Errorf("expected chunk 1 to reopen ```luau fence, got:\n%s", chunks[1])
		}
	})

	t.Run("respects multi-byte UTF-8 byte budget", func(t *testing.T) {
		text := strings.Repeat("🔥", 20) // 20 runes, 80 bytes
		chunks := SplitMarkdownMessage(text, 100, 24)
		if len(chunks) < 4 {
			t.Fatalf("expected >= 4 chunks for 80 bytes with 24-byte cap, got %d", len(chunks))
		}
		for i, c := range chunks {
			if len(c) > 24 {
				t.Errorf("chunk %d bytes = %d, want <= 24", i, len(c))
			}
			if !utf8.ValidString(c) {
				t.Errorf("chunk %d split multi-byte rune", i)
			}
		}
	})

	t.Run("never livelocks when opening fence line exceeds chunk budget", func(t *testing.T) {
		longFence := "```" + strings.Repeat("a", 120) + "\nnext line\n```"
		chunks := SplitMarkdownMessage(longFence, 90, 90)
		if len(chunks) == 0 || len(chunks) > 10 {
			t.Fatalf("unexpected chunk count %d", len(chunks))
		}
		for i, c := range chunks {
			if len(c) > 90 {
				t.Errorf("chunk %d len = %d, want <= 90", i, len(c))
			}
		}
	})

	t.Run("preserves 4-backtick outer fences across inner 3-backtick blocks and ignores inline triple-backtick spans", func(t *testing.T) {
		inline := "Use ```foo``` inline here\n" + strings.Repeat("plain text line\n", 10)
		inlineChunks := SplitMarkdownMessage(inline, 90, 90)
		for i, c := range inlineChunks {
			if i > 0 && strings.HasPrefix(c, "```") {
				t.Errorf("inline ```foo``` falsely treated as unclosed block fence in chunk %d:\n%s", i, c)
			}
		}

		nested := "````markdown\n```go\nfmt.Println(1)\n```\n" + strings.Repeat("more markdown text\n", 8) + "````"
		nestedChunks := SplitMarkdownMessage(nested, 100, 100)
		if len(nestedChunks) < 2 {
			t.Fatalf("expected >= 2 chunks, got %d", len(nestedChunks))
		}
		if !strings.HasSuffix(nestedChunks[0], "\n````") {
			t.Errorf("chunk 0 should close with 4 backticks, got:\n%s", nestedChunks[0])
		}
		if !strings.HasPrefix(nestedChunks[1], "````markdown") {
			t.Errorf("chunk 1 should reopen 4-backtick markdown fence, got:\n%s", nestedChunks[1])
		}
	})
}

func TestCapCardText(t *testing.T) {
	in := strings.Repeat("hello ", 100)
	got := CapCardText(in, 40)
	if len(got) > 40 {
		t.Fatalf("CapCardText len = %d, want <= 40", len(got))
	}
	if !strings.HasSuffix(got, "… (truncated)") {
		t.Fatalf("expected truncation suffix, got %q", got)
	}
}

type flakySubscriber struct {
	calls atomic.Int32
}

func (f *flakySubscriber) Receive(ctx context.Context, _ func(ctx context.Context, ev *Event) error) error {
	if f.calls.Add(1) == 1 {
		return errors.New("transient pubsub drop")
	}
	<-ctx.Done()
	return ctx.Err()
}

func TestRunWithReconnect(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var (
		statesMu sync.Mutex
		states   []ConnState
	)
	sub := &flakySubscriber{}
	done := make(chan error, 1)
	go func() {
		done <- RunWithReconnect(ctx, sub, func(context.Context, *Event) error { return nil }, func(st ConnState, _ error) {
			statesMu.Lock()
			states = append(states, st)
			shouldCancel := st == ConnStateConnected && sub.calls.Load() >= 2
			statesMu.Unlock()
			if shouldCancel {
				cancel()
			}
		}, 5*time.Millisecond, 30*time.Millisecond)
	}()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("RunWithReconnect err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("RunWithReconnect timed out")
	}
	statesMu.Lock()
	gotStates := append([]ConnState(nil), states...)
	statesMu.Unlock()
	if len(gotStates) >= 2 && gotStates[1] == ConnStateConnected {
		t.Fatalf("first failing Receive must not prematurely emit ConnStateConnected; states=%v", gotStates)
	}
	if sub.calls.Load() < 2 {
		t.Fatalf("expected reconnect retry, got %d Receive calls (states=%v)", sub.calls.Load(), gotStates)
	}
}

func TestFakeClient(t *testing.T) {
	client := NewFakeClient()
	ctx := t.Context()

	created, err := client.CreateMessage(ctx, "spaces/DM", &Message{Text: "first"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if len(client.Created) != 1 {
		t.Fatalf("got %d created messages, want 1", len(client.Created))
	}

	patched, err := client.PatchMessage(ctx, created.Name, &Message{Text: "first updated"}, "text,cardsV2")
	if err != nil {
		t.Fatalf("patch: %v", err)
	}
	if patched.Text != "first updated" {
		t.Errorf("got patched text %q, want 'first updated'", patched.Text)
	}

	err = client.DeleteMessage(ctx, created.Name)
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if len(client.Deleted) != 1 || client.Deleted[0] != created.Name {
		t.Errorf("got deleted %v, want [%s]", client.Deleted, created.Name)
	}
}

func TestExpandPath(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("UserHomeDir not available")
	}

	tests := []struct {
		input string
		want  string
	}{
		{"~", home},
		{"~/foo/bar.json", filepath.Join(home, "foo", "bar.json")},
		{"~/.sagittarius/key.json", filepath.Join(home, ".sagittarius", "key.json")},
		{"/abs/path/key.json", "/abs/path/key.json"},
		{"rel/path/key.json", "rel/path/key.json"},
		{"", ""},
	}

	for _, tc := range tests {
		got := ExpandPath(tc.input)
		if got != tc.want {
			t.Errorf("ExpandPath(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}
