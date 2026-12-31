package contextmgmt

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"

	"github.com/undeadindustries/sagittarius/internal/provider"
)

// ManagerConfig configures a Manager. The agent runner builds one per provider
// swap; it is enabled only for the openai-chat wire format (AD-015).
type ManagerConfig struct {
	// Enabled gates every defense. False (e.g. gemini / openai-responses) makes
	// PrepareTurn a pure pass-through.
	Enabled bool
	// ContextLimit is the local model context window in tokens. It seeds the
	// window and is the value used whenever ContextLimitFn is nil or returns a
	// non-positive number.
	ContextLimit int
	// ContextLimitFn, when set, resolves the window of the *live* model on every
	// read. A manager outlives a model change: an interaction-mode override can
	// route to a different model without rebuilding it, and the rebuild that a
	// provider switch does trigger happens before the new mode is applied. A
	// limit captured at construction is therefore the wrong window in both
	// cases, which is how a large-window conversation reached a small-window
	// model unfitted. A non-positive result falls back to ContextLimit.
	ContextLimitFn func() int
	// ContextLimitIsFallback reports whether ContextLimit came from the generic
	// local fallback rather than a pinned, discovered, static, or preset limit.
	// Only fallback limits may be raised upward by ObserveReportedContextLimit.
	ContextLimitIsFallback bool
	// ContextLimitIsFallbackFn, when set, dynamically reports whether the live
	// model's context limit came from the generic local fallback.
	ContextLimitIsFallbackFn func() bool
	// SessionID keys adaptive state.
	SessionID string
	// SaveTruncated persists truncated tool output into a workspace-readable spill
	// file and returns its path. When nil, truncated outputs use an inline marker
	// without referencing any host temp path.
	SaveTruncated func(content, toolName string) (string, error)

	// MaskingEnabled toggles tool-output masking.
	MaskingEnabled bool
	// MaskingProtectionFraction reserves a fraction of ContextLimit as protected.
	MaskingProtectionFraction float64
	// MaskingPrunableFraction buffers a fraction before masking fires.
	MaskingPrunableFraction float64
	// MaskingProtectLatestTurn skips the latest turn when true.
	MaskingProtectLatestTurn bool

	// ReasoningPruneEnabled toggles batched reasoning retention pruning when
	// ReasoningPruneFn is nil.
	ReasoningPruneEnabled bool
	// ReasoningPruneFn, when set, dynamically reports whether batched reasoning
	// retention pruning is active for the live model (true for "keep", or
	// "auto" on a keep-by-default family; false for "keep-all" or "none").
	ReasoningPruneFn func() bool

	// EjectionEnabled toggles write-file content ejection.
	EjectionEnabled bool
	// EjectionMinAgeTurns is the minimum age before a write_file call is ejected.
	EjectionMinAgeTurns int
	// EjectionMinTokensPerCall skips small write_file payloads.
	EjectionMinTokensPerCall int

	// BudgetEnabled toggles proactive pre-turn budget compression.
	BudgetEnabled bool
	// ReservedResponseTokens is reserved for the model reply in budget math.
	ReservedResponseTokens int
	// ReservedResponseTokensFn, when set, resolves the output-token reservation
	// of the live model on every read (e.g. Anthropic's max_tokens). A
	// non-positive result falls back to ReservedResponseTokens.
	ReservedResponseTokensFn func() int
	// ProactiveCompressAt is the projected-usage trigger fraction.
	ProactiveCompressAt float64

	// AdaptiveEnabled toggles adaptive threshold tightening.
	AdaptiveEnabled bool
	// AdaptiveEnabledFn, when set, resolves adaptive tightening for the live
	// model on every read so mid-session mode/model switches stay accurate.
	AdaptiveEnabledFn func() bool
	// AdaptiveCooldownTurns overrides the default cooldown when > 0.
	AdaptiveCooldownTurns int
	// AdaptiveFloor overrides the default floor when > 0.
	AdaptiveFloor float64

	// CompressionThreshold is the base compression trigger fraction.
	CompressionThreshold float64
	// CompressionThresholdFn, when set, resolves the base compression trigger
	// fraction for the live model on every read.
	CompressionThresholdFn func() float64
	// CompressionThresholdUserSet disables adaptation when the user pinned it.
	CompressionThresholdUserSet bool
	// PreserveFraction is the fraction of recent history kept raw after compression.
	PreserveFraction float64

	// WriteFileToolName identifies write_file calls for ejection.
	WriteFileToolName string
	// ShellToolName enables shell-aware masking previews.
	ShellToolName string

	// OnWillCompress callback is invoked right before history is compressed.
	OnWillCompress func(ctx context.Context, trigger string)

	// Summarize performs compression summarization. Nil disables compression
	// (masking and ejection still run).
	Summarize Summarizer
	// EstimateSafetyFactor scales ContextLimit for budget math so the chars/4
	// estimator cannot fire thresholds after the provider's real tokenizer
	// has already overflowed. Zero (and values outside (0,1]) use
	// defaultEstimateSafetyFactor. ContextLimit() still returns the true window.
	EstimateSafetyFactor float64
	// DefaultEstimateScale seeds the chars/4 multiplier before live usage
	// calibrates it via ObserveUsage (e.g. 1.5 for Opus 4.7+/5.x).
	DefaultEstimateScale float64
	// DefaultEstimateScaleFn, when set, resolves the cold-start multiplier for
	// the live model on every read before ObserveUsage records a real sample.
	DefaultEstimateScaleFn func() float64
	// RequestOverheadFn, when set, returns the scaled token estimate of the
	// active system instruction and tool declarations so threshold and pre-turn
	// budget compression account for overhead rather than history alone.
	RequestOverheadFn func() int
	// Logger receives structured debug/warn logs; defaults to slog.Default.
	Logger *slog.Logger
}

// Manager orchestrates the local-context defenses for one provider session.
type Manager struct {
	cfg        ManagerConfig
	masker     *Masker
	compressor *Compressor
	adaptive   *AdaptiveTracker
	exempt     map[string]bool
	logger     *slog.Logger

	latchMu              sync.Mutex
	hasFailedCompression bool

	calibMu      sync.Mutex
	calibScale   float64
	calibSampled bool

	limitMu       sync.Mutex
	reportedLimit int
}

const (
	defaultEstimateSafetyFactor = 0.85
	minCalibrationSampleTokens  = 1_000
	minCalibrationScale         = 1.0
	maxCalibrationScale         = 2.5
	calibrationEMAAlpha         = 0.5
)

// NewManager builds a Manager from cfg. A disabled config yields a pass-through.
func NewManager(cfg ManagerConfig) *Manager {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	exempt := DefaultExemptTools()

	m := &Manager{
		cfg:      cfg,
		adaptive: NewAdaptiveTracker(),
		exempt:   exempt,
		logger:   logger,
	}
	if !cfg.Enabled {
		return m
	}

	if cfg.MaskingEnabled {
		m.masker = &Masker{
			Estimate:      m.EstimateTokens,
			SessionID:     cfg.SessionID,
			ExemptTools:   exempt,
			ShellToolName: cfg.ShellToolName,
		}
	}
	if cfg.Summarize != nil {
		m.compressor = &Compressor{
			Summarize:          cfg.Summarize,
			Estimate:           m.EstimateTokens,
			CountRequestTokens: m.EstimateTokens,
			SaveTruncated:      cfg.SaveTruncated,
			CompressionPrompt:  DefaultCompressionPrompt,
		}
	}
	return m
}

// Enabled reports whether the manager applies defenses. A nil or pass-through
// manager returns false.
func (m *Manager) Enabled() bool {
	return m != nil && m.cfg.Enabled
}

// ContextLimit returns the live context window in tokens, or 0 when the
// manager is nil/disabled. The TUI footer uses it to show a usage percentage.
func (m *Manager) ContextLimit() int {
	if m == nil || !m.cfg.Enabled {
		return 0
	}
	return m.contextLimit()
}

// contextLimit resolves the window of the model that is active right now. It
// assumes the manager is enabled; every caller checks that first.
func (m *Manager) contextLimit() int {
	base := m.cfg.ContextLimit
	if m.cfg.ContextLimitFn != nil {
		if limit := m.cfg.ContextLimitFn(); limit > 0 {
			base = limit
		}
	}
	m.limitMu.Lock()
	rep := m.reportedLimit
	m.limitMu.Unlock()
	if rep > 0 && (base <= 0 || rep < base || m.contextLimitIsFallback()) {
		return rep
	}
	return base
}

func (m *Manager) contextLimitIsFallback() bool {
	if m.cfg.ContextLimitIsFallbackFn != nil {
		return m.cfg.ContextLimitIsFallbackFn()
	}
	return m.cfg.ContextLimitIsFallback
}

// ObserveReportedContextLimit records a real context window reported by the
// provider in an error response so subsequent budget checks and output-token
// clamps stop using a stale estimate.
func (m *Manager) ObserveReportedContextLimit(limit int) {
	if m == nil || !m.cfg.Enabled || limit <= 0 {
		return
	}
	m.limitMu.Lock()
	if m.reportedLimit == 0 || limit < m.reportedLimit {
		m.reportedLimit = limit
	}
	m.limitMu.Unlock()
}

// ReservedResponseTokens returns the live output-token reservation.
func (m *Manager) ReservedResponseTokens() int {
	return m.reservedResponseTokens()
}

// BudgetLimit returns ContextLimit scaled by EstimateSafetyFactor. Callers that
// decide whether history fits (compression, masking, ejection, pre-flight
// truncation) must use this, not ContextLimit, so a chars/4 underestimate
// cannot walk the request past the provider's real window. The footer gauge
// still reads ContextLimit.
func (m *Manager) BudgetLimit() int {
	if m == nil || !m.cfg.Enabled {
		return 0
	}
	limit := m.contextLimit()
	if limit <= 0 {
		return 0
	}
	factor := m.cfg.EstimateSafetyFactor
	if factor <= 0 || factor > 1 {
		factor = defaultEstimateSafetyFactor
	}
	return int(float64(limit) * factor)
}

// reservedResponseTokens resolves the output-token reservation for the live
// model, falling back to cfg.ReservedResponseTokens.
func (m *Manager) reservedResponseTokens() int {
	if m == nil {
		return 0
	}
	if m.cfg.ReservedResponseTokensFn != nil {
		if r := m.cfg.ReservedResponseTokensFn(); r > 0 {
			return r
		}
	}
	if m.cfg.ReservedResponseTokens > 0 {
		return m.cfg.ReservedResponseTokens
	}
	return 0
}

func clampCalibrationScale(v float64) float64 {
	if v < minCalibrationScale {
		return minCalibrationScale
	}
	if v > maxCalibrationScale {
		return maxCalibrationScale
	}
	return v
}

// estimateScale returns the active multiplier over chars/4 estimates: the
// live EMA calibrated from provider-reported InputTokens once sampled,
// otherwise the model's cold-start default scale (clamped to [1.0, 2.5]).
func (m *Manager) estimateScale() float64 {
	if m == nil {
		return minCalibrationScale
	}
	m.calibMu.Lock()
	sampled := m.calibSampled
	scale := m.calibScale
	m.calibMu.Unlock()
	if sampled {
		return scale
	}
	if m.cfg.DefaultEstimateScaleFn != nil {
		if s := m.cfg.DefaultEstimateScaleFn(); s > 0 {
			return clampCalibrationScale(s)
		}
	}
	if m.cfg.DefaultEstimateScale > 0 {
		return clampCalibrationScale(m.cfg.DefaultEstimateScale)
	}
	return minCalibrationScale
}

// ObserveUsage calibrates the token estimator against provider-reported
// InputTokens so denser tokenizers (such as Opus 4.7+/5.x at ~2.5 chars/token)
// cannot slip past client-side budget gates. Samples below 1,000 raw estimated
// tokens are ignored so small-turn JSON framing overhead does not skew the
// ratio.
func (m *Manager) ObserveUsage(rawEstimatedTokens, actualInputTokens int) {
	if m == nil || !m.cfg.Enabled {
		return
	}
	if rawEstimatedTokens < minCalibrationSampleTokens || actualInputTokens <= 0 {
		return
	}
	ratio := clampCalibrationScale(float64(actualInputTokens) / float64(rawEstimatedTokens))
	m.calibMu.Lock()
	if !m.calibSampled {
		m.calibScale = ratio
		m.calibSampled = true
	} else {
		m.calibScale = calibrationEMAAlpha*ratio + (1-calibrationEMAAlpha)*m.calibScale
	}
	m.calibMu.Unlock()
}

// ObserveOverflow updates calibration from a provider context-overflow error
// where actualInputTokens is a hard lower bound on the true prompt size. Unlike
// ObserveUsage, an overflow sample raises calibScale immediately without EMA
// damping and never lowers an already-higher scale.
func (m *Manager) ObserveOverflow(rawEstimatedTokens, actualInputTokens int) {
	if m == nil || !m.cfg.Enabled {
		return
	}
	if rawEstimatedTokens <= 0 || actualInputTokens <= 0 {
		return
	}
	ratio := clampCalibrationScale(float64(actualInputTokens) / float64(rawEstimatedTokens))
	current := m.estimateScale()
	m.calibMu.Lock()
	if !m.calibSampled || ratio > m.calibScale {
		m.calibScale = max(ratio, current)
		m.calibSampled = true
	}
	m.calibMu.Unlock()
}

// SeedCalibration seeds the learned tokenizer multiplier (for example from the
// last recorded round of a resumed session using the same provider and model)
// so turn one does not revert to an uncalibrated cold-start guess.
func (m *Manager) SeedCalibration(scale float64) {
	if m == nil || !m.cfg.Enabled || scale <= 0 {
		return
	}
	clamped := clampCalibrationScale(scale)
	m.calibMu.Lock()
	m.calibScale = clamped
	m.calibSampled = true
	m.calibMu.Unlock()
}

// EstimateScale returns the active chars/4 calibration multiplier (learned EMA
// when sampled, otherwise the model's cold-start scale).
func (m *Manager) EstimateScale() float64 {
	return m.estimateScale()
}

// ResetCalibration clears learned tokenizer calibration and any provider-reported
// context window override so the next estimate reflects the active model
// (call on model/provider switches).
func (m *Manager) ResetCalibration() {
	if m == nil {
		return
	}
	m.calibMu.Lock()
	m.calibScale = 0
	m.calibSampled = false
	m.calibMu.Unlock()
	m.limitMu.Lock()
	m.reportedLimit = 0
	m.limitMu.Unlock()
}

// EstimateTokens scales raw chars/4 estimation by the manager's active
// calibration multiplier.
func (m *Manager) EstimateTokens(parts []Part) int {
	raw := EstimateTokens(parts)
	if m == nil || raw <= 0 {
		return raw
	}
	scale := m.estimateScale()
	if scale <= minCalibrationScale {
		return raw
	}
	return int(math.Ceil(float64(raw) * scale))
}

// EstimateOverhead scales raw request overhead (system prompt + tools) by the
// manager's active calibration multiplier.
func (m *Manager) EstimateOverhead(system string, tools []provider.ToolDeclaration) int {
	raw := EstimateRequestOverhead(system, tools)
	if m == nil || raw <= 0 {
		return raw
	}
	scale := m.estimateScale()
	if scale <= minCalibrationScale {
		return raw
	}
	return int(math.Ceil(float64(raw) * scale))
}

// MessageBudget calculates the available token budget for messages after
// subtracting system/tool overhead and reserved response tokens from BudgetLimit.
// It is clamped to at least 1 so pre-flight truncation always receives a valid target.
func (m *Manager) MessageBudget(overheadTokens int) int {
	if m == nil || !m.cfg.Enabled {
		return 0
	}
	limit := m.BudgetLimit()
	if limit <= 0 {
		return 0
	}
	reserved := m.reservedResponseTokens()
	budget := limit - overheadTokens - reserved
	if budget < 1 {
		return 1
	}
	return budget
}

// ResetCompressionFailure clears the summarizer-failure latch so the next
// PrepareTurn may attempt summarization again (manual /compress or a model switch).
func (m *Manager) ResetCompressionFailure() {
	if m == nil {
		return
	}
	m.latchMu.Lock()
	m.hasFailedCompression = false
	m.latchMu.Unlock()
}

func (m *Manager) getFailedCompression() bool {
	if m == nil {
		return false
	}
	m.latchMu.Lock()
	defer m.latchMu.Unlock()
	return m.hasFailedCompression
}

func (m *Manager) setFailedCompression(val bool) {
	if m == nil {
		return
	}
	m.latchMu.Lock()
	m.hasFailedCompression = val
	m.latchMu.Unlock()
}

// CompressionAvailable reports whether manual compression can run: the manager
// must be enabled and have a configured summarizer. It is false for nil or
// disabled managers (gemini-native and openai-responses paths).
func (m *Manager) CompressionAvailable() bool {
	return m != nil && m.cfg.Enabled && m.compressor != nil
}

// SetRequestOverheadFn wires a callback returning the scaled token estimate of
// the active system instruction and tool declarations. SetContextManager
// attaches the runner's live estimator automatically so callers of
// NewContextManager do not need an extra parameter.
func (m *Manager) SetRequestOverheadFn(fn func() int) {
	if m == nil {
		return
	}
	m.cfg.RequestOverheadFn = fn
}

// HasSaveTruncated reports whether a truncated-output saver is already wired.
func (m *Manager) HasSaveTruncated() bool {
	if m == nil {
		return false
	}
	return m.cfg.SaveTruncated != nil
}

// SetSaveTruncatedFn wires a host-backed spill saver for truncated tool outputs
// during compression. Runners attach their spill writer automatically.
func (m *Manager) SetSaveTruncatedFn(fn func(content, toolName string) (string, error)) {
	if m == nil {
		return
	}
	m.cfg.SaveTruncated = fn
	if m.compressor != nil {
		m.compressor.SaveTruncated = fn
	}
}

func (m *Manager) requestOverhead() int {
	if m == nil || m.cfg.RequestOverheadFn == nil {
		return 0
	}
	if ov := m.cfg.RequestOverheadFn(); ov > 0 {
		return ov
	}
	return 0
}

// ForceCompress summarizes history immediately, bypassing the budget and
// threshold checks, and returns the (possibly unchanged) history plus the
// compression info. It is a no-op returning the original history and a
// CompressionNoOp status when compression is unavailable or history is empty.
func (m *Manager) ForceCompress(ctx context.Context, history []Message) ([]Message, CompressionInfo, error) {
	if !m.CompressionAvailable() || len(history) == 0 {
		return history, CompressionInfo{Status: CompressionNoOp}, nil
	}
	m.ResetCompressionFailure()
	preserveFraction := m.cfg.PreserveFraction
	if preserveFraction <= 0 {
		preserveFraction = DefaultLocalPreserveFraction
	}
	original := m.EstimateTokens(flattenParts(history))
	overhead := m.requestOverhead()
	opts := CompressOptions{
		History:            history,
		Force:              true,
		OriginalTokenCount: original,
		EffectiveLimit:     m.BudgetLimit(),
		TargetTokens:       m.MessageBudget(overhead),
		PreserveFraction:   preserveFraction,
	}
	if WillCompress(opts) && m.cfg.OnWillCompress != nil {
		m.cfg.OnWillCompress(ctx, "manual")
	}
	res, err := m.compressor.Compress(ctx, opts)
	if err != nil {
		return history, res.Info, fmt.Errorf("manual compression failed: %w", err)
	}
	if res.NewHistory != nil {
		return res.NewHistory, res.Info, nil
	}
	return history, res.Info, nil
}

// PrepareTurnReport summarizes which context defenses mutated history during PrepareTurn.
type PrepareTurnReport struct {
	EjectedCount    int
	MaskedCount     int
	PrunedCount     int
	Compressed      bool
	CompressionInfo CompressionInfo
}

// PrimaryBreakReason returns the highest-impact defense that mutated history
// during PrepareTurn, or "" when history was untouched.
func (r PrepareTurnReport) PrimaryBreakReason() string {
	switch {
	case r.Compressed:
		return "compression"
	case r.MaskedCount > 0:
		return "masking"
	case r.PrunedCount > 0:
		return "reasoning-prune"
	case r.EjectedCount > 0:
		return "ejection"
	default:
		return ""
	}
}

// PrepareTurn applies ejection, masking, and (when over budget) compression to
// history before a generate request. It returns the transformed history and a
// best-effort error; callers should proceed with the returned history even when
// err is non-nil (the defenses degrade gracefully). It is a no-op when disabled.
func (m *Manager) PrepareTurn(ctx context.Context, history []Message, turnIndex int) ([]Message, error) {
	out, _, err := m.PrepareTurnWithReport(ctx, history, turnIndex)
	return out, err
}

// PrepareTurnWithReport is PrepareTurn plus a summary of which defenses mutated history.
func (m *Manager) PrepareTurnWithReport(ctx context.Context, history []Message, turnIndex int) ([]Message, PrepareTurnReport, error) {
	var rep PrepareTurnReport
	if m == nil || !m.cfg.Enabled || len(history) == 0 {
		return history, rep, nil
	}

	historyTokens := -1 // < 0 means uncomputed or invalidated by a history mutation
	history, rep.EjectedCount, historyTokens = m.applyEjection(history, historyTokens)
	history, rep.MaskedCount = m.applyMasking(history)
	if rep.MaskedCount > 0 {
		historyTokens = -1
	}
	history, rep.PrunedCount = m.applyReasoningPrune(history)
	if rep.PrunedCount > 0 {
		historyTokens = -1
	}
	var err error
	history, rep.Compressed, rep.CompressionInfo, err = m.applyBudgetCompression(ctx, history, turnIndex, historyTokens)
	return history, rep, err
}

// ejectionTriggerFraction is the share of the context limit that must be in use
// before stale write_file content is ejected. Ejecting earlier wastes the
// model's access to its own recent writes for no token benefit, so ejection only
// fires once the conversation is genuinely approaching the budget (it still runs
// before threshold compression, which triggers higher, at ProactiveCompressAt).
const ejectionTriggerFraction = 0.6

func (m *Manager) applyEjection(history []Message, historyTokens int) ([]Message, int, int) {
	if !m.cfg.EjectionEnabled || m.cfg.WriteFileToolName == "" {
		return history, 0, historyTokens
	}
	// Only eject under real budget pressure. With retaining headroom, write_file
	// content keeps the model's recent writes visible and avoids needlessly
	// mutating its prior tool calls.
	if m.contextLimit() > 0 {
		if historyTokens < 0 {
			historyTokens = m.EstimateTokens(flattenParts(history))
		}
		if float64(historyTokens) < ejectionTriggerFraction*float64(m.BudgetLimit()) {
			return history, 0, historyTokens
		}
	}
	res := EjectStaleWriteFileContent(history, WriteFileEjectionOptions{
		WriteFileToolName: m.cfg.WriteFileToolName,
		ExemptTools:       m.exempt,
		ProtectLatestTurn: true,
		MinAgeTurns:       m.cfg.EjectionMinAgeTurns,
		MinTokensPerCall:  m.cfg.EjectionMinTokensPerCall,
		Estimate:          m.EstimateTokens,
	})
	if res.EjectedCount > 0 {
		m.logger.Debug("context: ejected stale write_file content",
			"ejected", res.EjectedCount, "tokensSaved", res.TokensSaved)
		historyTokens = -1
	}
	return res.NewHistory, res.EjectedCount, historyTokens
}

func (m *Manager) applyMasking(history []Message) ([]Message, int) {
	if m.masker == nil {
		return history, 0
	}
	protectionFraction := m.cfg.MaskingProtectionFraction
	if protectionFraction <= 0 {
		protectionFraction = DefaultLocalMaskingProtectionFraction
	}
	prunableFraction := m.cfg.MaskingPrunableFraction
	if prunableFraction <= 0 {
		prunableFraction = DefaultLocalMaskingPrunableFraction
	}
	cfg := GetLocalMaskingDefaults(LocalMaskingSettings{
		ContextLimit:       m.BudgetLimit(),
		Enabled:            true,
		ProtectionFraction: protectionFraction,
		PrunableFraction:   prunableFraction,
		ProtectLatestTurn:  m.cfg.MaskingProtectLatestTurn,
	})
	res, err := m.masker.Mask(history, cfg)
	if err != nil {
		m.logger.Warn("context: tool-output masking failed", "error", err)
		return history, 0
	}
	if res.MaskedCount > 0 {
		m.logger.Debug("context: masked tool outputs",
			"masked", res.MaskedCount, "tokensSaved", res.TokensSaved)
	}
	return res.NewHistory, res.MaskedCount
}

func (m *Manager) reasoningPruneEnabled() bool {
	if m.cfg.ReasoningPruneFn != nil {
		return m.cfg.ReasoningPruneFn()
	}
	return m.cfg.ReasoningPruneEnabled
}

func (m *Manager) applyReasoningPrune(history []Message) ([]Message, int) {
	if !m.reasoningPruneEnabled() {
		return history, 0
	}
	protectionFraction := m.cfg.MaskingProtectionFraction
	if protectionFraction <= 0 {
		protectionFraction = DefaultLocalMaskingProtectionFraction
	}
	prunableFraction := m.cfg.MaskingPrunableFraction
	if prunableFraction <= 0 {
		prunableFraction = DefaultLocalMaskingPrunableFraction
	}
	maskCfg := GetLocalMaskingDefaults(LocalMaskingSettings{
		ContextLimit:       m.BudgetLimit(),
		Enabled:            true,
		ProtectionFraction: protectionFraction,
		PrunableFraction:   prunableFraction,
		ProtectLatestTurn:  true,
	})
	res := PruneReasoning(history, ReasoningPruneConfig{
		ProtectionThresholdTokens:  maskCfg.ProtectionThresholdTokens,
		MinPrunableThresholdTokens: maskCfg.MinPrunableThresholdTokens,
	}, m.EstimateTokens)
	if res.PrunedCount > 0 {
		m.logger.Debug("context: pruned older reasoning turns",
			"pruned", res.PrunedCount, "tokensSaved", res.TokensSaved)
	}
	return res.NewHistory, res.PrunedCount
}

const minCompressionReductionFraction = 0.1 // OpenCode's loop guard, issue #27924

func unproductive(info CompressionInfo) bool {
	switch info.Status {
	case CompressionFailedEmptySummary, CompressionFailedInflatedTokenCount:
		return true
	case Compressed:
		saved := info.OriginalTokenCount - info.NewTokenCount
		return float64(saved) < minCompressionReductionFraction*float64(info.OriginalTokenCount)
	}
	return false
}

func (m *Manager) applyBudgetCompression(ctx context.Context, history []Message, turnIndex, historyTokens int) ([]Message, bool, CompressionInfo, error) {
	if m.compressor == nil {
		return history, false, CompressionInfo{}, nil
	}

	if historyTokens < 0 {
		historyTokens = m.EstimateTokens(flattenParts(history))
	}
	overhead := m.requestOverhead()
	promptTokens := historyTokens + overhead

	// The pre-turn budget layer only forces compression early; the normal
	// threshold check (inside Compress) still runs when the budget does not
	// trigger, so threshold-based compression is never skipped.
	budgetTriggered := false
	if m.cfg.BudgetEnabled {
		assessment := AssessTurnBudget(PreTurnBudgetInput{
			CurrentHistoryTokens:   promptTokens,
			ContextLimit:           m.BudgetLimit(),
			ReservedResponseTokens: m.reservedResponseTokens(),
			ProactiveCompressAt:    m.cfg.ProactiveCompressAt,
		})
		budgetTriggered = assessment.ShouldCompressFirst
	}

	preserveFraction := m.cfg.PreserveFraction
	if preserveFraction <= 0 {
		preserveFraction = DefaultLocalPreserveFraction
	}
	threshold := m.effectiveThreshold(turnIndex)
	if !budgetTriggered && !belowThreshold(promptTokens, threshold, m.BudgetLimit()) {
		budgetTriggered = true
	}
	opts := CompressOptions{
		History:            history,
		BudgetTriggered:    budgetTriggered,
		OriginalTokenCount: historyTokens,
		Threshold:          threshold,
		EffectiveLimit:     m.BudgetLimit(),
		TargetTokens:       m.MessageBudget(overhead),
		PreserveFraction:   preserveFraction,
		HasFailedAttempt:   m.getFailedCompression(),
	}
	if WillCompress(opts) && m.cfg.OnWillCompress != nil {
		m.cfg.OnWillCompress(ctx, "auto")
	}
	res, err := m.compressor.Compress(ctx, opts)
	if err != nil {
		if ctx.Err() == nil && !errors.Is(err, context.Canceled) {
			m.setFailedCompression(true)
		}
		m.logger.Warn("context: compression failed", "error", err)
		return history, false, res.Info, err
	}

	// Latch the failure flag on any unproductive outcome when not manual/forced.
	if unproductive(res.Info) && !opts.Force {
		m.setFailedCompression(true)
	}

	if m.adaptiveEnabled() && (res.Info.Status == Compressed || res.Info.Status == CompressionFailedInflatedTokenCount) {
		m.adaptive.RecordCompressionResult(m.cfg.SessionID,
			res.Info.OriginalTokenCount, res.Info.NewTokenCount, turnIndex)
	}
	if res.NewHistory != nil {
		m.logger.Debug("context: compressed history",
			"before", res.Info.OriginalTokenCount, "after", res.Info.NewTokenCount)
		return res.NewHistory, true, res.Info, nil
	}
	return history, false, res.Info, nil
}

func (m *Manager) adaptiveEnabled() bool {
	if m.cfg.AdaptiveEnabledFn != nil {
		return m.cfg.AdaptiveEnabledFn()
	}
	return m.cfg.AdaptiveEnabled
}

func (m *Manager) effectiveThreshold(turnIndex int) float64 {
	base := m.cfg.CompressionThreshold
	if m.cfg.CompressionThresholdFn != nil {
		if live := m.cfg.CompressionThresholdFn(); live > 0 {
			base = live
		}
	}
	if base <= 0 {
		base = DefaultLocalCompressionThreshold
	}
	if !m.adaptiveEnabled() {
		return base
	}
	return m.adaptive.EffectiveCompressionThreshold(base, EffectiveThresholdOptions{
		SessionID:           m.cfg.SessionID,
		CurrentTurnIndex:    turnIndex,
		UserOverridePresent: m.cfg.CompressionThresholdUserSet,
		CooldownTurns:       m.cfg.AdaptiveCooldownTurns,
		Floor:               m.cfg.AdaptiveFloor,
	})
}
