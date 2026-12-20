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

type streamBodyErrTransport struct {
	base http.RoundTripper
}

func wrapHTTPClientForStreamErrors(hc *http.Client) *http.Client {
	if hc == nil {
		return nil
	}
	base := hc.Transport
	if base == nil {
		base = sharedProviderTransport()
	}
	if _, already := base.(*streamBodyErrTransport); already {
		return hc
	}
	cp := *hc
	cp.Transport = &streamBodyErrTransport{base: base}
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
// transport so pre-output transport retries still flush stale connections.
func (t *streamBodyErrTransport) CloseIdleConnections() {
	type idleCloser interface{ CloseIdleConnections() }
	if c, ok := t.base.(idleCloser); ok {
		c.CloseIdleConnections()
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
