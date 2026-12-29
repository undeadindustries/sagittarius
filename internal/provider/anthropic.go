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
	"time"
)

// AnthropicGenerator streams content from the native Anthropic Messages API.
type AnthropicGenerator struct {
	client               *http.Client
	url                  string
	urlForModel          func(model string) (string, error)
	vertexMode           bool
	mapHTTPError         func(statusCode int, bodyPreview string) error
	model                string
	timeout              time.Duration
	bearer               string
	workspaceID          string
	systemPromptOverride string
	toolsEnabled         bool
	defaultMaxTokens     int
	thinkingTypes        []string
	supportedEfforts     []string
	providerID           string
	connectTimeout       time.Duration
	firstTokenTimeout    time.Duration
	retryBackoffs        []time.Duration
}

// AnthropicConfig holds runtime options for an AnthropicGenerator.
type AnthropicConfig struct {
	BaseURL              string
	URLForModel          func(model string) (string, error)
	VertexMode           bool
	MapHTTPError         func(statusCode int, bodyPreview string) error
	Model                string
	Timeout              time.Duration
	Bearer               string
	WorkspaceID          string
	SystemPromptOverride string
	ToolsEnabled         bool
	DefaultMaxTokens     int
	ThinkingTypes        []string
	SupportedEfforts     []string
	HTTPClient           *http.Client
	ProviderID           string
	ConnectTimeout       time.Duration
	FirstTokenTimeout    time.Duration
}

// NewAnthropicGenerator constructs an AnthropicGenerator.
func NewAnthropicGenerator(cfg AnthropicConfig) (*AnthropicGenerator, error) {
	if strings.TrimSpace(cfg.BaseURL) == "" && cfg.URLForModel == nil {
		return nil, fmt.Errorf("anthropic generator: base url is required")
	}
	if strings.TrimSpace(cfg.Model) == "" && cfg.URLForModel == nil {
		return nil, fmt.Errorf("anthropic generator: model is required")
	}
	client := cfg.HTTPClient
	if client == nil {
		client = newProviderHTTPClient()
	}
	var staticURL string
	if strings.TrimSpace(cfg.BaseURL) != "" {
		staticURL = MessagesURL(cfg.BaseURL)
	}
	return &AnthropicGenerator{
		client:               client,
		url:                  staticURL,
		urlForModel:          cfg.URLForModel,
		vertexMode:           cfg.VertexMode,
		mapHTTPError:         cfg.MapHTTPError,
		model:                cfg.Model,
		timeout:              cfg.Timeout,
		bearer:               cfg.Bearer,
		workspaceID:          strings.TrimSpace(cfg.WorkspaceID),
		systemPromptOverride: cfg.SystemPromptOverride,
		toolsEnabled:         cfg.ToolsEnabled,
		defaultMaxTokens:     cfg.DefaultMaxTokens,
		thinkingTypes:        append([]string(nil), cfg.ThinkingTypes...),
		supportedEfforts:     append([]string(nil), cfg.SupportedEfforts...),
		providerID:           cfg.ProviderID,
		connectTimeout:       cfg.ConnectTimeout,
		firstTokenTimeout:    cfg.FirstTokenTimeout,
	}, nil
}

// GenerateContentStream implements ContentGenerator.
func (g *AnthropicGenerator) GenerateContentStream(
	ctx context.Context,
	req *GenerateRequest,
) (<-chan StreamResponse, error) {
	if req == nil {
		return nil, fmt.Errorf("generate content stream: request is required")
	}
	if len(req.Messages) == 0 {
		return nil, fmt.Errorf("generate content stream: at least one message is required")
	}

	model := g.model
	if req.Model != "" {
		model = req.Model
	}
	targetURL, err := g.resolveURL(model)
	if err != nil {
		return nil, err
	}
	plan, body, err := g.buildRequestPlan(req, model)
	if err != nil {
		return nil, fmt.Errorf("encode anthropic request: %w", err)
	}

	ch := make(chan StreamResponse)
	go func() {
		defer close(ch)
		if err := g.streamWithRetry(ctx, targetURL, plan, body, ch); err != nil {
			sendOrDone(ctx, ch, StreamResponse{Error: err})
		}
	}()
	return ch, nil
}

func (g *AnthropicGenerator) resolveURL(model string) (string, error) {
	if g.urlForModel != nil {
		u, err := g.urlForModel(model)
		if err != nil {
			return "", err
		}
		return u, nil
	}
	return g.url, nil
}

// DebugWireRequest implements WireRequestDebugger for /chat debug.
func (g *AnthropicGenerator) DebugWireRequest(req *GenerateRequest) ([]byte, error) {
	if req == nil {
		return nil, fmt.Errorf("debug wire request: request is required")
	}
	model := g.model
	if req.Model != "" {
		model = req.Model
	}
	_, body, err := g.buildRequestPlan(req, model)
	if err != nil {
		return nil, err
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, body, "", "  "); err != nil {
		return body, nil
	}
	return pretty.Bytes(), nil
}

func (g *AnthropicGenerator) buildRequestPlan(req *GenerateRequest, model string) (AnthropicRequestPlan, []byte, error) {
	cloned := *req
	cloned.Model = model
	opts := AnthropicPlanOptions{
		ToolsEnabled:         g.toolsEnabled,
		SystemPromptOverride: g.systemPromptOverride,
		VertexMode:           g.vertexMode,
	}
	if req.ModelMaxOutputTokens > 0 || len(req.ModelThinkingTypes) > 0 || len(req.ModelSupportedEfforts) > 0 {
		opts.DefaultMaxTokens = req.ModelMaxOutputTokens
		opts.ThinkingTypes = req.ModelThinkingTypes
		opts.SupportedEfforts = req.ModelSupportedEfforts
	} else if model == g.model || g.model == "" {
		opts.DefaultMaxTokens = g.defaultMaxTokens
		opts.ThinkingTypes = g.thinkingTypes
		opts.SupportedEfforts = g.supportedEfforts
	}
	plan := BuildAnthropicRequestPlan(&cloned, opts)
	body, err := json.Marshal(plan.Body)
	return plan, body, err
}

func (g *AnthropicGenerator) streamWithRetry(ctx context.Context, targetURL string, plan AnthropicRequestPlan, body []byte, ch chan<- StreamResponse) error {
	fallbackUsed := false
	return runWithPreOutputRetry(ctx, g.providerID, ch, g.retryBackoffs, func() preOutputAttempt {
		beta := ""
		if plan.IncludeBindingBeta && !g.vertexMode {
			beta = AnthropicThinkingBindingBeta
		}
		res, thinkingErrBody := g.streamOnce(ctx, targetURL, body, beta, ch)
		if thinkingErrBody != "" && !fallbackUsed {
			if nextPlan, changed := stripAnthropicThinkingForFallback(plan, thinkingErrBody); changed {
				if nextBody, mErr := json.Marshal(nextPlan.Body); mErr == nil {
					plan = nextPlan
					body = nextBody
					fallbackUsed = true
					nextBeta := ""
					if plan.IncludeBindingBeta && !g.vertexMode {
						nextBeta = AnthropicThinkingBindingBeta
					}
					res, _ = g.streamOnce(ctx, targetURL, body, nextBeta, ch)
				}
			}
		}
		res.onTransportRetry = func() { closeIdleConnections(g.client) }
		return res
	})
}

func (g *AnthropicGenerator) streamOnce(
	ctx context.Context,
	targetURL string,
	body []byte,
	betaHeader string,
	ch chan<- StreamResponse,
) (res preOutputAttempt, thinkingErrBody string) {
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
	resp, err := postAnthropicSSE(streamCtx, g.client, targetURL, g.bearer, g.workspaceID, betaHeader, g.vertexMode, body)
	if err != nil {
		return preOutputAttempt{err: err}, ""
	}
	defer func() { _ = resp.Body.Close() }()
	guard.headersReceived()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		preview := readBodyPreview(resp.Body, 2048)
		var mapped error
		if g.mapHTTPError != nil {
			mapped = g.mapHTTPError(resp.StatusCode, preview)
		} else {
			mapped = mapHTTPError(resp.StatusCode, preview)
		}
		if retryable, retryAfter := classifyRetryableHTTPStatus(resp.StatusCode, preview, resp.Header.Get("Retry-After")); retryable {
			return preOutputAttempt{
				retryable:  true,
				retryAfter: retryAfter,
				err:        mapped,
			}, ""
		}
		if isAnthropicThinkingBindingError(resp.StatusCode, preview) {
			return preOutputAttempt{err: mapped}, preview
		}
		return preOutputAttempt{err: mapped}, ""
	}

	contentType := resp.Header.Get("Content-Type")
	if !isSSEContentType(contentType) {
		preview := readBodyPreview(resp.Body, 2048)
		return preOutputAttempt{err: fmt.Errorf("provider at %s returned unexpected Content-Type %q (expected text/event-stream). Body preview: %s",
			targetURL, contentType, preview)}, ""
	}

	state := NewAnthropicSseMapperState()
	emittedVisible := false
	err = scanAnthropicSSE(resp.Body, state, guard.firstOutput, func(chunk StreamResponse) bool {
		if chunkEmitsVisibleOutput(chunk) {
			emittedVisible = true
		}
		return sendOrDone(streamCtx, ch, chunk)
	})
	if err != nil && !emittedVisible && errors.Is(err, ErrProviderOverloaded) {
		// An SSE overloaded_error before any visible output is equivalent to a
		// pre-stream HTTP 529 and is safe to retry cleanly without duplicating
		// deltas to the consumer.
		retryable, retryAfter := classifyRetryableHTTPStatus(529, err.Error(), resp.Header.Get("Retry-After"))
		return preOutputAttempt{
			emitted:    false,
			retryable:  retryable,
			retryAfter: retryAfter,
			err:        err,
		}, ""
	}
	return preOutputAttempt{emitted: emittedVisible, err: err}, ""
}

func postAnthropicSSE(
	ctx context.Context,
	client *http.Client,
	url, bearer, workspaceID, betaHeader string,
	vertexMode bool,
	body []byte,
) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create provider request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if !vertexMode {
		req.Header.Set("anthropic-version", AnthropicAPIVersion)
		if betaHeader != "" {
			req.Header.Set("anthropic-beta", betaHeader)
		}
		if workspaceID != "" {
			req.Header.Set("anthropic-workspace-id", workspaceID)
		}
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, mapHTTPTransportError(err)
	}
	return resp, nil
}

func anthropicEventIsOutput(eventType string) bool {
	switch eventType {
	case "", "ping", "message_start":
		return false
	default:
		return true
	}
}

func scanAnthropicSSE(
	r io.Reader,
	state *AnthropicSseMapperState,
	onOutput func(),
	onChunk func(StreamResponse) bool,
) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 || line[0] == ':' || bytes.HasPrefix(line, sseEventPrefix) {
			continue
		}
		rawPayload, ok := bytes.CutPrefix(line, sseDataPrefix)
		if !ok {
			continue
		}
		payload := bytes.TrimSpace(rawPayload)
		if len(payload) == 0 || bytes.Equal(payload, sseDoneBytes) {
			continue
		}

		var event AnthropicSseEvent
		if err := json.Unmarshal(payload, &event); err != nil {
			preview := string(payload)
			if len(preview) > 256 {
				preview = preview[:256] + "..."
			}
			return fmt.Errorf("decode anthropic SSE event (%s): %w", preview, err)
		}
		if onOutput != nil && anthropicEventIsOutput(event.Type) {
			onOutput()
		}

		chunks, err := MapAnthropicSseEvent(event, state)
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

// EncodeAnthropicRequestBody exposes the request body for httptest assertions.
func EncodeAnthropicRequestBody(g *AnthropicGenerator, req *GenerateRequest, model string) (map[string]any, error) {
	_, raw, err := g.buildRequestPlan(req, model)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}
