package provider

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"google.golang.org/genai"

	"github.com/undeadindustries/sagittarius/internal/credentials"
)

// modelPartsAccumulator collects the complete model turn across stream chunks.
// Text deltas are concatenated into a single text part; each functionCall part
// is kept distinct with its thoughtSignature so Gemini 3 multi-step tool
// calling can replay signatures verbatim.
type modelPartsAccumulator struct {
	text    strings.Builder
	textSig []byte
	calls   []Part
}

func newModelPartsAccumulator() *modelPartsAccumulator {
	return &modelPartsAccumulator{}
}

func (a *modelPartsAccumulator) add(resp *genai.GenerateContentResponse) {
	if resp == nil || len(resp.Candidates) == 0 {
		return
	}
	cand := resp.Candidates[0]
	if cand == nil || cand.Content == nil {
		return
	}
	for _, p := range cand.Content.Parts {
		if p == nil {
			continue
		}
		// Thought parts are display-only and must not be replayed in history;
		// only their ThoughtSignature (carried by adjacent content parts) matters.
		if p.Thought {
			continue
		}
		switch {
		case p.FunctionCall != nil:
			part := Part{FunctionCall: functionCallFromGenai(p.FunctionCall)}
			if len(p.ThoughtSignature) > 0 {
				part.ThoughtSignature = p.ThoughtSignature
			}
			a.calls = append(a.calls, part)
		case p.Text != "":
			a.text.WriteString(p.Text)
			// Keep the most recent signature seen on a text part; for non-tool
			// responses Gemini attaches it to the final text part.
			if len(p.ThoughtSignature) > 0 {
				a.textSig = p.ThoughtSignature
			}
		}
	}
}

// parts returns the assembled model parts: the concatenated text part (if any)
// first, followed by the functionCall parts in arrival order. Returns nil when
// nothing was accumulated so callers can detect an empty turn.
func (a *modelPartsAccumulator) parts() []Part {
	var out []Part
	if text := a.text.String(); text != "" {
		p := Part{Text: text}
		if len(a.textSig) > 0 {
			p.ThoughtSignature = a.textSig
		}
		out = append(out, p)
	}
	out = append(out, a.calls...)
	return out
}

// GeminiGenerator streams content from the Gemini API (BackendGeminiAPI).
type GeminiGenerator struct {
	streamer          geminiStreamer
	httpClient        *http.Client
	model             string
	timeout           time.Duration
	toolsDisabled     bool
	providerID        string
	firstTokenTimeout time.Duration
	retryBackoffs     []time.Duration
}

// GeminiConfig holds runtime options for a GeminiGenerator.
type GeminiConfig struct {
	APIKey     string
	Model      string
	Timeout    time.Duration
	Streamer   geminiStreamer
	HTTPClient *http.Client
	// Client is a pre-built genai client (the Vertex AI backend builds one
	// with Google credentials). When set, APIKey is ignored.
	Client *genai.Client
	// ToolsDisabled omits Tools from GenerateContentConfig when
	// providers.<id>.enableTools is explicitly false. Zero value keeps tools on.
	ToolsDisabled bool
	// ProviderID names the provider in stall errors. FirstTokenTimeout
	// bounds the wait for the first chunk; zero disables it.
	ProviderID        string
	FirstTokenTimeout time.Duration
}

// NewGeminiGenerator constructs a GeminiGenerator backed by the official genai SDK.
func NewGeminiGenerator(ctx context.Context, cfg GeminiConfig) (*GeminiGenerator, error) {
	hc := cfg.HTTPClient
	if cfg.Streamer == nil && cfg.Client != nil {
		cfg.Streamer = newGeminiStreamerFromClient(cfg.Client)
	}
	if cfg.Streamer == nil {
		if cfg.APIKey == "" {
			return nil, fmt.Errorf("gemini generator: api key is required")
		}
		if hc == nil {
			hc = newProviderHTTPClient()
		}
		hc = wrapHTTPClientForStreamErrors(hc)
		client, err := genai.NewClient(ctx, &genai.ClientConfig{
			Backend:    genai.BackendGeminiAPI,
			APIKey:     cfg.APIKey,
			HTTPClient: hc,
		})
		if err != nil {
			return nil, fmt.Errorf("create gemini client: %w", err)
		}
		cfg.Streamer = newGeminiStreamerFromClient(client)
		slog.Debug("gemini client created", "api_key", credentials.Redact(cfg.APIKey), "model", cfg.Model)
	}

	if cfg.Model == "" {
		return nil, fmt.Errorf("gemini generator: model is required")
	}

	return &GeminiGenerator{
		streamer:          cfg.Streamer,
		httpClient:        hc,
		model:             cfg.Model,
		timeout:           cfg.Timeout,
		toolsDisabled:     cfg.ToolsDisabled,
		providerID:        cfg.ProviderID,
		firstTokenTimeout: cfg.FirstTokenTimeout,
	}, nil
}

// GenerateContentStream implements ContentGenerator.
func (g *GeminiGenerator) GenerateContentStream(
	ctx context.Context,
	req *GenerateRequest,
) (<-chan StreamResponse, error) {
	if req == nil {
		return nil, fmt.Errorf("generate content stream: request is required")
	}

	model := g.model
	if req.Model != "" {
		model = req.Model
	}

	contents := MessagesToGenaiContentsForModel(req.Messages, model)
	if len(contents) == 0 {
		return nil, fmt.Errorf("generate content stream: at least one message is required")
	}

	effReq := req
	if g.toolsDisabled && len(req.Tools) > 0 {
		cp := *req
		cp.Tools = nil
		effReq = &cp
	}
	cfg := BuildGenerateContentConfig(effReq)
	ch := make(chan StreamResponse)

	go func() {
		defer close(ch)
		err := runWithPreOutputRetry(ctx, g.providerID, ch, g.retryBackoffs, func() preOutputAttempt {
			res := g.streamOnce(ctx, model, contents, cfg, ch)
			res.onTransportRetry = func() { closeIdleConnections(g.httpClient) }
			return res
		})
		if err != nil {
			if _, ok := errors.AsType[*StallError](err); ok {
				sendOrDone(ctx, ch, StreamResponse{Error: err})
				return
			}
			sendOrDone(ctx, ch, StreamResponse{Error: MapAPIError(err)})
		}
	}()

	return ch, nil
}

func (g *GeminiGenerator) streamOnce(
	ctx context.Context,
	model string,
	contents []*genai.Content,
	cfg *genai.GenerateContentConfig,
	ch chan<- StreamResponse,
) preOutputAttempt {
	streamCtx := ctx
	if g.timeout > 0 {
		var cancel context.CancelFunc
		streamCtx, cancel = context.WithTimeout(ctx, g.timeout)
		defer cancel()
	}
	// The genai SDK hides when response headers arrive, so only the
	// first-output budget applies; it starts with the request.
	guard := newStallGuard(streamCtx, g.providerID, 0, g.firstTokenTimeout)
	defer guard.stop()
	guard.headersReceived()
	streamCtx, errSlot := withGeminiStreamErrSlot(guard.ctx)

	stream := g.streamer.GenerateContentStream(streamCtx, model, contents, cfg)
	var lastUsageMeta *genai.GenerateContentResponseUsageMetadata
	var syntheticCallCounter int
	var finishReason string
	emitted := false
	acc := newModelPartsAccumulator()
	for resp, err := range stream {
		if err != nil {
			if stall := guard.classify(nil); stall != nil {
				return preOutputAttempt{emitted: emitted, err: stall}
			}
			retryable, retryAfter := false, time.Duration(0)
			if !emitted {
				retryable, retryAfter = classifyRetryableGeminiError(err)
			}
			return preOutputAttempt{
				emitted:    emitted,
				retryable:  retryable,
				retryAfter: retryAfter,
				err:        err,
			}
		}
		if resp == nil {
			continue
		}
		if geminiHasModelOutput(resp) {
			guard.firstOutput()
		}

		// Assign synthetic IDs to Gemini tool calls that lack them, so that
		// the model parts and emitted ToolCalls have matching IDs. This allows
		// the history to be safely passed to OpenAI/Mistral providers later.
		if len(resp.Candidates) > 0 && resp.Candidates[0] != nil && resp.Candidates[0].Content != nil {
			for _, p := range resp.Candidates[0].Content.Parts {
				if p != nil && p.FunctionCall != nil && p.FunctionCall.ID == "" {
					p.FunctionCall.ID = fmt.Sprintf("call_%s_%d", p.FunctionCall.Name, syntheticCallCounter)
					syntheticCallCounter++
				}
			}
		}

		if resp.UsageMetadata != nil {
			lastUsageMeta = resp.UsageMetadata
		}
		if reason := abnormalGeminiFinish(resp); reason != "" {
			finishReason = reason
		}

		// Accumulate the full model turn (text + functionCall parts with
		// their thoughtSignatures) so the runner can store it verbatim for
		// Gemini 3 multi-step tool calling.
		acc.add(resp)

		// Emit reasoning deltas for thought parts and text deltas for answer
		// parts separately, so the UI thinking box receives the right stream.
		// We iterate parts directly instead of using resp.Text() because that
		// helper silently skips thought parts.
		if len(resp.Candidates) > 0 && resp.Candidates[0] != nil && resp.Candidates[0].Content != nil {
			for _, p := range resp.Candidates[0].Content.Parts {
				if p == nil {
					continue
				}
				if p.Thought && p.Text != "" {
					emitted = true
					if !sendOrDone(streamCtx, ch, StreamResponse{ReasoningDelta: p.Text}) {
						return preOutputAttempt{emitted: emitted}
					}
				} else if !p.Thought && p.Text != "" {
					emitted = true
					if !sendOrDone(streamCtx, ch, StreamResponse{TextDelta: p.Text}) {
						return preOutputAttempt{emitted: emitted}
					}
				}
			}
		}
		if calls := ToolCallsFromGenaiResponse(resp); len(calls) > 0 {
			emitted = true
			if !sendOrDone(streamCtx, ch, StreamResponse{ToolCalls: calls}) {
				return preOutputAttempt{emitted: emitted}
			}
		}
	}
	if stall := guard.classify(nil); stall != nil {
		return preOutputAttempt{emitted: emitted, err: stall}
	}
	if bodyErr := errSlot.load(); bodyErr != nil {
		if ctx.Err() != nil && errors.Is(bodyErr, context.Canceled) {
			return preOutputAttempt{emitted: emitted, err: ctx.Err()}
		}
		return preOutputAttempt{emitted: emitted, err: bodyErr}
	}
	// Emit provider-reported usage before Done (cost is not available from
	// the Gemini API natively so CostKnown remains false). The complete
	// model parts ride on the same chunk so the runner records the turn
	// with its thought signatures intact.
	final := StreamResponse{ModelParts: acc.parts(), FinishReason: finishReason}
	if lastUsageMeta != nil {
		final.Usage = &Usage{
			InputTokens:       int(lastUsageMeta.PromptTokenCount),
			OutputTokens:      int(lastUsageMeta.CandidatesTokenCount),
			CachedTokens:      int(lastUsageMeta.CachedContentTokenCount),
			CachedReported:    true,
			ReasoningTokens:   int(lastUsageMeta.ThoughtsTokenCount),
			ReasoningSeparate: true,
		}
	}
	if final.Usage != nil || len(final.ModelParts) > 0 || final.FinishReason != "" {
		if !sendOrDone(streamCtx, ch, final) {
			return preOutputAttempt{emitted: emitted}
		}
	}
	sendOrDone(streamCtx, ch, StreamResponse{Done: true})
	return preOutputAttempt{emitted: emitted}
}

// geminiHasModelOutput reports whether a stream chunk carries text, reasoning,
// or a tool call. Only those disarm the first-token guard: a wedged stream can
// keep sending usage-only or empty chunks, and those must not hide the stall.
func geminiHasModelOutput(resp *genai.GenerateContentResponse) bool {
	if len(resp.Candidates) == 0 || resp.Candidates[0] == nil || resp.Candidates[0].Content == nil {
		return false
	}
	for _, p := range resp.Candidates[0].Content.Parts {
		if p != nil && (p.Text != "" || p.FunctionCall != nil) {
			return true
		}
	}
	return false
}
