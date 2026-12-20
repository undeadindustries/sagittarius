package provider

import (
	"strconv"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
)

const anthropicMaxToolIDLen = 64

// FilterHistoryForTarget returns a view of history safe for the target
// (provider, model, wire) without mutating the underlying slice.
//
// Rules (OpenCode / DeepSeek TUI pattern):
//   - RoleUser messages pass through untouched.
//   - Same provider (and compatible wire): keep ThoughtSignature,
//     RedactedThinking, and Reasoning intact. Same-provider model changes
//     preserve signatures (Anthropic drop_block handles any binding mismatch).
//   - Different provider, different wire, or unknown provenance (legacy JSONL
//     without Round metadata): drop ThoughtSignature, RedactedThinking, and
//     Reasoning on the outbound view so foreign signatures/reasoning never
//     reach an incompatible provider.
func FilterHistoryForTarget(
	history []Message,
	targetProvider, targetModel string,
	targetWire config.WireFormat,
) []Message {
	_ = targetModel
	if len(history) == 0 {
		return history
	}
	normTarget := config.NormalizeProviderID(targetProvider)
	if normTarget == "" && targetWire == "" {
		return history
	}

	var out []Message
	for i := range history {
		msg := history[i]
		if msg.Role != RoleModel || messageProvenanceMatches(msg, normTarget, targetWire) {
			if out != nil {
				out = append(out, msg)
			}
			continue
		}

		filtered, changed := stripProviderBoundParts(msg)
		if !changed {
			if out != nil {
				out = append(out, msg)
			}
			continue
		}
		if out == nil {
			out = make([]Message, i, len(history))
			copy(out, history[:i])
		}
		if len(filtered.Parts) > 0 {
			out = append(out, filtered)
		}
	}
	if out == nil {
		out = history
	}
	if targetWire == config.WireFormatAnthropic {
		out = normalizeToolCallIDsForAnthropic(out)
	}
	return out
}

func isAnthropicSafeToolID(id string) bool {
	if len(id) == 0 || len(id) > anthropicMaxToolIDLen {
		return false
	}
	for i := range len(id) {
		c := id[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func sanitizeAnthropicIDPrefix(id string) string {
	var b strings.Builder
	b.Grow(len(id))
	for i := range len(id) {
		c := id[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
		if b.Len() >= 24 {
			break
		}
	}
	return strings.Trim(b.String(), "_")
}

// normalizeToolCallIDsForAnthropic remaps any tool-call ID that violates
// Anthropic's ^[a-zA-Z0-9_-]{1,64}$ rule (e.g. OpenAI Responses pipe-delimited
// 400+ char IDs) consistently across calls and responses without mutating the
// input history slice or its FunctionCall / FunctionResponse structs.
func normalizeToolCallIDsForAnthropic(history []Message) []Message {
	idMap := map[string]string(nil)
	seq := 0
	mapID := func(id string) (string, bool) {
		if id == "" || isAnthropicSafeToolID(id) {
			return id, false
		}
		if mapped, ok := idMap[id]; ok {
			return mapped, true
		}
		if idMap == nil {
			idMap = make(map[string]string)
		}
		seq++
		head := "toolu_x_" + strconv.Itoa(seq)
		if suffix := sanitizeAnthropicIDPrefix(id); suffix != "" {
			cand := head + "_" + suffix
			if len(cand) > anthropicMaxToolIDLen {
				cand = cand[:anthropicMaxToolIDLen]
			}
			head = cand
		}
		idMap[id] = head
		return head, true
	}

	var out []Message
	for i := range history {
		msg := history[i]
		var partsCopy []Part
		for j, p := range msg.Parts {
			if p.FunctionCall != nil {
				if mapped, changed := mapID(p.FunctionCall.ID); changed {
					if partsCopy == nil {
						partsCopy = append([]Part(nil), msg.Parts...)
					}
					fc := *p.FunctionCall
					fc.ID = mapped
					partsCopy[j].FunctionCall = &fc
				}
			}
			if p.FunctionResponse != nil {
				if mapped, changed := mapID(p.FunctionResponse.CallID); changed {
					if partsCopy == nil {
						partsCopy = append([]Part(nil), msg.Parts...)
					}
					fr := *p.FunctionResponse
					fr.CallID = mapped
					partsCopy[j].FunctionResponse = &fr
				}
			}
		}
		if partsCopy != nil {
			if out == nil {
				out = make([]Message, i, len(history))
				copy(out, history[:i])
			}
			msg.Parts = partsCopy
		}
		if out != nil {
			out = append(out, msg)
		}
	}
	if out == nil {
		return history
	}
	return out
}

func messageProvenanceMatches(msg Message, normTarget string, targetWire config.WireFormat) bool {
	normMsg := config.NormalizeProviderID(msg.Provider)
	if normMsg == "" {
		// Unknown provenance (e.g. legacy JSONL without Round metadata):
		// drop provider-bound data rather than risking a 400.
		return false
	}
	if normTarget != "" && normMsg != normTarget {
		return false
	}
	if msg.Wire != "" && targetWire != "" && msg.Wire != targetWire {
		return false
	}
	return true
}

func stripProviderBoundParts(msg Message) (Message, bool) {
	changed := false
	parts := make([]Part, 0, len(msg.Parts))
	for _, p := range msg.Parts {
		hasBound := len(p.ThoughtSignature) > 0 || p.RedactedThinking != "" || p.Reasoning != ""
		if !hasBound {
			parts = append(parts, p)
			continue
		}
		changed = true
		p.ThoughtSignature = nil
		p.RedactedThinking = ""
		p.Reasoning = ""
		if p.Text == "" && p.FunctionCall == nil && p.FunctionResponse == nil {
			continue
		}
		parts = append(parts, p)
	}
	if !changed {
		return msg, false
	}
	return Message{
		Role:     msg.Role,
		Parts:    parts,
		Provider: msg.Provider,
		Model:    msg.Model,
		Wire:     msg.Wire,
	}, true
}
