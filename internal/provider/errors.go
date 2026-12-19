package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"google.golang.org/genai"
)

// ErrInvalidAPIKey indicates the provider rejected the configured key.
var ErrInvalidAPIKey = errors.New("invalid api key")

// ErrQuotaExceeded indicates a rate or quota limit was hit.
var ErrQuotaExceeded = errors.New("quota exceeded")

// ErrModelNotFound indicates the requested model id is unavailable.
var ErrModelNotFound = errors.New("model not found")

// ErrContextOverflow indicates the request exceeded the provider's context window.
var ErrContextOverflow = errors.New("context length exceeded")

// ErrProviderOverloaded indicates the provider returned HTTP 529 or an overload error.
var ErrProviderOverloaded = errors.New("provider overloaded")

// ErrPayloadTooLarge indicates the provider rejected the request with HTTP 413.
var ErrPayloadTooLarge = errors.New("request payload too large")

// httpStatusError preserves the numeric HTTP status code from non-2xx
// responses that do not map to a sentinel error, so retry logic can distinguish
// transient 5xx responses from permanent 4xx rejections without parsing strings.
type httpStatusError struct {
	Status  int
	Message string
}

func (e *httpStatusError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("provider request failed (HTTP %d): %s", e.Status, e.Message)
	}
	return fmt.Sprintf("provider request failed: HTTP %d", e.Status)
}

// ContextOverflowError is a context-window rejection that carries the
// provider-reported prompt size and window limit when stated in the error
// message. The exact counts let the runner recalibrate its token estimator and
// truncate to a precise target instead of blindly halving history.
type ContextOverflowError struct {
	Actual int   // provider-counted input tokens, 0 when not stated
	Limit  int   // provider context window, 0 when not stated
	Err    error // underlying formatted error shown to the user
}

// Error returns the underlying user-facing error message.
func (e *ContextOverflowError) Error() string {
	if e == nil || e.Err == nil {
		return ErrContextOverflow.Error()
	}
	return e.Err.Error()
}

// Unwrap exposes both ErrContextOverflow and the underlying error to errors.Is/As.
func (e *ContextOverflowError) Unwrap() []error {
	if e == nil || e.Err == nil {
		return []error{ErrContextOverflow}
	}
	return []error{ErrContextOverflow, e.Err}
}

// OverflowTokens extracts the provider-reported prompt size and context window
// from err when available. ok is true when at least Actual or Limit is positive.
func OverflowTokens(err error) (actual, limit int, ok bool) {
	if err == nil {
		return 0, 0, false
	}
	if overErr, ok := errors.AsType[*ContextOverflowError](err); ok && overErr != nil && (overErr.Actual > 0 || overErr.Limit > 0) {
		return overErr.Actual, overErr.Limit, true
	}
	actual, limit = parseOverflowTokens(err.Error())
	return actual, limit, actual > 0 || limit > 0
}

var (
	// Gemini: "The input token count exceeds the maximum number of tokens allowed (1048576); input token count: 1075339."
	// Also handles "(1048576)" limit + "input token count (1075339)" variants.
	reGeminiAllowedLimit = regexp.MustCompile(`(?i)maximum number of tokens allowed\s*\((\d+)\)`)
	reGeminiActualInput  = regexp.MustCompile(`(?i)input token count[:\s(]+(\d+)`)

	// OpenAI / OpenRouter / vLLM:
	// "maximum context length is 128000 tokens. However, your messages resulted in 130000 tokens"
	// "maximum context length is 32768 tokens ... you requested 40000 tokens"
	// vLLM phrases the actual count as input tokens:
	// "maximum context length is 32768 tokens. However, your request has 40000 input tokens."
	// "... maximum context length is 32768 tokens and your request has 30000 input tokens (4096 > 32768 - 30000)"
	// Without the vLLM branch the actual count parses as 0 and overflow
	// recovery cannot size its truncation target from the real prompt.
	// Exactly one of the two capture groups matches; see openAIActualTokens.
	reOpenAILimit  = regexp.MustCompile(`(?i)maximum context length is\s+(\d+)`)
	reOpenAIActual = regexp.MustCompile(`(?i)(?:(?:resulted in|you requested|passed)\s+(\d+)\s+tokens|(?:has|with)\s+(\d+)\s+input\s+tokens)`)

	// Anthropic / OpenRouter:
	// "prompt is too long: 210000 tokens > 200000 maximum"
	reAnthropicPair = regexp.MustCompile(`(?i)prompt is too long:\s*(\d+)\s*tokens\s*>\s*(\d+)`)

	// Generic vLLM / llama-server:
	// "45000 tokens exceeds the context window of 32768"
	reExceedsWindowPair = regexp.MustCompile(`(?i)(\d+)\s*tokens?\s+exceeds\s+(?:the\s+)?(?:maximum\s+)?context\s+(?:window|length)(?:\s+of)?\s+(\d+)`)
)

func parseOverflowTokens(msg string) (actual, limit int) {
	if m := reGeminiAllowedLimit.FindStringSubmatch(msg); len(m) == 2 {
		limit = parsePositiveInt(m[1])
	}
	if m := reGeminiActualInput.FindStringSubmatch(msg); len(m) == 2 {
		actual = parsePositiveInt(m[1])
	}
	if actual > 0 || limit > 0 {
		return actual, limit
	}

	if m := reAnthropicPair.FindStringSubmatch(msg); len(m) == 3 {
		return parsePositiveInt(m[1]), parsePositiveInt(m[2])
	}
	if m := reExceedsWindowPair.FindStringSubmatch(msg); len(m) == 3 {
		return parsePositiveInt(m[1]), parsePositiveInt(m[2])
	}

	if m := reOpenAILimit.FindStringSubmatch(msg); len(m) == 2 {
		limit = parsePositiveInt(m[1])
	}
	actual = openAIActualTokens(msg)
	return actual, limit
}

// openAIActualTokens extracts the prompt token count from OpenAI-style and
// vLLM-style overflow messages. reOpenAIActual has one capture group per
// phrasing family, so the first non-empty group wins.
func openAIActualTokens(msg string) int {
	m := reOpenAIActual.FindStringSubmatch(msg)
	if len(m) == 0 {
		return 0
	}
	for _, g := range m[1:] {
		if g != "" {
			return parsePositiveInt(g)
		}
	}
	return 0
}

func parsePositiveInt(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

func wrapContextOverflow(msg string) error {
	actual, limit := parseOverflowTokens(msg)
	return &ContextOverflowError{
		Actual: actual,
		Limit:  limit,
		Err:    fmt.Errorf("%w: %s", ErrContextOverflow, msg),
	}
}

// IsContextOverflow reports whether err indicates the request exceeded the
// provider's context window.
func IsContextOverflow(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrContextOverflow) {
		return true
	}
	return isOverflowMessage(strings.ToLower(err.Error()))
}

func isOverflowMessage(lower string) bool {
	return strings.Contains(lower, "context length") ||
		strings.Contains(lower, "context_length_exceeded") ||
		strings.Contains(lower, "maximum context") ||
		strings.Contains(lower, "prompt is too long") ||
		strings.Contains(lower, "too many tokens") ||
		strings.Contains(lower, "exceeds the context window") ||
		strings.Contains(lower, "maximum context length") ||
		strings.Contains(lower, "context window is") ||
		strings.Contains(lower, "request is too large for model") ||
		strings.Contains(lower, "input is too long") ||
		strings.Contains(lower, "token limit exceeded") ||
		strings.Contains(lower, "exceeded token limit") ||
		strings.Contains(lower, "exceeds the maximum number of tokens") ||
		(strings.Contains(lower, "input token count") && strings.Contains(lower, "exceed"))
}

// MapAPIError converts genai transport errors into user-facing provider errors.
func MapAPIError(err error) error {
	if err == nil {
		return nil
	}

	if apiErr, ok := errors.AsType[genai.APIError](err); ok {
		return mapAPIError(apiErr)
	}

	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "api key not valid"),
		strings.Contains(msg, "invalid api key"),
		strings.Contains(msg, "api_key_invalid"):
		return fmt.Errorf("%w: check GEMINI_API_KEY or GOOGLE_API_KEY, or open /providers to set a key",
			ErrInvalidAPIKey)
	case strings.Contains(msg, "quota"),
		strings.Contains(msg, "rate limit"),
		strings.Contains(msg, "resource_exhausted"):
		return fmt.Errorf("%w: try again later or check your Gemini API quota", ErrQuotaExceeded)
	case strings.Contains(msg, "not found"),
		strings.Contains(msg, "model") && strings.Contains(msg, "404"):
		return fmt.Errorf("%w: verify the model name in settings or /model", ErrModelNotFound)
	case isOverflowMessage(msg):
		return wrapContextOverflow(err.Error())
	}

	return fmt.Errorf("gemini request failed: %w", err)
}

func mapAPIError(apiErr genai.APIError) error {
	status := strings.ToUpper(strings.TrimSpace(apiErr.Status))
	msg := strings.TrimSpace(apiErr.Message)

	switch apiErr.Code {
	case 401, 403:
		if msg == "" {
			msg = "the API key was rejected"
		}
		return fmt.Errorf("%w: %s. Set GEMINI_API_KEY or GOOGLE_API_KEY, or open /providers to set a key",
			ErrInvalidAPIKey, msg)
	case 404:
		if msg == "" {
			msg = "the requested model was not found"
		}
		return fmt.Errorf("%w: %s", ErrModelNotFound, msg)
	case 429:
		if msg == "" {
			msg = "quota or rate limit exceeded"
		}
		return fmt.Errorf("%w: %s", ErrQuotaExceeded, msg)
	}

	switch status {
	case "INVALID_ARGUMENT":
		if strings.Contains(strings.ToLower(msg), "api key") {
			return fmt.Errorf("%w: %s", ErrInvalidAPIKey, msg)
		}
		if isOverflowMessage(strings.ToLower(msg)) {
			return wrapContextOverflow(msg)
		}
	case "NOT_FOUND":
		return fmt.Errorf("%w: %s", ErrModelNotFound, msg)
	case "RESOURCE_EXHAUSTED":
		return fmt.Errorf("%w: %s", ErrQuotaExceeded, msg)
	}

	if msg != "" {
		return fmt.Errorf("gemini api error (%d %s): %s", apiErr.Code, status, msg)
	}
	return fmt.Errorf("gemini api error (%d): %w", apiErr.Code, apiErr)
}

func mapHTTPError(status int, body string) error {
	msg := extractHTTPErrorMessage(body)
	lower := strings.ToLower(msg)
	switch status {
	case 401, 403:
		if msg == "" {
			msg = "the API key was rejected"
		}
		return fmt.Errorf("%w: %s", ErrInvalidAPIKey, msg)
	case 404:
		if msg == "" {
			msg = "the requested model was not found"
		}
		return fmt.Errorf("%w: %s", ErrModelNotFound, msg)
	case 413:
		if msg == "" {
			msg = "request payload too large"
		}
		if isOverflowMessage(lower) {
			return wrapContextOverflow(msg)
		}
		return fmt.Errorf("%w: %s", ErrPayloadTooLarge, msg)
	case 429:
		if msg == "" {
			msg = "quota or rate limit exceeded"
		}
		return fmt.Errorf("%w: %s", ErrQuotaExceeded, msg)
	case 529:
		if msg == "" {
			msg = "provider is temporarily overloaded"
		}
		return fmt.Errorf("%w: %s", ErrProviderOverloaded, msg)
	}
	if strings.Contains(lower, "invalid api key") || strings.Contains(lower, "incorrect api key") {
		return fmt.Errorf("%w: %s", ErrInvalidAPIKey, msg)
	}
	if isOverflowMessage(lower) {
		return wrapContextOverflow(msg)
	}
	return &httpStatusError{Status: status, Message: msg}
}

func mapHTTPTransportError(err error) error {
	if err == nil {
		return nil
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "connection refused"),
		strings.Contains(msg, "no such host"),
		strings.Contains(msg, "timeout"),
		strings.Contains(msg, "deadline exceeded"):
		return fmt.Errorf("cannot reach provider endpoint: %w", err)
	default:
		return fmt.Errorf("provider request failed: %w", err)
	}
}

// extractHTTPErrorMessage pulls a concise error message from common JSON API
// error envelopes ({error: {message}}, {message}, {detail}) and falls back to
// the trimmed body when the response is plain text or unparseable.
func extractHTTPErrorMessage(body string) string {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" || !strings.HasPrefix(trimmed, "{") {
		return trimmed
	}
	var env struct {
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
		Detail  string `json:"detail"`
	}
	if err := json.Unmarshal([]byte(trimmed), &env); err == nil {
		if env.Error != nil && strings.TrimSpace(env.Error.Message) != "" {
			return strings.TrimSpace(env.Error.Message)
		}
		if strings.TrimSpace(env.Message) != "" {
			return strings.TrimSpace(env.Message)
		}
		if strings.TrimSpace(env.Detail) != "" {
			return strings.TrimSpace(env.Detail)
		}
	}
	return trimmed
}
