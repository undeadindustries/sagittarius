package provider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
)

type geminiStreamErrCtxKey struct{}

// geminiStreamErrSlot captures the first non-EOF read error returned by an
// HTTP response body during a single Gemini streaming attempt.
//
// google.golang.org/genai@v1.61.0's iterateResponseStream logs bufio.Scanner
// read errors via stdlib log.Printf and exits the iterator without yielding
// rs.r.Err() to callers. Recording the underlying body error at the transport
// seam lets GeminiGenerator.streamOnce distinguish a clean EOF from a dropped
// TCP/HTTP2 stream and feed pre-output failures back into runWithPreOutputRetry.
type geminiStreamErrSlot struct {
	mu  sync.Mutex
	err error
}

func withGeminiStreamErrSlot(ctx context.Context) (context.Context, *geminiStreamErrSlot) {
	slot := &geminiStreamErrSlot{}
	return context.WithValue(ctx, geminiStreamErrCtxKey{}, slot), slot
}

func (s *geminiStreamErrSlot) record(err error) {
	if s == nil || err == nil || errors.Is(err, io.EOF) {
		return
	}
	s.mu.Lock()
	if s.err == nil {
		s.err = err
	}
	s.mu.Unlock()
}

func (s *geminiStreamErrSlot) load() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

type idleConnectionCloser interface {
	CloseIdleConnections()
}

type streamBodyErrTransport struct {
	base               http.RoundTripper
	fallbackIdleCloser idleConnectionCloser
}

func wrapHTTPClientForStreamErrors(hc *http.Client) *http.Client {
	return wrapHTTPClientForStreamErrorsWithIdleCloser(hc, nil)
}

func wrapHTTPClientForStreamErrorsWithIdleCloser(hc *http.Client, fallback idleConnectionCloser) *http.Client {
	if hc == nil {
		return nil
	}
	base := hc.Transport
	if base == nil {
		base = sharedProviderTransport()
	}
	if existing, already := base.(*streamBodyErrTransport); already {
		if fallback == nil || existing.fallbackIdleCloser != nil {
			return hc
		}
		cp := *hc
		cp.Transport = &streamBodyErrTransport{
			base:               existing.base,
			fallbackIdleCloser: fallback,
		}
		return &cp
	}
	cp := *hc
	cp.Transport = &streamBodyErrTransport{
		base:               base,
		fallbackIdleCloser: fallback,
	}
	return &cp
}

func (t *streamBodyErrTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil || resp == nil || resp.Body == nil {
		return resp, err
	}
	slot, _ := req.Context().Value(geminiStreamErrCtxKey{}).(*geminiStreamErrSlot)
	if slot == nil {
		return resp, nil
	}
	resp.Body = &errCapturingReadCloser{
		ReadCloser: resp.Body,
		slot:       slot,
	}
	return resp, nil
}

// CloseIdleConnections forwards idle-socket eviction to the underlying
// transport (or the fallback closer when an auth wrapper such as
// httptransport.authTransport hides CloseIdleConnections) so pre-output
// transport retries still flush stale connections.
func (t *streamBodyErrTransport) CloseIdleConnections() {
	if c, ok := t.base.(idleConnectionCloser); ok {
		c.CloseIdleConnections()
		return
	}
	if t.fallbackIdleCloser != nil {
		t.fallbackIdleCloser.CloseIdleConnections()
	}
}

type errCapturingReadCloser struct {
	io.ReadCloser
	slot   *geminiStreamErrSlot
	closed atomic.Bool
}

func (r *errCapturingReadCloser) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && !r.closed.Load() {
		r.slot.record(err)
	}
	return n, err
}

func (r *errCapturingReadCloser) Close() error {
	r.closed.Store(true)
	return r.ReadCloser.Close()
}
