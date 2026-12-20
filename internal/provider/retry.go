package provider

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"google.golang.org/genai"

	"github.com/undeadindustries/sagittarius/internal/config"
)

const (
	// maxPreOutputRetries bounds automatic retries when a request fails before
	// any model output reaches the caller. Two retries (three total attempts)
	// absorb transient EOF/reset/5xx/429 drops without masking persistent outages.
	maxPreOutputRetries = 2
	// maxUnreachableNetworkRetries gives transient route/interface-down errors
	// (ENETUNREACH / EHOSTUNREACH, e.g. laptop wake or VPN switch) a separate
	// extended retry budget without bloating normal 5xx/429 retries.
	maxUnreachableNetworkRetries = 5

	// maxRetryAfterWait caps how long a single retry sleeps for a Retry-After header.
	maxRetryAfterWait = 60 * time.Second
	// maxRetryAfterBailout stops retrying immediately when a server requests a
	// cooldown far beyond an interactive turn budget.
	maxRetryAfterBailout = 2 * time.Minute
	// retryJitterPct bounds randomized jitter applied to default production backoffs.
	retryJitterPct = 20
)

var defaultPreOutputBackoffs = [maxPreOutputRetries]time.Duration{
	time.Second,
	3 * time.Second,
}

var defaultUnreachableNetworkBackoffs = [maxUnreachableNetworkRetries]time.Duration{
	time.Second,
	2 * time.Second,
	4 * time.Second,
	8 * time.Second,
	15 * time.Second,
}

var geminiRetryDelayRE = regexp.MustCompile(`(?i)(?:please\s+retry\s+in|retrydelay["':\s]+)\s*(\d+(?:\.\d+)?)\s*(ms|s)\b`)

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
		isUnreachable := isUnreachableNetworkError(res.err)
		maxRetries := maxPreOutputRetries
		if isUnreachable {
			maxRetries = maxUnreachableNetworkRetries
		}
		if res.emitted || retry >= maxRetries {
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

		notice := formatRetryNotice(providerID, retry+1, maxRetries)
		if !isTransport && res.retryable {
			notice = formatRateLimitRetryNotice(providerID, retry+1, maxRetries)
		}
		if !sendOrDone(ctx, ch, StreamResponse{RetryNotice: notice}) {
			return ctx.Err()
		}

		wait := res.retryAfter
		if wait <= 0 {
			if isUnreachable {
				wait = unreachableNetworkBackoff(retry, backoffs)
			} else {
				wait = preOutputBackoff(retry, backoffs)
			}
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

func unreachableNetworkBackoff(retryIdx int, override []time.Duration) time.Duration {
	if len(override) > 0 {
		if retryIdx >= 0 && retryIdx < len(override) {
			return override[retryIdx]
		}
		return override[len(override)-1]
	}
	var base time.Duration
	if retryIdx >= 0 && retryIdx < len(defaultUnreachableNetworkBackoffs) {
		base = defaultUnreachableNetworkBackoffs[retryIdx]
	} else {
		base = defaultUnreachableNetworkBackoffs[len(defaultUnreachableNetworkBackoffs)-1]
	}
	return jitteredBackoff(base)
}

func preOutputBackoff(retryIdx int, override []time.Duration) time.Duration {
	if retryIdx >= 0 && retryIdx < len(override) {
		return override[retryIdx]
	}
	var base time.Duration
	if retryIdx >= 0 && retryIdx < len(defaultPreOutputBackoffs) {
		base = defaultPreOutputBackoffs[retryIdx]
	} else {
		base = defaultPreOutputBackoffs[len(defaultPreOutputBackoffs)-1]
	}
	return jitteredBackoff(base)
}

func jitteredBackoff(base time.Duration) time.Duration {
	if base <= 0 {
		return base
	}
	spread := base * retryJitterPct / 100
	if spread <= 0 {
		return base
	}
	// Uniformly distributed in [base-spread, base+spread].
	offset := time.Duration(rand.Int64N(int64(2*spread)+1)) - spread
	return base + offset
}

func formatRetryNotice(providerID string, attempt, maxRetries int) string {
	label := displayProvider(config.ProviderDisplayID(providerID))
	return fmt.Sprintf("Connection to %s dropped before a reply; retrying (%d of %d).", label, attempt, maxRetries)
}

func formatRateLimitRetryNotice(providerID string, attempt, maxRetries int) string {
	label := displayProvider(config.ProviderDisplayID(providerID))
	return fmt.Sprintf("%s rate-limited or overloaded; retrying (%d of %d).", label, attempt, maxRetries)
}

// isTLSCertError reports whether err is a permanent TLS certificate verification
// failure that retrying will not fix.
func isTLSCertError(err error) bool {
	if err == nil {
		return false
	}
	if _, ok := errors.AsType[x509.UnknownAuthorityError](err); ok {
		return true
	}
	if _, ok := errors.AsType[x509.CertificateInvalidError](err); ok {
		return true
	}
	if _, ok := errors.AsType[x509.HostnameError](err); ok {
		return true
	}
	if _, ok := errors.AsType[x509.SystemRootsError](err); ok {
		return true
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "x509:") ||
		strings.Contains(lower, "tls: failed to verify") ||
		strings.Contains(lower, "certificate signed by unknown authority") ||
		strings.Contains(lower, "certificate has expired")
}

// isNonRetryableQuotaExhaustion reports whether a 429 error body indicates hard
// billing, credit, or plan exhaustion rather than a transient rate limit.
func isNonRetryableQuotaExhaustion(body string) bool {
	lower := strings.ToLower(body)
	return strings.Contains(lower, "insufficient_quota") ||
		strings.Contains(lower, "exceeded your current quota") ||
		strings.Contains(lower, "credit balance is too low") ||
		strings.Contains(lower, "billing hard limit") ||
		strings.Contains(lower, "payment required") ||
		strings.Contains(lower, "account suspended") ||
		strings.Contains(lower, "freeusagelimiterror") ||
		strings.Contains(lower, "gousagelimiterror") ||
		strings.Contains(lower, "plan limit")
}

// parseRetryAfterDuration parses an HTTP Retry-After header expressed either as
// positive integer seconds or an HTTP-date timestamp.
func parseRetryAfterDuration(raw string) (time.Duration, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	if secs, err := strconv.Atoi(raw); err == nil {
		if secs <= 0 {
			return 0, false
		}
		return time.Duration(secs) * time.Second, true
	}
	if when, err := http.ParseTime(raw); err == nil {
		d := time.Until(when)
		if d > 0 {
			return d, true
		}
	}
	return 0, false
}

// classifyRetryableHTTPStatus decides whether a non-2xx HTTP status should opt
// into pre-output retries without flushing pooled keep-alive connections.
func classifyRetryableHTTPStatus(status int, body, retryAfterHeader string) (retryable bool, retryAfter time.Duration) {
	if status != 529 && (status != http.StatusTooManyRequests || isNonRetryableQuotaExhaustion(body)) {
		return false, 0
	}
	if d, ok := parseRetryAfterDuration(retryAfterHeader); ok {
		if d > maxRetryAfterBailout {
			return false, 0
		}
		if d > maxRetryAfterWait {
			d = maxRetryAfterWait
		}
		return true, d
	}
	return true, 0
}

// parseGeminiRetryDelay extracts a retry duration from Gemini RESOURCE_EXHAUSTED
// messages such as "Please retry in 18.5s" or RetryInfo "retryDelay": "18s".
func parseGeminiRetryDelay(msg string) (time.Duration, bool) {
	m := geminiRetryDelayRE.FindStringSubmatch(msg)
	if len(m) != 3 {
		return 0, false
	}
	val, err := strconv.ParseFloat(m[1], 64)
	if err != nil || val <= 0 {
		return 0, false
	}
	if strings.EqualFold(m[2], "ms") {
		return time.Duration(val * float64(time.Millisecond)), true
	}
	return time.Duration(val * float64(time.Second)), true
}

// isGeminiHardQuotaExhaustion distinguishes permanent/daily Gemini quota
// exhaustion (limit: 0, PerDay, billing/account blocks) from transient
// per-minute RPM/TPM 429s, which on generativelanguage also include the generic
// "You exceeded your current quota" preamble.
func isGeminiHardQuotaExhaustion(msg string) bool {
	lower := strings.ToLower(msg)
	if strings.Contains(lower, "limit: 0") ||
		strings.Contains(lower, "perday") ||
		strings.Contains(lower, "per_day") ||
		strings.Contains(lower, "permonth") ||
		strings.Contains(lower, "per_month") ||
		strings.Contains(lower, "daily limit") ||
		strings.Contains(lower, "credit balance is too low") ||
		strings.Contains(lower, "billing hard limit") ||
		strings.Contains(lower, "payment required") ||
		strings.Contains(lower, "account suspended") {
		return true
	}
	// If Gemini explicitly provides a retry delay or per-minute metric, treat as transient.
	if _, hasDelay := parseGeminiRetryDelay(msg); hasDelay {
		return false
	}
	if strings.Contains(lower, "perminute") ||
		strings.Contains(lower, "per_minute") ||
		strings.Contains(lower, "requests per minute") ||
		strings.Contains(lower, "tokens per minute") {
		return false
	}
	return strings.Contains(lower, "exceeded your current quota")
}

// classifyRetryableGeminiError reports whether a genai SDK error is a transient
// 429 / RESOURCE_EXHAUSTED rate limit safe to retry before any output is emitted,
// along with any server-requested retry delay (capped/bailed out like Retry-After).
func classifyRetryableGeminiError(err error) (retryable bool, retryAfter time.Duration) {
	apiErr, ok := errors.AsType[genai.APIError](err)
	if !ok {
		return false, 0
	}
	isRateLimit := apiErr.Code == http.StatusTooManyRequests ||
		strings.EqualFold(strings.TrimSpace(apiErr.Status), "RESOURCE_EXHAUSTED")
	if !isRateLimit {
		return false, 0
	}
	if isGeminiHardQuotaExhaustion(apiErr.Message) {
		return false, 0
	}
	if d, ok := parseGeminiRetryDelay(apiErr.Message); ok {
		if d > maxRetryAfterBailout {
			return false, 0
		}
		if d > maxRetryAfterWait {
			d = maxRetryAfterWait
		}
		return true, d
	}
	return true, 0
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

	if isTLSCertError(err) {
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
