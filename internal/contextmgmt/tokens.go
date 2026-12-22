package contextmgmt

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"math"

	"github.com/undeadindustries/sagittarius/internal/provider"
)

// Token estimation is a deterministic heuristic ported from the fork
// (utils/tokenCalculation.ts estimateTokenCountSync). It deliberately avoids a
// real tokenizer dependency: the budget math only needs a stable, conservative
// approximation, and pulling in a heavyweight BPE tokenizer would violate the
// stdlib-first guideline. The approximation is:
//
//   - ASCII text: defaultCharsPerToken characters per token (~4 chars/token).
//   - Non-ASCII (CJK, emoji, …): nonASCIITokensPerChar tokens per character,
//     conservatively high to avoid underestimating multi-byte scripts.
//   - functionResponse: name length plus JSON-encoded response length / cpt.
//   - Any other part (e.g. functionCall): JSON-encoded length / cpt.
const (
	// defaultCharsPerToken is the divisor applied to ASCII character counts.
	defaultCharsPerToken = 4
	// nonASCIITokensPerChar is the per-character cost for non-ASCII runes.
	nonASCIITokensPerChar = 1.5
	// maxCharsForFullHeuristic bounds the per-character scan; above it a faster
	// length/cpt approximation is used to avoid pathological cost on huge blobs.
	maxCharsForFullHeuristic = 100_000
	// maxASCII is the highest code point treated as single-byte/ASCII.
	maxASCII = 127

	// Vision token estimation heuristics (768px tile grid, matching Gemini /
	// OpenAI / Anthropic conservative bounds without pulling in a tokenizer).
	imageTileSizePx         = 768
	imageTokensPerTile      = 258
	imageDefaultTokens      = 1200
	imageMaxEstimatedTokens = 4096
)

// EstimateFn estimates the token count of a slice of parts. It matches the
// shape the fork mocks in its unit tests so masking/ejection can be tested with
// deterministic token values.
type EstimateFn func(parts []provider.Part) int

// EstimateTokens returns a heuristic token count for the supplied parts.
// It is deterministic and side-effect free. See the package constants for the
// approximation used and its rationale.
func EstimateTokens(parts []provider.Part) int {
	total := 0.0
	for i := range parts {
		total += estimatePartTokens(parts[i])
	}
	return int(math.Floor(total))
}

// EstimateRequestOverhead calculates the token overhead of the system instruction
// plus all tool declarations in the request.
func EstimateRequestOverhead(system string, tools []provider.ToolDeclaration) int {
	total := 0.0
	if system != "" {
		total += estimateTextTokens(system)
	}
	for i := range tools {
		total += jsonLen(tools[i]) / defaultCharsPerToken
	}
	return int(math.Ceil(total))
}

func estimatePartTokens(part provider.Part) float64 {
	switch {
	case part.FunctionResponse != nil:
		return estimateFunctionResponseTokens(part.FunctionResponse)
	case part.FunctionCall != nil:
		return jsonLen(part) / defaultCharsPerToken
	case part.InlineData != nil && len(part.InlineData.Data) > 0:
		return float64(EstimateImageTokens(*part.InlineData))
	case part.Text != "" || part.Reasoning != "":
		var total float64
		if part.Text != "" {
			total += estimateTextTokens(part.Text)
		}
		if part.Reasoning != "" {
			total += estimateTextTokens(part.Reasoning)
		}
		return total
	default:
		return 0
	}
}

func estimateTextTokens(text string) float64 {
	if len(text) > maxCharsForFullHeuristic {
		return float64(len(text)) / defaultCharsPerToken
	}
	tokens := 0.0
	asciiPerChar := 1.0 / defaultCharsPerToken
	for _, r := range text {
		if r <= maxASCII {
			tokens += asciiPerChar
		} else {
			tokens += nonASCIITokensPerChar
		}
	}
	return tokens
}

func estimateFunctionResponseTokens(fr *provider.FunctionResponse) float64 {
	tokens := float64(len(fr.Name)) / defaultCharsPerToken
	if len(fr.Response) > 0 {
		tokens += jsonLen(fr.Response) / defaultCharsPerToken
	}
	for _, img := range fr.Images {
		if len(img.Data) > 0 {
			tokens += float64(EstimateImageTokens(img))
		}
	}
	return tokens
}

// EstimateImageTokens estimates the vision token cost of one inline image using
// a 768px tile grid (falling back to 1200 tokens when dimensions are unknown).
func EstimateImageTokens(img provider.InlineData) int {
	if len(img.Data) == 0 {
		return 0
	}
	if img.Width <= 0 || img.Height <= 0 {
		return imageDefaultTokens
	}
	tilesX := (img.Width + imageTileSizePx - 1) / imageTileSizePx
	tilesY := (img.Height + imageTileSizePx - 1) / imageTileSizePx
	tokens := tilesX * tilesY * imageTokensPerTile
	if tokens < imageTokensPerTile {
		return imageTokensPerTile
	}
	if tokens > imageMaxEstimatedTokens {
		return imageMaxEstimatedTokens
	}
	return tokens
}

// byteCountWriter counts bytes written to it without allocating a buffer.
type byteCountWriter int64

func (w *byteCountWriter) Write(p []byte) (int, error) {
	*w += byteCountWriter(len(p))
	return len(p), nil
}

// jsonLen returns the length of the compact JSON encoding of v, or 0 when v is
// not encodable. The encoder disables HTML escaping to mirror JS JSON.stringify
// byte counts for typical payloads.
func jsonLen(v any) float64 {
	var w byteCountWriter
	if err := jsonv2.MarshalWrite(&w, v, json.DefaultOptionsV1(), jsontext.EscapeForHTML(false)); err != nil {
		return 0
	}
	return float64(w)
}
