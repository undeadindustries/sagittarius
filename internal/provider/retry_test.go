package provider

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"iter"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"google.golang.org/genai"
)

func TestIsTransientTransportError(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "unexpected EOF", err: io.ErrUnexpectedEOF, want: true},
		{name: "wrapped unexpected EOF", err: fmt.Errorf("doRequest: error sending request: %w", io.ErrUnexpectedEOF), want: true},
		{name: "string unexpected EOF from SDK", err: errors.New(`doRequest: Post "https://example.com": unexpected EOF`), want: true},
		{name: "url.Error wrapping io.EOF", err: &url.Error{Op: "Post", URL: "https://example.com", Err: io.EOF}, want: true},
		{name: "net.OpError read reset", err: &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")}, want: true},
		{
			name: "genai wrapped IPv6 read EHOSTUNREACH on VPN route change",
			err: fmt.Errorf(
				"doRequest: error sending request: %w",
				&url.Error{
					Op:  "Post",
					URL: "https://generativelanguage.googleapis.com/v1beta/models/gemini-4-carbon:streamGenerateContent?alt=sse",
					Err: &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.EHOSTUNREACH)},
				},
			),
			want: true,
		},
		{name: "http2 GOAWAY", err: errors.New("http2: server sent GOAWAY and closed the connection"), want: true},
		{name: "http2 stream error", err: errors.New("stream error: stream ID 7; INTERNAL_ERROR"), want: true},
		{name: "HTTP 500", err: &httpStatusError{Status: 500, Message: "internal"}, want: true},
		{name: "HTTP 502", err: &httpStatusError{Status: 502, Message: "bad gateway"}, want: true},
		{name: "HTTP 503", err: &httpStatusError{Status: 503, Message: "unavailable"}, want: true},
		{name: "HTTP 504", err: &httpStatusError{Status: 504, Message: "gateway timeout"}, want: true},
		{name: "genai 500 INTERNAL", err: genai.APIError{Code: 500, Status: "INTERNAL", Message: "boom"}, want: true},
		{name: "genai 503 UNAVAILABLE", err: genai.APIError{Code: 503, Status: "UNAVAILABLE", Message: "busy"}, want: true},
		{name: "HTTP 400", err: &httpStatusError{Status: 400, Message: "bad request"}, want: false},
		{name: "HTTP 401", err: ErrInvalidAPIKey, want: false},
		{name: "HTTP 429", err: ErrQuotaExceeded, want: false},
		{name: "HTTP 404", err: ErrModelNotFound, want: false},
		{name: "context overflow", err: ErrContextOverflow, want: false},
		{name: "payload too large", err: ErrPayloadTooLarge, want: false},
		{name: "genai 400 INVALID_ARGUMENT", err: genai.APIError{Code: 400, Status: "INVALID_ARGUMENT", Message: "bad"}, want: false},
		{name: "genai 429 RESOURCE_EXHAUSTED", err: genai.APIError{Code: 429, Status: "RESOURCE_EXHAUSTED", Message: "quota"}, want: false},
		{name: "context canceled", err: context.Canceled, want: false},
		{name: "context deadline exceeded", err: context.DeadlineExceeded, want: false},
		{name: "connect stall error", err: &StallError{Kind: ErrConnectTimeout, ProviderID: "gemini-apikey", After: time.Second}, want: false},
		{name: "first-token stall error", err: &StallError{Kind: ErrFirstTokenTimeout, ProviderID: "gemini-apikey", After: time.Second}, want: false},
		{name: "DNS error", err: &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "example.invalid"}}, want: false},
		{name: "connection refused message", err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connect: connection refused")}, want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := isTransientTransportError(tc.err); got != tc.want {
				t.Fatalf("isTransientTransportError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

type scriptGeminiStreamer struct {
	attempts atomic.Int32
	fn       func(attempt int32) iter.Seq2[*genai.GenerateContentResponse, error]
}

func (s *scriptGeminiStreamer) GenerateContentStream(
	_ context.Context,
	_ string,
	_ []*genai.Content,
	_ *genai.GenerateContentConfig,
) iter.Seq2[*genai.GenerateContentResponse, error] {
	n := s.attempts.Add(1)
	return s.fn(n)
}

func geminiTextChunk(text string) *genai.GenerateContentResponse {
	return &genai.GenerateContentResponse{
		Candidates: []*genai.Candidate{{
			Content: &genai.Content{
				Role:  genai.RoleModel,
				Parts: []*genai.Part{{Text: text}},
			},
		}},
	}
}

func TestGeminiPreOutputRetry(t *testing.T) {
	t.Parallel()

	req := &GenerateRequest{Messages: []Message{{Role: RoleUser, Parts: []Part{{Text: "hi"}}}}}
	fastBackoffs := []time.Duration{time.Millisecond, 2 * time.Millisecond}

	t.Run("retries unexpected EOF before output and succeeds", func(t *testing.T) {
		t.Parallel()
		streamer := &scriptGeminiStreamer{
			fn: func(attempt int32) iter.Seq2[*genai.GenerateContentResponse, error] {
				return func(yield func(*genai.GenerateContentResponse, error) bool) {
					if attempt == 1 {
						yield(nil, fmt.Errorf("doRequest: error sending request: %w", io.ErrUnexpectedEOF))
						return
					}
					yield(geminiTextChunk("recovered"), nil)
				}
			},
		}
		gen, err := NewGeminiGenerator(context.Background(), GeminiConfig{
			Model:      "gemini-4-carbon",
			ProviderID: "gemini-apikey",
			Streamer:   streamer,
		})
		if err != nil {
			t.Fatalf("NewGeminiGenerator: %v", err)
		}
		gen.retryBackoffs = fastBackoffs

		ch, err := gen.GenerateContentStream(context.Background(), req)
		if err != nil {
			t.Fatalf("GenerateContentStream: %v", err)
		}
		var text strings.Builder
		var notices []string
		for sr := range ch {
			if sr.Error != nil {
				t.Fatalf("unexpected error: %v", sr.Error)
			}
			if sr.RetryNotice != "" {
				notices = append(notices, sr.RetryNotice)
			}
			text.WriteString(sr.TextDelta)
		}
		if text.String() != "recovered" {
			t.Fatalf("text = %q, want recovered", text.String())
		}
		if streamer.attempts.Load() != 2 {
			t.Fatalf("attempts = %d, want 2", streamer.attempts.Load())
		}
		if len(notices) != 1 || !strings.Contains(notices[0], "gemini") || !strings.Contains(notices[0], "(1 of 2)") {
			t.Fatalf("notices = %v, want single gemini (1 of 2) notice", notices)
		}
	})

	t.Run("does not retry after a delta has been emitted", func(t *testing.T) {
		t.Parallel()
		streamer := &scriptGeminiStreamer{
			fn: func(_ int32) iter.Seq2[*genai.GenerateContentResponse, error] {
				return func(yield func(*genai.GenerateContentResponse, error) bool) {
					if !yield(geminiTextChunk("partial"), nil) {
						return
					}
					yield(nil, io.ErrUnexpectedEOF)
				}
			},
		}
		gen, err := NewGeminiGenerator(context.Background(), GeminiConfig{
			Model:      "gemini-4-carbon",
			ProviderID: "gemini-apikey",
			Streamer:   streamer,
		})
		if err != nil {
			t.Fatalf("NewGeminiGenerator: %v", err)
		}
		gen.retryBackoffs = fastBackoffs

		ch, err := gen.GenerateContentStream(context.Background(), req)
		if err != nil {
			t.Fatalf("GenerateContentStream: %v", err)
		}
		var gotErr error
		var gotText string
		for sr := range ch {
			gotText += sr.TextDelta
			if sr.Error != nil {
				gotErr = sr.Error
			}
		}
		if streamer.attempts.Load() != 1 {
			t.Fatalf("attempts = %d, want 1", streamer.attempts.Load())
		}
		if gotText != "partial" || !errors.Is(gotErr, io.ErrUnexpectedEOF) {
			t.Fatalf("text=%q err=%v, want partial + ErrUnexpectedEOF", gotText, gotErr)
		}
	})

	t.Run("does not retry non-transient error", func(t *testing.T) {
		t.Parallel()
		streamer := &scriptGeminiStreamer{
			fn: func(_ int32) iter.Seq2[*genai.GenerateContentResponse, error] {
				return func(yield func(*genai.GenerateContentResponse, error) bool) {
					yield(nil, genai.APIError{Code: 400, Status: "INVALID_ARGUMENT", Message: "bad request"})
				}
			},
		}
		gen, err := NewGeminiGenerator(context.Background(), GeminiConfig{
			Model:      "gemini-4-carbon",
			ProviderID: "gemini-apikey",
			Streamer:   streamer,
		})
		if err != nil {
			t.Fatalf("NewGeminiGenerator: %v", err)
		}
		gen.retryBackoffs = fastBackoffs

		ch, err := gen.GenerateContentStream(context.Background(), req)
		if err != nil {
			t.Fatalf("GenerateContentStream: %v", err)
		}
		var gotErr error
		for sr := range ch {
			if sr.Error != nil {
				gotErr = sr.Error
			}
		}
		if streamer.attempts.Load() != 1 || gotErr == nil {
			t.Fatalf("attempts=%d err=%v, want 1 and error", streamer.attempts.Load(), gotErr)
		}
	})

	t.Run("exhausts retry budget after 3 total attempts", func(t *testing.T) {
		t.Parallel()
		streamer := &scriptGeminiStreamer{
			fn: func(_ int32) iter.Seq2[*genai.GenerateContentResponse, error] {
				return func(yield func(*genai.GenerateContentResponse, error) bool) {
					yield(nil, io.ErrUnexpectedEOF)
				}
			},
		}
		gen, err := NewGeminiGenerator(context.Background(), GeminiConfig{
			Model:      "gemini-4-carbon",
			ProviderID: "gemini-apikey",
			Streamer:   streamer,
		})
		if err != nil {
			t.Fatalf("NewGeminiGenerator: %v", err)
		}
		gen.retryBackoffs = fastBackoffs

		ch, err := gen.GenerateContentStream(context.Background(), req)
		if err != nil {
			t.Fatalf("GenerateContentStream: %v", err)
		}
		var notices int
		var gotErr error
		for sr := range ch {
			if sr.RetryNotice != "" {
				notices++
			}
			if sr.Error != nil {
				gotErr = sr.Error
			}
		}
		if streamer.attempts.Load() != 3 || notices != 2 || !errors.Is(gotErr, io.ErrUnexpectedEOF) {
			t.Fatalf("attempts=%d notices=%d err=%v, want 3 / 2 / ErrUnexpectedEOF",
				streamer.attempts.Load(), notices, gotErr)
		}
	})

	t.Run("context cancel stops backoff promptly", func(t *testing.T) {
		t.Parallel()
		streamer := &scriptGeminiStreamer{
			fn: func(_ int32) iter.Seq2[*genai.GenerateContentResponse, error] {
				return func(yield func(*genai.GenerateContentResponse, error) bool) {
					yield(nil, io.ErrUnexpectedEOF)
				}
			},
		}
		gen, err := NewGeminiGenerator(context.Background(), GeminiConfig{
			Model:      "gemini-4-carbon",
			ProviderID: "gemini-apikey",
			Streamer:   streamer,
		})
		if err != nil {
			t.Fatalf("NewGeminiGenerator: %v", err)
		}
		gen.retryBackoffs = []time.Duration{5 * time.Second, 5 * time.Second}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		ch, err := gen.GenerateContentStream(ctx, req)
		if err != nil {
			t.Fatalf("GenerateContentStream: %v", err)
		}
		start := time.Now()
		for sr := range ch {
			if sr.RetryNotice != "" {
				cancel()
			}
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("backoff cancel took %v, want prompt exit", elapsed)
		}
		if streamer.attempts.Load() != 1 {
			t.Fatalf("attempts = %d, want 1", streamer.attempts.Load())
		}
	})
}

func hijackAndDrop(w http.ResponseWriter) {
	if hj, ok := w.(http.Hijacker); ok {
		if conn, _, err := hj.Hijack(); err == nil {
			_ = conn.Close()
			return
		}
	}
	w.WriteHeader(http.StatusServiceUnavailable)
}

func TestHTTPAdaptersPreOutputRetry(t *testing.T) {
	t.Parallel()

	fastBackoffs := []time.Duration{time.Millisecond, 2 * time.Millisecond}
	req := &GenerateRequest{Messages: []Message{{Role: RoleUser, Parts: []Part{{Text: "ping"}}}}}

	modes := []string{"drop", "503", "400"}
	for _, mode := range modes {
		t.Run("openai-chat/"+mode, func(t *testing.T) {
			t.Parallel()
			var attempts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				n := attempts.Add(1)
				if n == 1 {
					switch mode {
					case "drop":
						hijackAndDrop(w)
						return
					case "503":
						w.WriteHeader(http.StatusServiceUnavailable)
						_, _ = w.Write([]byte(`{"error":{"message":"unavailable"}}`))
						return
					case "400":
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"error":{"message":"bad request"}}`))
						return
					}
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
			}))
			t.Cleanup(srv.Close)

			gen, err := NewOpenAIChatGenerator(OpenAIChatConfig{
				BaseURL:    srv.URL + "/v1",
				Model:      "test-model",
				ProviderID: "openrouter",
				HTTPClient: srv.Client(),
			})
			if err != nil {
				t.Fatalf("NewOpenAIChatGenerator: %v", err)
			}
			gen.retryBackoffs = fastBackoffs

			ch, err := gen.GenerateContentStream(context.Background(), req)
			if err != nil {
				t.Fatalf("GenerateContentStream: %v", err)
			}
			var text string
			var notices int
			var gotErr error
			for sr := range ch {
				text += sr.TextDelta
				if sr.RetryNotice != "" {
					notices++
				}
				if sr.Error != nil {
					gotErr = sr.Error
				}
			}
			if mode == "400" {
				if attempts.Load() != 1 || gotErr == nil {
					t.Fatalf("400: attempts=%d err=%v, want 1 and error", attempts.Load(), gotErr)
				}
				return
			}
			if gotErr != nil || text != "ok" || attempts.Load() != 2 || notices != 1 {
				t.Fatalf("%s: text=%q attempts=%d notices=%d err=%v", mode, text, attempts.Load(), notices, gotErr)
			}
		})

		t.Run("openai-responses/"+mode, func(t *testing.T) {
			t.Parallel()
			var attempts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				n := attempts.Add(1)
				if n == 1 {
					switch mode {
					case "drop":
						hijackAndDrop(w)
						return
					case "503":
						w.WriteHeader(http.StatusServiceUnavailable)
						_, _ = w.Write([]byte(`{"error":{"message":"unavailable"}}`))
						return
					case "400":
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"error":{"message":"bad request"}}`))
						return
					}
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte(
					"data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n" +
						"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\"}}\n\n" +
						"data: [DONE]\n\n",
				))
			}))
			t.Cleanup(srv.Close)

			gen, err := NewOpenAIResponsesGenerator(OpenAIResponsesConfig{
				BaseURL:    srv.URL + "/v1",
				Model:      "gpt-5",
				ProviderID: "openai-responses",
				HTTPClient: srv.Client(),
			})
			if err != nil {
				t.Fatalf("NewOpenAIResponsesGenerator: %v", err)
			}
			gen.retryBackoffs = fastBackoffs

			ch, err := gen.GenerateContentStream(context.Background(), req)
			if err != nil {
				t.Fatalf("GenerateContentStream: %v", err)
			}
			var text string
			var notices int
			var gotErr error
			for sr := range ch {
				text += sr.TextDelta
				if sr.RetryNotice != "" {
					notices++
				}
				if sr.Error != nil {
					gotErr = sr.Error
				}
			}
			if mode == "400" {
				if attempts.Load() != 1 || gotErr == nil {
					t.Fatalf("400: attempts=%d err=%v, want 1 and error", attempts.Load(), gotErr)
				}
				return
			}
			if gotErr != nil || text != "ok" || attempts.Load() != 2 || notices != 1 {
				t.Fatalf("%s: text=%q attempts=%d notices=%d err=%v", mode, text, attempts.Load(), notices, gotErr)
			}
		})

		t.Run("anthropic/"+mode, func(t *testing.T) {
			t.Parallel()
			var attempts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				n := attempts.Add(1)
				if n == 1 {
					switch mode {
					case "drop":
						hijackAndDrop(w)
						return
					case "503":
						w.WriteHeader(http.StatusServiceUnavailable)
						_, _ = w.Write([]byte(`{"error":{"type":"api_error","message":"unavailable"}}`))
						return
					case "400":
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"error":{"type":"invalid_request_error","message":"bad request"}}`))
						return
					}
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte(
					"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"ok\"}}\n\n" +
						"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n" +
						"data: {\"type\":\"message_stop\"}\n\n",
				))
			}))
			t.Cleanup(srv.Close)

			gen, err := NewAnthropicGenerator(AnthropicConfig{
				BaseURL:    srv.URL + "/v1/messages",
				Model:      "claude-opus-5-5",
				Bearer:     "sk-ant-test",
				ProviderID: "anthropic",
				HTTPClient: srv.Client(),
			})
			if err != nil {
				t.Fatalf("NewAnthropicGenerator: %v", err)
			}
			gen.retryBackoffs = fastBackoffs

			ch, err := gen.GenerateContentStream(context.Background(), req)
			if err != nil {
				t.Fatalf("GenerateContentStream: %v", err)
			}
			var text string
			var notices int
			var gotErr error
			for sr := range ch {
				text += sr.TextDelta
				if sr.RetryNotice != "" {
					notices++
				}
				if sr.Error != nil {
					gotErr = sr.Error
				}
			}
			if mode == "400" {
				if attempts.Load() != 1 || gotErr == nil {
					t.Fatalf("400: attempts=%d err=%v, want 1 and error", attempts.Load(), gotErr)
				}
				return
			}
			if gotErr != nil || text != "ok" || attempts.Load() != 2 || notices != 1 {
				t.Fatalf("%s: text=%q attempts=%d notices=%d err=%v", mode, text, attempts.Load(), notices, gotErr)
			}
		})
	}
}

func TestRunWithPreOutputRetryFlushesIdlePoolOnlyOnTransportErrors(t *testing.T) {
	t.Parallel()

	t.Run("transport error invokes onTransportRetry before retry", func(t *testing.T) {
		t.Parallel()
		var flushes atomic.Int32
		var calls atomic.Int32
		ch := make(chan StreamResponse, 4)

		err := runWithPreOutputRetry(context.Background(), "gemini-apikey", ch, []time.Duration{time.Millisecond}, func() preOutputAttempt {
			if calls.Add(1) == 1 {
				return preOutputAttempt{
					err: &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.EHOSTUNREACH)},
					onTransportRetry: func() {
						flushes.Add(1)
					},
				}
			}
			return preOutputAttempt{}
		})
		if err != nil {
			t.Fatalf("runWithPreOutputRetry: %v", err)
		}
		if flushes.Load() != 1 || calls.Load() != 2 {
			t.Fatalf("flushes=%d calls=%d, want 1 and 2", flushes.Load(), calls.Load())
		}
	})

	t.Run("explicit retryable rate-limit keeps warm pool intact", func(t *testing.T) {
		t.Parallel()
		var flushes atomic.Int32
		var calls atomic.Int32
		ch := make(chan StreamResponse, 4)

		err := runWithPreOutputRetry(context.Background(), "anthropic", ch, []time.Duration{time.Millisecond}, func() preOutputAttempt {
			if calls.Add(1) == 1 {
				return preOutputAttempt{
					retryable: true,
					err:       ErrQuotaExceeded,
					onTransportRetry: func() {
						flushes.Add(1)
					},
				}
			}
			return preOutputAttempt{}
		})
		if err != nil {
			t.Fatalf("runWithPreOutputRetry: %v", err)
		}
		if flushes.Load() != 0 || calls.Load() != 2 {
			t.Fatalf("flushes=%d calls=%d, want 0 and 2", flushes.Load(), calls.Load())
		}
	})
}

func TestNewProviderTransportConfiguresHTTP2HealthPingsAndIdleTimeout(t *testing.T) {
	t.Parallel()
	tr := newProviderTransport()
	if !tr.ForceAttemptHTTP2 {
		t.Fatal("expected ForceAttemptHTTP2=true")
	}
	if tr.IdleConnTimeout != providerIdleConnTimeout {
		t.Fatalf("IdleConnTimeout = %v, want %v", tr.IdleConnTimeout, providerIdleConnTimeout)
	}
	if tr.DialContext == nil {
		t.Fatal("expected custom Happy Eyeballs DialContext")
	}
	if tr.HTTP2 == nil || tr.HTTP2.SendPingTimeout != providerH2SendPingTimeout || tr.HTTP2.PingTimeout != providerH2PingTimeout {
		t.Fatalf("HTTP2 = %+v, want SendPingTimeout=%v PingTimeout=%v", tr.HTTP2, providerH2SendPingTimeout, providerH2PingTimeout)
	}
}

func TestIsTLSCertErrorStopsRetries(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "unknown authority", err: x509.UnknownAuthorityError{}, want: true},
		{name: "certificate invalid", err: x509.CertificateInvalidError{}, want: true},
		{name: "hostname mismatch", err: x509.HostnameError{}, want: true},
		{name: "wrapped x509 string", err: errors.New("tls: failed to verify certificate: x509: certificate signed by unknown authority"), want: true},
		{name: "expired cert string", err: errors.New("certificate has expired or is not yet valid"), want: true},
		{name: "reset by peer", err: errors.New("connection reset by peer"), want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := isTLSCertError(tc.err); got != tc.want {
				t.Fatalf("isTLSCertError(%v) = %v, want %v", tc.err, got, tc.want)
			}
			if tc.want && isTransientTransportError(tc.err) {
				t.Fatalf("isTransientTransportError(%v) = true, want false for TLS cert error", tc.err)
			}
		})
	}
}

func TestClassifyRetryableHTTPStatus(t *testing.T) {
	t.Parallel()
	futureDate := time.Now().Add(5 * time.Second).UTC().Format(http.TimeFormat)
	cases := []struct {
		name       string
		status     int
		body       string
		retryAfter string
		wantRetry  bool
		wantMinDur time.Duration
		wantMaxDur time.Duration
	}{
		{name: "transient 429 no header", status: 429, body: `{"error":{"message":"rate limit"}}`, wantRetry: true},
		{name: "429 Retry-After seconds", status: 429, body: "slow down", retryAfter: "7", wantRetry: true, wantMinDur: 7 * time.Second, wantMaxDur: 7 * time.Second},
		{name: "429 Retry-After HTTP-date", status: 429, body: "slow down", retryAfter: futureDate, wantRetry: true, wantMinDur: time.Second, wantMaxDur: 6 * time.Second},
		{name: "429 Retry-After clamped to maxRetryAfterWait", status: 429, body: "slow down", retryAfter: "90", wantRetry: true, wantMinDur: maxRetryAfterWait, wantMaxDur: maxRetryAfterWait},
		{name: "429 Retry-After bailout", status: 429, body: "slow down", retryAfter: "600", wantRetry: false},
		{name: "429 insufficient_quota", status: 429, body: `{"error":{"code":"insufficient_quota","message":"quota exhausted"}}`, wantRetry: false},
		{name: "429 credit balance", status: 429, body: `credit balance is too low`, wantRetry: false},
		{name: "429 plan limit", status: 429, body: `FreeUsageLimitError: plan limit reached`, wantRetry: false},
		{name: "529 overloaded", status: 529, body: `overloaded`, retryAfter: "2", wantRetry: true, wantMinDur: 2 * time.Second, wantMaxDur: 2 * time.Second},
		{name: "400 bad request", status: 400, body: `bad request`, wantRetry: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotRetry, gotDur := classifyRetryableHTTPStatus(tc.status, tc.body, tc.retryAfter)
			if gotRetry != tc.wantRetry {
				t.Fatalf("classifyRetryableHTTPStatus retry = %v, want %v", gotRetry, tc.wantRetry)
			}
			if gotDur < tc.wantMinDur || gotDur > tc.wantMaxDur {
				t.Fatalf("classifyRetryableHTTPStatus retryAfter = %v, want [%v, %v]", gotDur, tc.wantMinDur, tc.wantMaxDur)
			}
		})
	}
}

func TestClassifyRetryableGeminiError(t *testing.T) {
	t.Parallel()
	if ok, _ := classifyRetryableGeminiError(genai.APIError{Code: 429, Status: "RESOURCE_EXHAUSTED", Message: "Please retry in a few seconds"}); !ok {
		t.Fatal("expected transient Gemini 429 to be retryable")
	}
	if ok, delay := classifyRetryableGeminiError(genai.APIError{
		Code:    429,
		Status:  "RESOURCE_EXHAUSTED",
		Message: "You exceeded your current quota, please check your plan and billing details. Quota exceeded for metric: generate_content_free_tier_requests, limit: 15. Please retry in 18.5s.",
	}); !ok || delay != 18500*time.Millisecond {
		t.Fatalf("Gemini RPM 429 = (%v, %v), want (true, 18.5s)", ok, delay)
	}
	if ok, _ := classifyRetryableGeminiError(genai.APIError{
		Code:    429,
		Status:  "RESOURCE_EXHAUSTED",
		Message: "You exceeded your current quota. Quota exceeded for metric: generate_content_free_tier_requests, limit: 0.",
	}); ok {
		t.Fatal("expected Gemini limit: 0 quota exhaustion not to be retryable")
	}
	if ok, _ := classifyRetryableGeminiError(genai.APIError{
		Code:    429,
		Status:  "RESOURCE_EXHAUSTED",
		Message: "Quota exceeded for quota metric PerDay",
	}); ok {
		t.Fatal("expected Gemini PerDay quota exhaustion not to be retryable")
	}
	if ok, _ := classifyRetryableGeminiError(genai.APIError{
		Code:    429,
		Status:  "RESOURCE_EXHAUSTED",
		Message: "Please retry in 180s",
	}); ok {
		t.Fatal("expected Gemini retry delay > 2m to bail out")
	}
	if ok, _ := classifyRetryableGeminiError(genai.APIError{Code: 429, Status: "RESOURCE_EXHAUSTED", Message: "You exceeded your current quota"}); ok {
		t.Fatal("expected Gemini hard quota exhaustion not to be retryable")
	}
	if ok, _ := classifyRetryableGeminiError(genai.APIError{Code: 400, Status: "INVALID_ARGUMENT", Message: "bad"}); ok {
		t.Fatal("expected Gemini 400 not to be retryable")
	}
}

func TestUnreachableNetworkExtendedRetryBudget(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	ch := make(chan StreamResponse, 8)
	err := runWithPreOutputRetry(context.Background(), "openai-chat", ch, []time.Duration{time.Millisecond}, func() preOutputAttempt {
		if calls.Add(1) <= 4 {
			return preOutputAttempt{
				err: &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ENETUNREACH)},
			}
		}
		return preOutputAttempt{}
	})
	if err != nil {
		t.Fatalf("expected unreachable network to recover within extended budget, got %v", err)
	}
	if calls.Load() != 5 {
		t.Fatalf("calls = %d, want 5 (4 retries + success)", calls.Load())
	}
}

func TestAllHTTPAdaptersRetryTransient429(t *testing.T) {
	t.Parallel()

	t.Run("openai-chat retries transient 429 and bails on insufficient_quota", func(t *testing.T) {
		t.Parallel()
		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if attempts.Add(1) == 1 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"message":"rate limit exceeded"}}`))
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(sseResponse(`{"choices":[{"delta":{"content":"recovered"},"finish_reason":"stop"}]}`)))
		}))
		t.Cleanup(srv.Close)

		gen, err := NewOpenAIChatGenerator(OpenAIChatConfig{BaseURL: srv.URL, Model: "m", ProviderID: "openrouter"})
		if err != nil {
			t.Fatal(err)
		}
		gen.retryBackoffs = []time.Duration{time.Millisecond}
		ch, err := gen.GenerateContentStream(context.Background(), &GenerateRequest{
			Model:    "m",
			Messages: []Message{{Role: RoleUser, Parts: []Part{{Text: "hi"}}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		var gotText string
		var gotNotice string
		for ev := range ch {
			if ev.Error != nil {
				t.Fatalf("unexpected error: %v", ev.Error)
			}
			if ev.RetryNotice != "" {
				gotNotice = ev.RetryNotice
			}
			gotText += ev.TextDelta
		}
		if attempts.Load() != 2 || gotText != "recovered" || !strings.Contains(gotNotice, "rate-limited") {
			t.Fatalf("attempts=%d text=%q notice=%q", attempts.Load(), gotText, gotNotice)
		}

		// Hard quota exhaustion must NOT retry.
		var quotaAttempts atomic.Int32
		srvQuota := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			quotaAttempts.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":"insufficient_quota","message":"You exceeded your current quota"}}`))
		}))
		t.Cleanup(srvQuota.Close)
		genQ, err := NewOpenAIChatGenerator(OpenAIChatConfig{BaseURL: srvQuota.URL, Model: "m", ProviderID: "openrouter"})
		if err != nil {
			t.Fatal(err)
		}
		genQ.retryBackoffs = []time.Duration{time.Millisecond}
		chQ, err := genQ.GenerateContentStream(context.Background(), &GenerateRequest{
			Model:    "m",
			Messages: []Message{{Role: RoleUser, Parts: []Part{{Text: "hi"}}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		var gotErr error
		for ev := range chQ {
			if ev.Error != nil {
				gotErr = ev.Error
			}
		}
		if quotaAttempts.Load() != 1 || !errors.Is(gotErr, ErrQuotaExceeded) {
			t.Fatalf("quotaAttempts=%d err=%v, want 1 and ErrQuotaExceeded", quotaAttempts.Load(), gotErr)
		}
	})

	t.Run("openai-responses retries transient 429 and bails on Retry-After 600", func(t *testing.T) {
		t.Parallel()
		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if attempts.Add(1) == 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"message":"slow down"}}`))
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n" +
				"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\"}}\n\n"))
		}))
		t.Cleanup(srv.Close)
		gen, err := NewOpenAIResponsesGenerator(OpenAIResponsesConfig{BaseURL: srv.URL, Model: "gpt-5", ProviderID: "openai"})
		if err != nil {
			t.Fatal(err)
		}
		gen.retryBackoffs = []time.Duration{time.Millisecond}
		ch, err := gen.GenerateContentStream(context.Background(), &GenerateRequest{
			Model:    "gpt-5",
			Messages: []Message{{Role: RoleUser, Parts: []Part{{Text: "hi"}}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		var gotText string
		for ev := range ch {
			if ev.Error != nil {
				t.Fatalf("unexpected error: %v", ev.Error)
			}
			gotText += ev.TextDelta
		}
		if attempts.Load() != 2 || gotText != "ok" {
			t.Fatalf("attempts=%d text=%q, want 2 and ok", attempts.Load(), gotText)
		}

		// Long Retry-After must bail out without retrying.
		var bailAttempts atomic.Int32
		srvBail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			bailAttempts.Add(1)
			w.Header().Set("Retry-After", "600")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limit"}}`))
		}))
		t.Cleanup(srvBail.Close)
		genB, err := NewOpenAIResponsesGenerator(OpenAIResponsesConfig{BaseURL: srvBail.URL, Model: "gpt-5", ProviderID: "openai"})
		if err != nil {
			t.Fatal(err)
		}
		genB.retryBackoffs = []time.Duration{time.Millisecond}
		chB, err := genB.GenerateContentStream(context.Background(), &GenerateRequest{
			Model:    "gpt-5",
			Messages: []Message{{Role: RoleUser, Parts: []Part{{Text: "hi"}}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		var gotErr error
		for ev := range chB {
			if ev.Error != nil {
				gotErr = ev.Error
			}
		}
		if bailAttempts.Load() != 1 || !errors.Is(gotErr, ErrQuotaExceeded) {
			t.Fatalf("bailAttempts=%d err=%v, want 1 and ErrQuotaExceeded", bailAttempts.Load(), gotErr)
		}
	})

	t.Run("gemini retries transient 429 RESOURCE_EXHAUSTED before output", func(t *testing.T) {
		t.Parallel()
		streamer := &scriptGeminiStreamer{
			fn: func(attempt int32) iter.Seq2[*genai.GenerateContentResponse, error] {
				return func(yield func(*genai.GenerateContentResponse, error) bool) {
					if attempt == 1 {
						yield(nil, genai.APIError{Code: 429, Status: "RESOURCE_EXHAUSTED", Message: "rate limit"})
						return
					}
					yield(geminiTextChunk("gemini-ok"), nil)
				}
			},
		}
		gen := &GeminiGenerator{streamer: streamer, model: "gemini-2.5-flash", providerID: "gemini-apikey", retryBackoffs: []time.Duration{time.Millisecond}}
		ch, err := gen.GenerateContentStream(context.Background(), &GenerateRequest{
			Model:    "gemini-2.5-flash",
			Messages: []Message{{Role: RoleUser, Parts: []Part{{Text: "hi"}}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		var gotText string
		for ev := range ch {
			if ev.Error != nil {
				t.Fatalf("unexpected error: %v", ev.Error)
			}
			gotText += ev.TextDelta
		}
		if streamer.attempts.Load() != 2 || gotText != "gemini-ok" {
			t.Fatalf("attempts=%d text=%q, want 2 and gemini-ok", streamer.attempts.Load(), gotText)
		}
	})

	t.Run("jitteredBackoff stays within +-20%", func(t *testing.T) {
		t.Parallel()
		base := time.Second
		for range 50 {
			got := jitteredBackoff(base)
			if got < 800*time.Millisecond || got > 1200*time.Millisecond {
				t.Fatalf("jitteredBackoff(%v) = %v, out of [800ms, 1200ms]", base, got)
			}
		}
	})
}
