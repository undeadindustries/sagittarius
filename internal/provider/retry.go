package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"google.golang.org/genai"

	"github.com/undeadindustries/sagittarius/internal/config"
)

const (
	// maxPreOutputRetries bounds automatic retries when a request fails before
	// any model output reaches the caller. Two retries (three total attempts)
	// absorb transient EOF/reset/5xx drops without masking persistent outages.
	maxPreOutputRetries = 2
)

var defaultPreOutputBackoffs = [maxPreOutputRetries]time.Duration{
	time.Second,
	3 * time.Second,
}

// preOutputAttempt is the outcome of one streaming attempt run by
// runWithPreOutputRetry.
type preOutputAttempt struct {
	// emitted must be true once any text, reasoning, or tool-call delta has
	// been sent on the stream channel. Retrying after emitted is true would
	// duplicate output, so runWithPreOutputRetry never retries once emitted.
	emitted bool
	// retryable allows an adapter to opt a provider-specific pre-stream error
	// (such as Anthropic 429/529 or SSE overloaded_error) into the shared retry
	// budget alongside transient transport failures.
	retryable bool
	// retryAfter overrides the default backoff when positive (e.g. Retry-After).
	retryAfter time.Duration
	// onTransportRetry, when non-nil, is called before sleeping when a pre-output
	// attempt fails with a transient transport error (e.g. to flush stale pooled
	// keep-alive sockets after a VPN or Wi-Fi route change).
	onTransportRetry func()
	err              error
}

// runWithPreOutputRetry runs attemptFn and retries up to maxPreOutputRetries
// times when the attempt fails before emitting any model output with a
// transient transport/5xx error (or an explicit retryable outcome). Before each
// retry it emits a RetryNotice on ch so the user sees why the turn paused.
func runWithPreOutputRetry(
	ctx context.Context,
	providerID string,
	ch chan<- StreamResponse,
	backoffs []time.Duration,
	attemptFn func() preOutputAttempt,
) error {
	for retry := 0; ; retry++ {
		res := attemptFn()
		if res.err == nil {
			return nil
		}
		if res.emitted || retry >= maxPreOutputRetries {
			return res.err
		}
		isTransport := isTransientTransportError(res.err)
		if !res.retryable && !isTransport {
			return res.err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if isTransport && res.onTransportRetry != nil {
			res.onTransportRetry()
		}

		notice := formatRetryNotice(providerID, retry+1, maxPreOutputRetries)
		if !sendOrDone(ctx, ch, StreamResponse{RetryNotice: notice}) {
			return ctx.Err()
		}

		wait := res.retryAfter
		if wait <= 0 {
			wait = preOutputBackoff(retry, backoffs)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func preOutputBackoff(retryIdx int, override []time.Duration) time.Duration {
	if retryIdx >= 0 && retryIdx < len(override) {
		return override[retryIdx]
	}
	if retryIdx >= 0 && retryIdx < len(defaultPreOutputBackoffs) {
		return defaultPreOutputBackoffs[retryIdx]
	}
	return defaultPreOutputBackoffs[len(defaultPreOutputBackoffs)-1]
}

func formatRetryNotice(providerID string, attempt, maxRetries int) string {
	label := displayProvider(config.ProviderDisplayID(providerID))
	return fmt.Sprintf("Connection to %s dropped before a reply; retrying (%d of %d).", label, attempt, maxRetries)
}

// isTransientTransportError reports whether err represents a dropped
// connection or transient 5xx failure that is safe to retry before any output
// has been emitted. It never matches 4xx errors, context cancellation, DNS or
// dial-refused failures, or StallError timeouts.
func isTransientTransportError(err error) bool {
	if err == nil {
		return false
	}

	if _, ok := errors.AsType[*StallError](err); ok {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, ErrInvalidAPIKey) ||
		errors.Is(err, ErrQuotaExceeded) ||
		errors.Is(err, ErrModelNotFound) ||
		errors.Is(err, ErrContextOverflow) ||
		errors.Is(err, ErrPayloadTooLarge) {
		return false
	}

	if _, ok := errors.AsType[*net.DNSError](err); ok {
		return false
	}
	if isConnRefusedError(err) {
		return false
	}

	if statusErr, ok := errors.AsType[*httpStatusError](err); ok && statusErr != nil {
		return isTransientHTTPStatus(statusErr.Status)
	}

	if apiErr, ok := errors.AsType[genai.APIError](err); ok {
		return isTransientGeminiAPIError(apiErr)
	}

	if errors.Is(err, io.ErrUnexpectedEOF) || isTransientSyscallError(err) {
		return true
	}

	// Go's http.Client returns *url.Error wrapping io.EOF when the server
	// closes an idle keep-alive connection as a POST is written.
	if urlErr, ok := errors.AsType[*url.Error](err); ok && urlErr != nil && errors.Is(urlErr.Err, io.EOF) {
		return true
	}

	if opErr, ok := errors.AsType[*net.OpError](err); ok {
		return !isNonTransientNetOp(opErr)
	}

	return isTransientTransportMessage(err.Error())
}

func isTransientHTTPStatus(code int) bool {
	switch code {
	case http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func isTransientGeminiAPIError(apiErr genai.APIError) bool {
	if isTransientHTTPStatus(apiErr.Code) {
		return true
	}
	switch strings.ToUpper(strings.TrimSpace(apiErr.Status)) {
	case "INTERNAL", "UNAVAILABLE":
		return true
	default:
		return false
	}
}

func isNonTransientNetOp(opErr *net.OpError) bool {
	if opErr == nil {
		return true
	}
	if _, ok := errors.AsType[*net.DNSError](opErr.Err); ok {
		return true
	}
	if isConnRefusedError(opErr.Err) {
		return true
	}
	return strings.Contains(strings.ToLower(opErr.Error()), "connection refused")
}

func isTransientTransportMessage(msg string) bool {
	lower := strings.ToLower(msg)
	if strings.Contains(lower, "connection refused") || strings.Contains(lower, "no such host") {
		return false
	}
	return strings.Contains(lower, "unexpected eof") ||
		strings.Contains(lower, "connection reset") ||
		strings.Contains(lower, "broken pipe") ||
		strings.Contains(lower, "goaway") ||
		strings.Contains(lower, "stream error:") ||
		strings.Contains(lower, "http2: client connection lost") ||
		strings.Contains(lower, "http2: server sent goaway")
}

func chunkEmitsVisibleOutput(sr StreamResponse) bool {
	return sr.TextDelta != "" || sr.ReasoningDelta != "" || len(sr.ToolCalls) > 0
}
