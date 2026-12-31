package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
)

// OpenAIResponsesGenerator streams content from the OpenAI Responses API.
type OpenAIResponsesGenerator struct {
	client               *http.Client
	url                  string
	model                string
	timeout              time.Duration
	bearer               string
	reasoningEffort      string
	useResponseChaining  bool
	temperature          *float64
	systemPromptOverride string
	toolsEnabled         bool
	// chainMu guards lastResponseID, the Responses API previous_response_id used
	// for response chaining. It is per-generator (not a process global) so two
	// logical sessions — or a provider switch that builds a fresh generator —
	// never chain off each other's response id. GeneratorCache keys instances by
	// connection params, so this id stays correctly scoped across mode switches
	// that return to the same provider/model.
	chainMu        sync.Mutex
	lastResponseID string
	// summaryUnsupported latches when an endpoint rejects reasoning.summary.
	// Azure deployments and OpenAI-compatible gateways lag the upstream schema,
	// and a rejected field would otherwise fail every subsequent turn. Atomic
	// rather than chainMu-guarded: it is read while building each request body,
	// which happens outside that lock.
	summaryUnsupported atomic.Bool
	// providerID, connectTimeout, and firstTokenTimeout drive the stall guard
	// (see stallGuard). Zero budgets disable that stage.
	providerID        string
	connectTimeout    time.Duration
	firstTokenTimeout time.Duration
	retryBackoffs     []time.Duration
}

// OpenAIResponsesConfig holds runtime options for an OpenAIResponsesGenerator.
type OpenAIResponsesConfig struct {
	BaseURL              string
	Model                string
	Timeout              time.Duration
	Bearer               string
	ReasoningEffort      string
	UseResponseChaining  bool
	Temperature          *float64
	SystemPromptOverride string
	ToolsEnabled         bool
	HTTPClient           *http.Client
	// ProviderID names the provider in stall errors.
	ProviderID        string
	ConnectTimeout    time.Duration
	FirstTokenTimeout time.Duration
}

// NewOpenAIResponsesGenerator constructs an OpenAIResponsesGenerator.
func NewOpenAIResponsesGenerator(cfg OpenAIResponsesConfig) (*OpenAIResponsesGenerator, error) {
	if strings.TrimSpace(cfg.BaseURL) == "" {
		return nil, fmt.Errorf("openai responses generator: base url is required")
	}
	if cfg.Model == "" {
		return nil, fmt.Errorf("openai responses generator: model is required")
	}
	client := cfg.HTTPClient
	if client == nil {
		client = newProviderHTTPClient()
	}
	return &OpenAIResponsesGenerator{
		client:               client,
		url:                  ResponsesURL(cfg.BaseURL),
		model:                cfg.Model,
		timeout:              cfg.Timeout,
		bearer:               cfg.Bearer,
		reasoningEffort:      cfg.ReasoningEffort,
		useResponseChaining:  cfg.UseResponseChaining,
		temperature:          cfg.Temperature,
		systemPromptOverride: cfg.SystemPromptOverride,
		toolsEnabled:         cfg.ToolsEnabled,
		providerID:           cfg.ProviderID,
		connectTimeout:       cfg.ConnectTimeout,
		firstTokenTimeout:    cfg.FirstTokenTimeout,
	}, nil
}

// GenerateContentStream implements ContentGenerator.
func (g *OpenAIResponsesGenerator) GenerateContentStream(
	ctx context.Context,
	req *GenerateRequest,
) (<-chan StreamResponse, error) {
	if req == nil {
		return nil, fmt.Errorf("generate content stream: request is required")
	}
	if len(req.Messages) == 0 {
		return nil, fmt.Errorf("generate content stream: at least one message is required")
	}
	if err := g.assertModelOrLocalhost(); err != nil {
		return nil, err
	}

	model := g.model
	if req.Model != "" {
		model = req.Model
	}

	body, sentTemperature, err := g.buildRequestBody(req, model, true)
	if err != nil {
		return nil, fmt.Errorf("encode responses request: %w", err)
	}

	ch := make(chan StreamResponse)
	go func() {
		defer close(ch)
		summaryFallbackUsed := false
		tempFallbackUsed := false
		err := runWithPreOutputRetry(ctx, g.providerID, ch, g.retryBackoffs, func() preOutputAttempt {
			var res preOutputAttempt
			for {
				res = g.streamOnce(ctx, body, sentTemperature, ch)
				if !summaryFallbackUsed {
					if _, ok := errors.AsType[*reasoningSummaryRejectedError](res.err); ok {
						g.summaryUnsupported.Store(true)
						summaryFallbackUsed = true
						if nextBody, nextSentTemp, buildErr := g.buildRequestBody(req, model, true); buildErr == nil {
							body = nextBody
							sentTemperature = nextSentTemp
							continue
						}
					}
				}
				if !tempFallbackUsed && sentTemperature {
					if _, ok := errors.AsType[*temperatureRejectedError](res.err); ok {
						recordTemperatureRejectedRoute(g.url, model)
						tempFallbackUsed = true
						if nextBody, nextSentTemp, buildErr := g.buildRequestBody(req, model, true); buildErr == nil {
							body = nextBody
							sentTemperature = nextSentTemp
							continue
						}
					}
				}
				break
			}
			res.onTransportRetry = func() { closeIdleConnections(g.client) }
			return res
		})
		if err != nil {
			if g.useResponseChaining {
				g.setLastResponseID("")
			}
			sendOrDone(ctx, ch, StreamResponse{Error: err})
		}
	}()
	return ch, nil
}

// setLastResponseID stores the trailing Responses API response id for chaining.
// ResetResponseChain forgets the server-side previous_response_id so the next
// request starts a fresh server-side conversation. The caller must invoke it
// whenever the client-side history is replaced out-of-band (a session switch or
// /clear): a chained id would otherwise send the new history on top of the
// old conversation's server state.
func (g *OpenAIResponsesGenerator) ResetResponseChain() {
	g.setLastResponseID("")
}

func (g *OpenAIResponsesGenerator) setLastResponseID(id string) {
	g.chainMu.Lock()
	g.lastResponseID = strings.TrimSpace(id)
	g.chainMu.Unlock()
}

// lastID returns the stored response id for chaining the next request.
func (g *OpenAIResponsesGenerator) lastID() string {
	g.chainMu.Lock()
	defer g.chainMu.Unlock()
	return g.lastResponseID
}

func (g *OpenAIResponsesGenerator) streamOnce(ctx context.Context, body []byte, sentTemperature bool, ch chan<- StreamResponse) (res preOutputAttempt) {
	streamCtx := ctx
	if g.timeout > 0 {
		var cancel context.CancelFunc
		streamCtx, cancel = context.WithTimeout(ctx, g.timeout)
		defer cancel()
	}
	guard := newStallGuard(streamCtx, g.providerID, g.connectTimeout, g.firstTokenTimeout)
	defer guard.stop()
	defer func() { res.err = guard.classify(res.err) }()
	streamCtx = guard.ctx

	guard.armConnect()
	resp, err := postSSE(streamCtx, g.client, g.url, g.bearer, body)
	if err != nil {
		return preOutputAttempt{err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	guard.headersReceived()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		preview := readBodyPreview(resp.Body, 2048)
		mapped := mapHTTPError(resp.StatusCode, preview)
		if g.rejectedSummary(resp.StatusCode, preview) {
			return preOutputAttempt{err: &reasoningSummaryRejectedError{err: mapped}}
		}
		if isUnsupportedTemperatureError(resp.StatusCode, preview, sentTemperature) {
			return preOutputAttempt{err: &temperatureRejectedError{err: mapped}}
		}
		retryable, retryAfter := classifyRetryableHTTPStatus(resp.StatusCode, preview, resp.Header.Get("Retry-After"))
		return preOutputAttempt{
			retryable:  retryable,
			retryAfter: retryAfter,
			err:        mapped,
		}
	}

	contentType := resp.Header.Get("Content-Type")
	if !isSSEContentType(contentType) {
		preview := readBodyPreview(resp.Body, 2048)
		return preOutputAttempt{err: fmt.Errorf("provider at %s returned unexpected Content-Type %q (expected text/event-stream). Body preview: %s",
			g.url, contentType, preview)}
	}

	emitted := false
	state := NewResponsesSseMapperState()
	err = scanResponsesSSE(resp.Body, state, guard.firstOutput, func(chunk StreamResponse) bool {
		if chunkEmitsVisibleOutput(chunk) {
			emitted = true
		}
		return sendOrDone(streamCtx, ch, chunk)
	})
	if err != nil {
		return preOutputAttempt{emitted: emitted, err: err}
	}
	if state.Completed && state.ResponseID != "" && g.useResponseChaining {
		g.setLastResponseID(state.ResponseID)
	}
	return preOutputAttempt{emitted: emitted}
}

// reasoningSummaryRejectedError marks a pre-stream client error the server
// attributed to the reasoning.summary field, so the caller can drop that field
// and retry instead of failing the turn.
type reasoningSummaryRejectedError struct{ err error }

func (e *reasoningSummaryRejectedError) Error() string { return e.err.Error() }
func (e *reasoningSummaryRejectedError) Unwrap() error { return e.err }

// rejectedSummary reports whether a non-2xx response blames reasoning.summary.
// It answers false once the field has been dropped, so an unrelated 4xx that
// merely mentions the word cannot be mistaken for a second rejection.
func (g *OpenAIResponsesGenerator) rejectedSummary(status int, body string) bool {
	if status < 400 || status >= 500 || g.summaryUnsupported.Load() {
		return false
	}
	return strings.Contains(strings.ToLower(body), "summary")
}

// DebugWireRequest implements WireRequestDebugger: it builds the Responses API
// request body exactly as GenerateContentStream would and returns it as indented
// JSON for /chat debug.
func (g *OpenAIResponsesGenerator) DebugWireRequest(req *GenerateRequest) ([]byte, error) {
	if req == nil {
		return nil, fmt.Errorf("debug wire request: request is required")
	}
	model := g.model
	if req.Model != "" {
		model = req.Model
	}
	body, _, err := g.buildRequestBody(req, model, true)
	if err != nil {
		return nil, err
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, body, "", "  "); err != nil {
		return body, nil // fall back to compact body rather than failing debug
	}
	return pretty.Bytes(), nil
}

func (g *OpenAIResponsesGenerator) buildRequestBody(req *GenerateRequest, model string, stream bool) ([]byte, bool, error) {
	plan := BuildResponsesRequestPlan(req, g.toolsEnabled)
	input := plan.Input
	previousID := ""
	if g.useResponseChaining {
		previousID = g.lastID()
		if previousID != "" {
			input = TrimInputForChaining(plan.Input)
		}
	}

	instructions := plan.Instructions
	if g.systemPromptOverride != "" {
		instructions = g.systemPromptOverride
	}

	temp := req.Temperature
	if temp == nil {
		if _, omit, matched := config.ModelTemperatureRule(model); !matched || !omit {
			temp = g.temperature
		}
	}
	if isTemperatureRejectedRoute(g.url, model) {
		temp = nil
	}

	body := responsesRequestBody{
		Model:       model,
		Input:       input,
		Stream:      stream,
		Tools:       plan.Tools,
		Temperature: temp,
	}
	if instructions != "" {
		body.Instructions = instructions
	}
	// req.Reasoning (resolved fresh per round by Runner.buildGenerateRequest
	// via config.ResolveReasoningRequest) wins over the generator's
	// construction-time effort, which remains the fallback for callers that
	// build a GenerateRequest directly (DebugWireRequest, tests) without
	// going through the Runner.
	effort := strings.TrimSpace(g.reasoningEffort)
	if req.Reasoning != nil && req.Reasoning.Effort != "" {
		effort = req.Reasoning.Effort
	}
	if effort != "" {
		body.Reasoning = &responsesReasoning{Effort: effort}
		// Ask for the reasoning summary unless this effort suppresses thinking
		// outright, or an earlier round proved the endpoint rejects the field.
		if !effortSuppressesReasoning(effort) && !g.summaryUnsupported.Load() {
			body.Reasoning.Summary = responsesReasoningSummaryAuto
		}
	}
	if g.useResponseChaining && previousID != "" {
		body.PreviousResponseID = previousID
	}
	raw, err := json.Marshal(body)
	return raw, body.Temperature != nil, err
}

func (g *OpenAIResponsesGenerator) assertModelOrLocalhost() error {
	if g.model != "local-model" {
		return nil
	}
	u, err := http.NewRequest(http.MethodGet, g.url, nil)
	if err != nil {
		return nil
	}
	host := strings.ToLower(u.URL.Hostname())
	host = strings.Trim(host, "[]")
	if isLocalResponsesHost(host) {
		return nil
	}
	return fmt.Errorf(
		"no model configured for Responses API provider at %s. Set a model with /model <name> or /provider set <id> model <name>",
		g.url,
	)
}

func isLocalResponsesHost(host string) bool {
	if host == "localhost" || host == "127.0.0.1" || host == "::1" {
		return true
	}
	if strings.HasPrefix(host, "10.") || strings.HasPrefix(host, "192.168.") {
		return true
	}
	if strings.HasSuffix(host, ".local") {
		return true
	}
	parts := strings.Split(host, ".")
	if len(parts) == 4 && parts[0] == "172" {
		second := 0
		_, _ = fmt.Sscanf(parts[1], "%d", &second)
		if second >= 16 && second <= 31 {
			return true
		}
	}
	return false
}

// responsesEventIsOutput reports whether a Responses SSE event shows the model
// producing something. Only the two lifecycle events sent before generation
// starts are excluded; function-call argument deltas count even though they
// are buffered until the item completes.
func responsesEventIsOutput(eventType string) bool {
	switch eventType {
	case "", "response.created", "response.in_progress":
		return false
	default:
		return true
	}
}

// scanResponsesSSE maps a Responses SSE body to stream chunks. onOutput (may
// be nil) fires on each event that shows model progress, for the stall guard.
func scanResponsesSSE(
	r io.Reader,
	state *ResponsesSseMapperState,
	onOutput func(),
	onChunk func(StreamResponse) bool,
) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 || line[0] == ':' {
			continue
		}
		if bytes.Equal(line, sseDataDoneLine) {
			return nil
		}
		payload, ok := bytes.CutPrefix(line, sseDataSpacePrefix)
		if !ok {
			continue
		}

		var event ResponsesSseEvent
		if err := json.Unmarshal(payload, &event); err != nil {
			continue
		}
		if onOutput != nil && responsesEventIsOutput(event.Type) {
			onOutput()
		}

		chunks, err := MapResponsesSseEvent(event, state)
		if err != nil {
			return err
		}
		for _, chunk := range chunks {
			if !onChunk(chunk) {
				return nil
			}
		}
	}
	return scanner.Err()
}

// EncodeResponsesRequestBody exposes the request body for httptest assertions.
func EncodeResponsesRequestBody(g *OpenAIResponsesGenerator, req *GenerateRequest, model string) (map[string]any, error) {
	raw, _, err := g.buildRequestBody(req, model, true)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}
