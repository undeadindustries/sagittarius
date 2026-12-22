package agent

import (
	"context"
	"fmt"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/contextmgmt"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/tools"
)

const (
	// reservedResponseTokens reserves headroom for the model reply when the
	// pre-turn budget layer projects next-turn usage (fork preTurnBudget).
	reservedResponseTokens = 8_192
	// proactiveCompressAt is the projected-usage fraction that forces an early
	// compression before the turn (fork preTurnBudget threshold).
	proactiveCompressAt = 0.85
	// ejectionMinAgeTurns is the minimum age (turns from the end) before a
	// write_file call is eligible for ejection (fork
	// DEFAULT_LOCAL_WRITE_FILE_EJECTION_MIN_AGE_TURNS).
	ejectionMinAgeTurns = 1
	// ejectionMinTokensPerCall skips write_file payloads below this estimated
	// token count so trivial writes are not ejected (fork
	// DEFAULT_LOCAL_WRITE_FILE_EJECTION_MIN_TOKENS_PER_CALL).
	ejectionMinTokensPerCall = 200
)

// NewContextManager builds the client-side context manager for the active
// provider. It is enabled for stateless wire formats (openai-chat, gemini, and
// anthropic) and returns nil only when context management is disabled (such as
// openai-responses, which chains state server-side via previous_response_id).
//
// Compression uses the active provider model only (no secondary/per-utility
// routing); a nil generator disables compression while masking and ejection
// still run.
//
// liveModelFn supplies the live main-turn model id for context-window,
// reserved-output, tokenizer-scale, and reasoning-prune resolution so a
// mid-session mode override or a separate sagittarius.compression.model
// override never budgets main turns against the wrong model.
//
// compressModelFn supplies the model id for summarization calls (pass
// Runner.CompressionModel); when nil it falls back to liveModelFn.
//
// recordFn, when non-nil, is called after each compression with the provider id,
// model id, mode, token counts, and optional cost so the runner can track
// summarizer usage in session metrics. Pass Runner.RecordUsage.
func NewContextManager(
	settings *config.Settings,
	gen provider.ContentGenerator,
	liveModelFn func() string,
	compressModelFn func() string,
	provFn func() string,
	modeFn func() string,
	sessionID string,
	recordFn func(prov, model, mode string, inTok, outTok int, costUSD float64, costKnown bool),
	onWillCompressFn func(ctx context.Context, trigger string),
) *contextmgmt.Manager {
	liveModel := ""
	if liveModelFn != nil {
		liveModel = liveModelFn()
	}
	cm := provider.ResolveContextManagement(settings, liveModel)
	if !cm.Enabled {
		return nil
	}

	sumModelFn := compressModelFn
	if sumModelFn == nil {
		sumModelFn = liveModelFn
	}
	var summarize contextmgmt.Summarizer
	if gen != nil {
		summarize = newProviderSummarizer(gen, sumModelFn, provFn, modeFn, recordFn)
	}

	resolveReserved := func(c provider.ContextManagementConfig) int {
		if c.ReservedResponseTokens > 0 {
			return c.ReservedResponseTokens
		}
		return reservedResponseTokens
	}

	return contextmgmt.NewManager(contextmgmt.ManagerConfig{
		Enabled:      true,
		ContextLimit: cm.ContextLimit,
		ContextLimitFn: func() int {
			if liveModelFn == nil {
				return 0
			}
			return provider.ResolveContextManagement(settings, liveModelFn()).ContextLimit
		},
		ContextLimitIsFallback: cm.ContextLimitIsFallback,
		ContextLimitIsFallbackFn: func() bool {
			if liveModelFn == nil {
				return cm.ContextLimitIsFallback
			}
			return provider.ResolveContextManagement(settings, liveModelFn()).ContextLimitIsFallback
		},
		DefaultEstimateScale: cm.EstimateScale,
		DefaultEstimateScaleFn: func() float64 {
			if liveModelFn == nil {
				return 0
			}
			return provider.ResolveContextManagement(settings, liveModelFn()).EstimateScale
		},
		SessionID:                 sessionID,
		OnWillCompress:            onWillCompressFn,
		MaskingEnabled:            cm.MaskingEnabled,
		MaskingProtectionFraction: cm.MaskingProtectionFraction,
		MaskingPrunableFraction:   cm.MaskingPrunableFraction,
		MaskingProtectLatestTurn:  cm.MaskingProtectLatestTurn,
		ReasoningPruneFn: func() bool {
			m := ""
			if liveModelFn != nil {
				m = liveModelFn()
			}
			p := ""
			if provFn != nil {
				p = provFn()
			} else if settings != nil {
				p = settings.ActiveProvider()
			}
			_, prune, _ := config.ResolveReasoningHistory(settings, p, m)
			return prune
		},
		// Write-file content ejection is disabled (AD-068). It rewrote the
		// content arg of stale write_file calls in history, but models template
		// off their own prior tool calls and copied whatever we left there into
		// the next write_file call — a structured marker tripped the
		// ejection-marker guard, and dropping the arg made the model emit
		// content-less calls ("missing required parameter content"). Both caused
		// rejection loops. Budget relief now comes from tool-output masking
		// (results, which are not mimicked as call templates) and compression
		// (summarizes old turns to text). Do not re-enable without a
		// mimicry-resistant representation (e.g. converting ejected calls to a
		// plain text note rather than a write_file call the model imitates).
		EjectionEnabled:          false,
		EjectionMinAgeTurns:      ejectionMinAgeTurns,
		EjectionMinTokensPerCall: ejectionMinTokensPerCall,
		BudgetEnabled:            true,
		ReservedResponseTokens:   resolveReserved(cm),
		ReservedResponseTokensFn: func() int {
			if liveModelFn == nil {
				return 0
			}
			return resolveReserved(provider.ResolveContextManagement(settings, liveModelFn()))
		},
		ProactiveCompressAt: proactiveCompressAt,
		AdaptiveEnabled:     cm.Adaptive,
		AdaptiveEnabledFn: func() bool {
			if liveModelFn == nil {
				return cm.Adaptive
			}
			return provider.ResolveContextManagement(settings, liveModelFn()).Adaptive
		},
		CompressionThreshold: cm.CompressionThreshold,
		CompressionThresholdFn: func() float64 {
			if liveModelFn == nil {
				return 0
			}
			return provider.ResolveContextManagement(settings, liveModelFn()).CompressionThreshold
		},
		CompressionThresholdUserSet: cm.CompressionThresholdUserSet,
		PreserveFraction:            cm.PreserveFraction,
		WriteFileToolName:           tools.WriteFileToolName,
		ShellToolName:               tools.ShellToolName,
		Summarize:                   summarize,
	})
}

// newProviderSummarizer adapts a ContentGenerator into a contextmgmt.Summarizer
// that drives one non-streaming summarization turn on the active model. It
// drains the stream, concatenating text deltas and ignoring any tool calls.
// modelFn/provFn/modeFn are resolved per call so the summarizer follows
// mid-session changes (interaction-mode switches, provider rebuilds).
// recordFn, when non-nil, is called after the stream drains with real token
// counts (falling back to heuristics) so the caller can attribute compression
// costs to session metrics.
func newProviderSummarizer(
	gen provider.ContentGenerator,
	modelFn func() string,
	provFn func() string,
	modeFn func() string,
	recordFn func(prov, model, mode string, inTok, outTok int, costUSD float64, costKnown bool),
) contextmgmt.Summarizer {
	return func(ctx context.Context, contents []contextmgmt.Message, systemInstruction string) (string, error) {
		var model string
		if modelFn != nil {
			model = modelFn()
		}
		req := &provider.GenerateRequest{
			Model:             model,
			SystemInstruction: systemInstruction,
			Messages:          append([]provider.Message(nil), contents...),
			OneShot:           true,
		}
		respCh, err := gen.GenerateContentStream(ctx, req)
		if err != nil {
			return "", fmt.Errorf("summarize: start stream: %w", err)
		}

		var summary strings.Builder
		var streamUsage *provider.Usage
		for resp := range respCh {
			if resp.Error != nil {
				return "", fmt.Errorf("summarize: stream: %w", resp.Error)
			}
			if resp.TextDelta != "" {
				summary.WriteString(resp.TextDelta)
			}
			if resp.Usage != nil {
				streamUsage = resp.Usage
			}
		}

		if recordFn != nil {
			prov := ""
			if provFn != nil {
				prov = provFn()
			}
			mode := "agent"
			if modeFn != nil {
				mode = modeFn()
			}
			var inTok, outTok int
			var costUSD float64
			var costKnown bool
			if streamUsage != nil {
				inTok = streamUsage.InputTokens
				outTok = streamUsage.OutputTokens
				costUSD = streamUsage.CostUSD
				costKnown = streamUsage.CostKnown
			} else {
				inTok = estimateMessageTokens(req.Messages)
				outTok = contextmgmt.EstimateTokens([]provider.Part{{Text: summary.String()}})
			}
			recordFn(prov, model, mode, inTok, outTok, costUSD, costKnown)
		}

		return summary.String(), nil
	}
}
