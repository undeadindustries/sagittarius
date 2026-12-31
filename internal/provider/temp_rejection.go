package provider

import (
	"net/http"
	"strings"
	"sync"
)

const (
	// maxTemperatureRejectionRoutes bounds the in-memory endpoint/model cache
	// so long-lived daemons probing arbitrary endpoints never grow unboundedly.
	maxTemperatureRejectionRoutes = 512
)

// temperatureRejectedError marks a pre-stream client error the server
// attributed to an unsupported temperature parameter, allowing the caller to
// omit temperature and retry once immediately instead of failing the turn.
type temperatureRejectedError struct{ err error }

func (e *temperatureRejectedError) Error() string { return e.err.Error() }
func (e *temperatureRejectedError) Unwrap() error { return e.err }

var temperatureRejectionPhrases = []string{
	"unsupported parameter",
	"unsupported_parameter",
	"unsupported value",
	"unsupported_value",
	"does not support",
	"not supported",
	"unknown parameter",
	"unrecognized request argument",
	"only the default",
	"must be 1",
	"cannot be set",
}

// isUnsupportedTemperatureError reports whether a non-2xx provider response
// rejected the request specifically because a custom temperature was sent.
// It returns false when temperature was not sent so an unrelated 4xx mentioning
// the word cannot trigger a retry loop.
func isUnsupportedTemperatureError(statusCode int, body string, sentTemperature bool) bool {
	if !sentTemperature {
		return false
	}
	if statusCode != http.StatusBadRequest && statusCode != http.StatusUnprocessableEntity {
		return false
	}
	lower := strings.ToLower(body)
	if !strings.Contains(lower, "temperature") {
		return false
	}
	for _, phrase := range temperatureRejectionPhrases {
		if strings.Contains(lower, phrase) {
			return true
		}
	}
	return false
}

// temperatureRejectionCache remembers (endpointURL, model) pairs whose upstream
// server rejected custom temperature with HTTP 400/422 so subsequent turns
// omit temperature up front.
type temperatureRejectionCache struct {
	mu     sync.RWMutex
	routes map[string]struct{}
	order  []string
}

var rejectedTemperatureRoutes = &temperatureRejectionCache{
	routes: make(map[string]struct{}),
}

func temperatureRejectionKey(targetURL, model string) string {
	return strings.ToLower(strings.TrimSpace(targetURL)) + "\x00" + strings.ToLower(strings.TrimSpace(model))
}

func isTemperatureRejectedRoute(targetURL, model string) bool {
	return rejectedTemperatureRoutes.has(targetURL, model)
}

func recordTemperatureRejectedRoute(targetURL, model string) {
	rejectedTemperatureRoutes.add(targetURL, model)
}

func (c *temperatureRejectionCache) has(targetURL, model string) bool {
	key := temperatureRejectionKey(targetURL, model)
	c.mu.RLock()
	_, ok := c.routes[key]
	c.mu.RUnlock()
	return ok
}

func (c *temperatureRejectionCache) add(targetURL, model string) {
	key := temperatureRejectionKey(targetURL, model)
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.routes[key]; exists {
		return
	}
	if len(c.order) >= maxTemperatureRejectionRoutes {
		evict := c.order[0]
		copy(c.order, c.order[1:])
		c.order = c.order[:len(c.order)-1]
		delete(c.routes, evict)
	}
	c.routes[key] = struct{}{}
	c.order = append(c.order, key)
}

func (c *temperatureRejectionCache) reset() {
	c.mu.Lock()
	c.routes = make(map[string]struct{})
	c.order = nil
	c.mu.Unlock()
}
