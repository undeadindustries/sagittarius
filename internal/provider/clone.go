package provider

import (
	"maps"
	"slices"
)

// CloneMessages returns a deep copy of msgs so forked conversations and
// concurrent readers cannot observe or mutate each other's history slices,
// tool call arguments, tool responses, inline attachments, or signatures.
// Returns nil when msgs is empty.
func CloneMessages(msgs []Message) []Message {
	if len(msgs) == 0 {
		return nil
	}
	out := make([]Message, len(msgs))
	for i, m := range msgs {
		out[i] = cloneMessage(m)
	}
	return out
}

func cloneMessage(m Message) Message {
	cp := m
	if len(m.Parts) > 0 {
		cp.Parts = make([]Part, len(m.Parts))
		for i, p := range m.Parts {
			cp.Parts[i] = clonePart(p)
		}
	} else if m.Parts != nil {
		cp.Parts = []Part{}
	}
	return cp
}

func clonePart(p Part) Part {
	cp := p
	if p.FunctionCall != nil {
		tc := *p.FunctionCall
		tc.Args = cloneMap(tc.Args)
		cp.FunctionCall = &tc
	}
	if p.FunctionResponse != nil {
		fr := *p.FunctionResponse
		fr.Response = cloneMap(fr.Response)
		if len(p.FunctionResponse.Images) > 0 {
			fr.Images = make([]InlineData, len(p.FunctionResponse.Images))
			for i, img := range p.FunctionResponse.Images {
				img.Data = slices.Clone(img.Data)
				fr.Images[i] = img
			}
		} else if p.FunctionResponse.Images != nil {
			fr.Images = []InlineData{}
		}
		cp.FunctionResponse = &fr
	}
	if p.InlineData != nil {
		id := *p.InlineData
		id.Data = slices.Clone(id.Data)
		cp.InlineData = &id
	}
	cp.ThoughtSignature = slices.Clone(p.ThoughtSignature)
	return cp
}

func cloneMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	cp := maps.Clone(m)
	for k, v := range cp {
		cp[k] = cloneAny(v)
	}
	return cp
}

func cloneAny(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return cloneMap(x)
	case []any:
		if x == nil {
			return nil
		}
		cp := make([]any, len(x))
		for i, elem := range x {
			cp[i] = cloneAny(elem)
		}
		return cp
	default:
		return v
	}
}
