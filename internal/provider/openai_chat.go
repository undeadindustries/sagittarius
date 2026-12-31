package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
)

// OpenAIChatGenerator streams content from an OpenAI-compatible chat endpoint.
type OpenAIChatGenerator struct {
	client          *http.Client
	url             string
	urlForModel     func(model string) (targetURL, wireModel string, err error)
	mapHTTPError    func(statusCode int, bodyPreview string) error
	model           string
	timeout         time.Duration
	bearer          string
	toolCallParsing config.ToolCallParsingMode
	toolsDisabled   bool
	// temperature is the effective default sent when a request does not carry
	// its own. Nil means "send none" (let the server decide).
	temperature *float64
	// providerID, connectTimeout, and firstTokenTimeout drive the stall guard
	// (see stallGuard). Zero budgets disable that stage.
	providerID        string
	connectTimeout    time.Duration
	firstTokenTimeout time.Duration
	retryBackoffs     []time.Duration
}

// OpenAIChatConfig holds runtime options for an OpenAIChatGenerator.
type OpenAIChatConfig struct {
	BaseURL         string
	URLForModel     func(model string) (targetURL, wireModel string, err error)
	MapHTTPError    func(statusCode int, bodyPreview string) error
	Model           string
	Timeout         time.Duration
	Bearer          string
	ToolCallParsing config.ToolCallParsingMode
	Temperature     *float64
	HTTPClient      *http.Client
	// ToolsDisabled omits tool declarations from outgoing chat requests when
	// providers.<id>.enableTools is explicitly false. Zero value keeps tools on.
	ToolsDisabled bool
	// ProviderID names the provider in stall errors.
	ProviderID        string
	ConnectTimeout    time.Duration
	FirstTokenTimeout time.Duration
}

// NewOpenAIChatGenerator constructs an OpenAIChatGenerator.
func NewOpenAIChatGenerator(cfg OpenAIChatConfig) (*OpenAIChatGenerator, error) {
	if strings.TrimSpace(cfg.BaseURL) == "" && cfg.URLForModel == nil {
		return nil, fmt.Errorf("openai chat generator: base url is required")
	}
	if cfg.Model == "" && cfg.URLForModel == nil {
		return nil, fmt.Errorf("openai chat generator: model is required")
	}
	client := cfg.HTTPClient
	if client == nil {
		client = newProviderHTTPClient()
	}
	parseMode := cfg.ToolCallParsing
	if parseMode == "" {
		parseMode = config.ToolCallParsingLenient
	}
	if cfg.Bearer != "" {
		slog.Debug("openai chat client configured",
			"bearer", credentials.Redact(cfg.Bearer),
			"model", cfg.Model,
			"url", cfg.BaseURL,
		)
	}
	var staticURL string
	if strings.TrimSpace(cfg.BaseURL) != "" {
		staticURL = ChatCompletionsURL(cfg.BaseURL)
	}
	return &OpenAIChatGenerator{
		client:            client,
		url:               staticURL,
		urlForModel:       cfg.URLForModel,
		mapHTTPError:      cfg.MapHTTPError,
		model:             cfg.Model,
		timeout:           cfg.Timeout,
		bearer:            cfg.Bearer,
		toolCallParsing:   parseMode,
		toolsDisabled:     cfg.ToolsDisabled,
		temperature:       cfg.Temperature,
		providerID:        cfg.ProviderID,
		connectTimeout:    cfg.ConnectTimeout,
		firstTokenTimeout: cfg.FirstTokenTimeout,
	}, nil
}

func (g *OpenAIChatGenerator) resolveTarget(model string) (targetURL, wireModel string, err error) {
	if g.urlForModel != nil {
		return g.urlForModel(model)
	}
	return g.url, model, nil
}

// DebugWireRequest implements WireRequestDebugger: it builds the chat-completions
// request body exactly as GenerateContentStream would and returns it as indented
// JSON for /chat debug.
func (g *OpenAIChatGenerator) DebugWireRequest(req *GenerateRequest) ([]byte, error) {
	if req == nil {
		return nil, fmt.Errorf("debug wire request: request is required")
	}
	model := g.model
	if req.Model != "" {
		model = req.Model
	}
	targetURL, wireModel, err := g.resolveTarget(model)
	if err != nil {
		return nil, err
	}
	chatReq := BuildOpenAIChatRequest(g.effectiveRequest(req), wireModel, g.toolCallParsing, g.temperature)
	if isTemperatureRejectedRoute(targetURL, wireModel) {
		chatReq.Temperature = nil
	}
	return json.MarshalIndent(chatReq, "", "  ")
}

func (g *OpenAIChatGenerator) effectiveRequest(req *GenerateRequest) *GenerateRequest {
	if !g.toolsDisabled || req == nil || len(req.Tools) == 0 {
		return req
	}
	cp := *req
	cp.Tools = nil
	return &cp
}

// GenerateContentStream implements ContentGenerator.
func (g *OpenAIChatGenerator) GenerateContentStream(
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
	targetURL, wireModel, err := g.resolveTarget(model)
	if err != nil {
		return nil, err
	}

	effReq := g.effectiveRequest(req)
	chatReq := BuildOpenAIChatRequest(effReq, wireModel, g.toolCallParsing, g.temperature)
	if isTemperatureRejectedRoute(targetURL, wireModel) {
		chatReq.Temperature = nil
	}
	sentTemperature := chatReq.Temperature != nil
	body, err := encodeChatRequestBody(chatReq)
	if err != nil {
		return nil, fmt.Errorf("encode openai request: %w", err)
	}

	requireArgs := toolsRequiringArgs(effReq.Tools)

	ch := make(chan StreamResponse)
	go func() {
		defer close(ch)
		tempFallbackUsed := false
		err := runWithPreOutputRetry(ctx, g.providerID, ch, g.retryBackoffs, func() preOutputAttempt {
			res := g.streamOnce(ctx, targetURL, body, sentTemperature, requireArgs, ch)
			if !tempFallbackUsed && sentTemperature {
				if _, ok := errors.AsType[*temperatureRejectedError](res.err); ok {
					recordTemperatureRejectedRoute(targetURL, wireModel)
					tempFallbackUsed = true
					chatReq.Temperature = nil
					if nextBody, encErr := encodeChatRequestBody(chatReq); encErr == nil {
						body = nextBody
						sentTemperature = false
						res = g.streamOnce(ctx, targetURL, body, sentTemperature, requireArgs, ch)
					}
				}
			}
			res.onTransportRetry = func() { closeIdleConnections(g.client) }
			return res
		})
		if err != nil {
			ch <- StreamResponse{Error: err}
		}
	}()
	return ch, nil
}

func (g *OpenAIChatGenerator) streamOnce(
	ctx context.Context,
	targetURL string,
	body []byte,
	sentTemperature bool,
	requireArgs map[string]bool,
	ch chan<- StreamResponse,
) (res preOutputAttempt) {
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
	resp, err := postSSE(streamCtx, g.client, targetURL, g.bearer, body)
	if err != nil {
		return preOutputAttempt{err: err}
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
			targetURL, contentType, preview)}
	}

	emitted := false
	parse := sseParseConfig{parseMode: g.toolCallParsing, requireArgs: requireArgs, onOutput: guard.firstOutput}
	needsRetry, parseErr := parseSSEStreamObserved(resp.Body, parse, func(chunk StreamResponse) bool {
		if chunkEmitsVisibleOutput(chunk) {
			emitted = true
		}
		return sendOrDone(streamCtx, ch, chunk)
	})
	if parseErr != nil {
		return preOutputAttempt{emitted: emitted, err: parseErr}
	}
	if needsRetry {
		// A non-streaming reply sends headers only after the whole generation,
		// so neither stall budget applies to it.
		guard.firstOutput()
		return preOutputAttempt{emitted: emitted, err: g.retryNonStreaming(streamCtx, targetURL, body, ch)}
	}
	return preOutputAttempt{emitted: emitted}
}

func (g *OpenAIChatGenerator) retryNonStreaming(ctx context.Context, targetURL string, streamBody []byte, ch chan<- StreamResponse) error {
	retryBody, err := cloneRequestBodyForRetry(streamBody)
	if err != nil {
		return err
	}
	resp, err := postSSE(ctx, g.client, targetURL, g.bearer, retryBody)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		preview := readBodyPreview(resp.Body, 2048)
		if g.mapHTTPError != nil {
			return g.mapHTTPError(resp.StatusCode, preview)
		}
		return mapHTTPError(resp.StatusCode, preview)
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read non-stream retry body: %w", err)
	}
	chunks, err := decodeNonStreamResponse(stripBOM(raw), g.toolCallParsing)
	if err != nil {
		return fmt.Errorf("decode non-stream retry: %w", err)
	}
	for _, chunk := range chunks {
		if !sendOrDone(ctx, ch, chunk) {
			return ctx.Err()
		}
	}
	return nil
}
