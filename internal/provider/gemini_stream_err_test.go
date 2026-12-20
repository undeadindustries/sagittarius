package provider

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/auth/httptransport"
)

type scriptedBody struct {
	chunks [][]byte
	err    error
	idx    int
}

func (b *scriptedBody) Read(p []byte) (int, error) {
	if b.idx < len(b.chunks) {
		n := copy(p, b.chunks[b.idx])
		b.chunks[b.idx] = b.chunks[b.idx][n:]
		if len(b.chunks[b.idx]) == 0 {
			b.idx++
		}
		return n, nil
	}
	if b.err != nil {
		err := b.err
		b.err = nil
		return 0, err
	}
	return 0, io.EOF
}

func (b *scriptedBody) Close() error { return nil }

type scriptedRoundTripper struct {
	fn              func(attempt int, req *http.Request) (*http.Response, error)
	attempts        atomic.Int32
	closedIdleCount atomic.Int32
}

func (s *scriptedRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	n := int(s.attempts.Add(1))
	return s.fn(n, req)
}

func (s *scriptedRoundTripper) CloseIdleConnections() {
	s.closedIdleCount.Add(1)
}

func sseChunk(text string) []byte {
	var buf bytes.Buffer
	buf.WriteString(`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"`)
	buf.WriteString(text)
	buf.WriteString(`"}]}}]}`)
	buf.WriteString("\r\n\r\n")
	return buf.Bytes()
}

func TestGeminiStreamBodyErr(t *testing.T) {
	t.Parallel()

	t.Run("pre-output swallowed body error triggers retry and succeeds", func(t *testing.T) {
		t.Parallel()
		rt := &scriptedRoundTripper{
			fn: func(attempt int, _ *http.Request) (*http.Response, error) {
				var body io.ReadCloser
				if attempt == 1 {
					body = &scriptedBody{err: errors.New("http2: client connection lost")}
				} else {
					body = &scriptedBody{chunks: [][]byte{sseChunk("recovered")}}
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       body,
				}, nil
			},
		}

		gen, err := NewGeminiGenerator(context.Background(), GeminiConfig{
			APIKey:     "test-key",
			Model:      "gemini-2.5-flash",
			ProviderID: "gemini-apikey",
			HTTPClient: &http.Client{Transport: rt},
		})
		if err != nil {
			t.Fatalf("NewGeminiGenerator: %v", err)
		}
		gen.retryBackoffs = []time.Duration{time.Millisecond, time.Millisecond}

		ch, err := gen.GenerateContentStream(context.Background(), &GenerateRequest{
			Messages: []Message{{Role: RoleUser, Parts: []Part{{Text: "hi"}}}},
		})
		if err != nil {
			t.Fatalf("GenerateContentStream: %v", err)
		}

		var gotText strings.Builder
		var gotRetry, gotDone bool
		for sr := range ch {
			if sr.Error != nil {
				t.Fatalf("unexpected stream error: %v", sr.Error)
			}
			if sr.RetryNotice != "" {
				gotRetry = true
			}
			gotText.WriteString(sr.TextDelta)
			if sr.Done {
				gotDone = true
			}
		}

		if got := rt.attempts.Load(); got != 2 {
			t.Fatalf("attempts = %d, want 2", got)
		}
		if got := rt.closedIdleCount.Load(); got < 1 {
			t.Fatalf("CloseIdleConnections calls = %d, want >= 1", got)
		}
		if !gotRetry {
			t.Fatal("expected RetryNotice on pre-output transport retry")
		}
		if !gotDone {
			t.Fatal("expected Done chunk after retry recovery")
		}
		if gotText.String() != "recovered" {
			t.Fatalf("text = %q, want %q", gotText.String(), "recovered")
		}
	})

	t.Run("mid-stream swallowed body error emits Error without Done or retry", func(t *testing.T) {
		t.Parallel()
		rt := &scriptedRoundTripper{
			fn: func(_ int, _ *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body: &scriptedBody{
						chunks: [][]byte{sseChunk("partial ")},
						err:    errors.New("read tcp 10.0.0.1:1234->142.250.0.1:443: read: connection reset by peer"),
					},
				}, nil
			},
		}

		gen, err := NewGeminiGenerator(context.Background(), GeminiConfig{
			APIKey:     "test-key",
			Model:      "gemini-2.5-flash",
			ProviderID: "gemini-apikey",
			HTTPClient: &http.Client{Transport: rt},
		})
		if err != nil {
			t.Fatalf("NewGeminiGenerator: %v", err)
		}
		gen.retryBackoffs = []time.Duration{time.Millisecond, time.Millisecond}

		ch, err := gen.GenerateContentStream(context.Background(), &GenerateRequest{
			Messages: []Message{{Role: RoleUser, Parts: []Part{{Text: "hi"}}}},
		})
		if err != nil {
			t.Fatalf("GenerateContentStream: %v", err)
		}

		var gotText strings.Builder
		var gotErr error
		var gotDone bool
		for sr := range ch {
			gotText.WriteString(sr.TextDelta)
			if sr.Error != nil {
				gotErr = sr.Error
			}
			if sr.Done {
				gotDone = true
			}
		}

		if got := rt.attempts.Load(); got != 1 {
			t.Fatalf("attempts = %d, want 1 (must not retry after partial output)", got)
		}
		if gotText.String() != "partial " {
			t.Fatalf("text = %q, want %q", gotText.String(), "partial ")
		}
		if gotDone {
			t.Fatal("must not emit Done: true after mid-stream body error")
		}
		if gotErr == nil {
			t.Fatal("expected non-nil Error after mid-stream connection reset")
		}
		if !strings.Contains(strings.ToLower(gotErr.Error()), "connection reset") {
			t.Fatalf("error = %v, want connection reset cause preserved", gotErr)
		}
	})

	t.Run("clean EOF completes normally without error", func(t *testing.T) {
		t.Parallel()
		rt := &scriptedRoundTripper{
			fn: func(_ int, _ *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       &scriptedBody{chunks: [][]byte{sseChunk("hello "), sseChunk("world")}},
				}, nil
			},
		}

		gen, err := NewGeminiGenerator(context.Background(), GeminiConfig{
			APIKey:     "test-key",
			Model:      "gemini-2.5-flash",
			ProviderID: "gemini-apikey",
			HTTPClient: &http.Client{Transport: rt},
		})
		if err != nil {
			t.Fatalf("NewGeminiGenerator: %v", err)
		}

		ch, err := gen.GenerateContentStream(context.Background(), &GenerateRequest{
			Messages: []Message{{Role: RoleUser, Parts: []Part{{Text: "hi"}}}},
		})
		if err != nil {
			t.Fatalf("GenerateContentStream: %v", err)
		}

		var gotText strings.Builder
		var gotDone bool
		for sr := range ch {
			if sr.Error != nil {
				t.Fatalf("unexpected error: %v", sr.Error)
			}
			gotText.WriteString(sr.TextDelta)
			if sr.Done {
				gotDone = true
			}
		}

		if !gotDone {
			t.Fatal("expected Done: true on clean EOF")
		}
		if gotText.String() != "hello world" {
			t.Fatalf("text = %q, want %q", gotText.String(), "hello world")
		}
	})

	t.Run("wrapHTTPClientForStreamErrors is idempotent and forwards CloseIdleConnections", func(t *testing.T) {
		t.Parallel()
		rt := &scriptedRoundTripper{}
		wrapped1 := wrapHTTPClientForStreamErrors(&http.Client{Transport: rt})
		wrapped2 := wrapHTTPClientForStreamErrors(wrapped1)
		if wrapped1 != wrapped2 {
			t.Fatal("expected idempotent wrapping to return same client")
		}
		closeIdleConnections(wrapped1)
		if got := rt.closedIdleCount.Load(); got != 1 {
			t.Fatalf("CloseIdleConnections calls = %d, want 1", got)
		}
	})

	t.Run("vertex httptransport fallback forwards CloseIdleConnections to base transport", func(t *testing.T) {
		t.Parallel()
		rt := &scriptedRoundTripper{}
		built, err := httptransport.NewClient(&httptransport.Options{
			DisableAuthentication: true,
			BaseRoundTripper:      rt,
			Headers:               http.Header{"X-Goog-User-Project": []string{"test-proj"}},
		})
		if err != nil {
			t.Fatalf("httptransport.NewClient: %v", err)
		}
		wrapped := wrapHTTPClientForStreamErrorsWithIdleCloser(built, rt)
		closeIdleConnections(wrapped)
		if got := rt.closedIdleCount.Load(); got != 1 {
			t.Fatalf("CloseIdleConnections calls through httptransport = %d, want 1", got)
		}
	})
}
