package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"sync/atomic"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/undeadindustries/sagittarius/internal/promptimg"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/tools"
)

// DiscoveredTool is an MCP tool ready for registration in the tool registry.
type DiscoveredTool struct {
	client     *Client
	tool       *sdkmcp.Tool
	wireName   string
	serverName string
	toolName   string
	trust      bool
	// readOnly reports that this tool is safe in read-only modes. Resolved once
	// at construction from the server config and the tool's own annotations,
	// the same lifetime as trust; changing either setting needs /mcp reload.
	readOnly bool
	// prune is owned by the Manager and shared by every discovered tool, so a
	// live settings toggle applies without rediscovery. Nil means never prune.
	prune *atomic.Bool
}

// pruneDescriptionLimit caps an MCP tool description when pruning is on.
// Verbose servers routinely ship multi-kilobyte descriptions per tool, which
// dominate the request before the conversation even starts.
const pruneDescriptionLimit = 200

// Name returns the qualified wire tool name.
func (t *DiscoveredTool) Name() string { return t.wireName }

// RequiresConfirmation reports whether user confirmation is needed before execution.
func (t *DiscoveredTool) RequiresConfirmation() bool { return !t.trust }

// ReadOnlyHint reports whether this tool may run in ask mode, plan mode, and the
// /readonly posture. It satisfies the optional read-only interface the tool
// scheduler probes, so an MCP tool that modifies nothing is no longer denied
// alongside one that does.
func (t *DiscoveredTool) ReadOnlyHint() bool { return t.readOnly }

// Declaration returns the provider tool schema.
func (t *DiscoveredTool) Declaration() provider.ToolDeclaration {
	params := map[string]any{"type": "object", "properties": map[string]any{}}
	if t.tool.InputSchema != nil {
		if m, ok := normalizeSchema(t.tool.InputSchema); ok {
			params = m
		}
	}
	prune := t.prune != nil && t.prune.Load()
	if prune {
		params = withoutPropertyDescriptions(params)
	}
	desc := t.tool.Description
	if desc == "" {
		desc = fmt.Sprintf("MCP tool %s from server %s", t.toolName, t.serverName)
	}
	if prune {
		desc = truncateRunes(desc, pruneDescriptionLimit)
	}
	return provider.ToolDeclaration{
		Name:        t.wireName,
		Description: desc,
		Parameters:  params,
	}
}

// Execute calls the remote MCP tool and returns its structured JSON payload.
func (t *DiscoveredTool) Execute(ctx context.Context, args map[string]any) (map[string]any, error) {
	res, err := t.ExecuteMultimodal(ctx, args)
	if err != nil {
		return nil, err
	}
	return res.Data, nil
}

// ExecuteMultimodal calls the remote MCP tool, preserving text output in Data
// while extracting validated ImageContent and image-typed EmbeddedResource
// blocks into Images so raw base64 is never dumped into prompt text.
func (t *DiscoveredTool) ExecuteMultimodal(ctx context.Context, args map[string]any) (tools.ToolResult, error) {
	result, err := t.client.CallTool(ctx, t.toolName, args)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return tools.ToolResult{}, ctxErr
		}
		return tools.ToolResult{Data: map[string]any{"error": err.Error()}}, nil
	}
	return formatCallResultMultimodal(result), nil
}

// withoutPropertyDescriptions returns a shallow copy of the schema with each
// property's "description" removed. It copies rather than deleting in place:
// the schema map belongs to the sdkmcp.Tool that every Declaration call reads,
// so mutating it would corrupt the unpruned form permanently and race with a
// concurrent caller.
func withoutPropertyDescriptions(params map[string]any) map[string]any {
	props, ok := params["properties"].(map[string]any)
	if !ok {
		return params
	}
	trimmed := make(map[string]any, len(props))
	for name, v := range props {
		prop, ok := v.(map[string]any)
		if !ok {
			trimmed[name] = v
			continue
		}
		clean := make(map[string]any, len(prop))
		for k, pv := range prop {
			if k == "description" {
				continue
			}
			clean[k] = pv
		}
		trimmed[name] = clean
	}
	out := make(map[string]any, len(params))
	for k, v := range params {
		out[k] = v
	}
	out["properties"] = trimmed
	return out
}

// truncateRunes cuts s to at most limit runes, backing off to a rune boundary
// so a multi-byte description never ends in a broken sequence.
func truncateRunes(s string, limit int) string {
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit-3]) + "..."
}

func newDiscoveredTool(client *Client, tool *sdkmcp.Tool, prune *atomic.Bool) *DiscoveredTool {
	return &DiscoveredTool{
		client:     client,
		tool:       tool,
		wireName:   FormatToolName(client.cfg.Name, tool.Name),
		serverName: client.cfg.Name,
		toolName:   tool.Name,
		trust:      client.cfg.Trust,
		readOnly:   toolIsReadOnly(tool, client.cfg),
		prune:      prune,
	}
}

func hasGlobMeta(s string) bool {
	return strings.ContainsAny(s, "*?[")
}

// matchReadOnlyTools reports whether toolName is admitted by cfg.ReadOnlyTools,
// distinguishing exact tool-name matches from glob pattern matches so UI
// provenance never lets a user toggle off a glob-matched entry one by one.
func matchReadOnlyTools(patterns []string, toolName string) (matched, exact bool) {
	for _, p := range patterns {
		if p == toolName {
			return true, true
		}
	}
	for _, p := range patterns {
		if hasGlobMeta(p) {
			if ok, err := path.Match(p, toolName); err == nil && ok {
				return true, false
			}
		}
	}
	return false, false
}

// toolIsReadOnly decides whether an MCP tool may run in a read-only mode.
//
// An explicit readOnlyTools entry (exact name or path.Match glob) always wins:
// it is the user vouching for a tool directly, and it is the only route for
// the many servers that ship no annotations at all (the SDK types readOnlyHint
// as a plain bool, so "omitted" and "declared false" are indistinguishable and
// both must fail closed).
//
// Otherwise the server's own readOnlyHint is honored, but only when the server
// is trusted. The MCP spec states that annotations are hints which "are not
// guaranteed to provide a faithful description of tool behavior" and that
// clients "should never make tool use decisions based on ToolAnnotations
// received from untrusted servers", so an untrusted server cannot talk its way
// into ask mode by asserting its own harmlessness.
func toolIsReadOnly(tool *sdkmcp.Tool, cfg ServerConfig) bool {
	if tool == nil {
		return false
	}
	if matched, _ := matchReadOnlyTools(cfg.ReadOnlyTools, tool.Name); matched {
		return true
	}
	if !cfg.Trust {
		return false
	}
	return tool.Annotations != nil && tool.Annotations.ReadOnlyHint
}

func normalizeSchema(raw any) (map[string]any, bool) {
	switch v := raw.(type) {
	case map[string]any:
		return v, true
	default:
		data, err := json.Marshal(raw)
		if err != nil {
			return nil, false
		}
		var out map[string]any
		if err := json.Unmarshal(data, &out); err != nil {
			return nil, false
		}
		return out, true
	}
}

func formatCallResultMultimodal(result *sdkmcp.CallToolResult) tools.ToolResult {
	if result == nil {
		return tools.ToolResult{Data: map[string]any{"result": ""}}
	}
	if result.IsError {
		text, _, _ := extractMCPContent(result.Content)
		return tools.ToolResult{Data: map[string]any{"error": text}}
	}
	text, images, warnings := extractMCPContent(result.Content)
	var data map[string]any
	if result.StructuredContent != nil {
		data = map[string]any{"result": result.StructuredContent}
	} else {
		data = map[string]any{"result": text}
	}
	if len(warnings) > 0 {
		data["image_warnings"] = warnings
	}
	return tools.ToolResult{Data: data, Images: images}
}

func extractMCPContent(blocks []sdkmcp.Content) (text string, images []provider.InlineData, warnings []string) {
	if len(blocks) == 0 {
		return "", nil, nil
	}
	var textParts []string
	var otherBlocks []sdkmcp.Content
	sawMediaBlock := false

	for _, block := range blocks {
		switch b := block.(type) {
		case *sdkmcp.TextContent:
			if b != nil {
				textParts = append(textParts, b.Text)
			}
		case *sdkmcp.ImageContent:
			if b == nil {
				continue
			}
			sawMediaBlock = true
			img, warn := decodeAndValidateMCPImage(b.MIMEType, b.Data)
			if warn != "" {
				warnings = append(warnings, warn)
				continue
			}
			images = append(images, img)
		case *sdkmcp.EmbeddedResource:
			if b == nil || b.Resource == nil {
				continue
			}
			if b.Resource.Text != "" {
				textParts = append(textParts, b.Resource.Text)
				continue
			}
			if len(b.Resource.Blob) > 0 {
				normMIME := promptimg.NormalizeMIME(b.Resource.MIMEType)
				if promptimg.Allowed(normMIME) || ((normMIME == "" || normMIME == "application/octet-stream") && promptimg.SniffMIME(b.Resource.Blob) != "") {
					sawMediaBlock = true
					img, warn := decodeAndValidateMCPImage(b.Resource.MIMEType, b.Resource.Blob)
					if warn != "" {
						warnings = append(warnings, warn)
						continue
					}
					images = append(images, img)
					continue
				}
				mimeLabel := b.Resource.MIMEType
				if strings.TrimSpace(mimeLabel) == "" {
					mimeLabel = "application/octet-stream"
				}
				textParts = append(textParts, fmt.Sprintf("[Binary resource omitted: %s, %d bytes]", mimeLabel, len(b.Resource.Blob)))
				continue
			}
			otherBlocks = append(otherBlocks, block)
		default:
			otherBlocks = append(otherBlocks, block)
		}
	}

	if len(textParts) > 0 {
		return strings.Join(textParts, "\n"), images, warnings
	}
	if len(images) > 0 {
		descs := make([]string, 0, len(images))
		for _, img := range images {
			if img.Width > 0 && img.Height > 0 {
				descs = append(descs, fmt.Sprintf("%s %dx%d", img.MIMEType, img.Width, img.Height))
			} else {
				descs = append(descs, img.MIMEType)
			}
		}
		return fmt.Sprintf("[Attached %d image(s): %s]", len(images), strings.Join(descs, ", ")), images, warnings
	}
	if sawMediaBlock && len(warnings) > 0 {
		return fmt.Sprintf("[Image attachment skipped: %s]", strings.Join(warnings, "; ")), nil, warnings
	}
	if len(otherBlocks) > 0 {
		data, _ := json.Marshal(otherBlocks)
		return string(data), nil, warnings
	}
	return "", nil, warnings
}

// decodeAndValidateMCPImage validates raw bytes from go-sdk/mcp ImageContent
// (encoding/json already base64-decodes []byte on unmarshal). If a server
// double-encoded ASCII base64, a single fallback decode is attempted before
// rejecting the payload.
func decodeAndValidateMCPImage(declaredMIME string, raw []byte) (provider.InlineData, string) {
	if mime, w, h, err := promptimg.SniffAndValidate(declaredMIME, raw); err == nil {
		return provider.InlineData{MIMEType: mime, Data: raw, Width: w, Height: h}, ""
	}
	trimmed := strings.TrimSpace(string(raw))
	if len(trimmed) > 0 && len(trimmed) <= promptimg.DefaultMaxBytes*2 {
		if decoded, err := base64.StdEncoding.DecodeString(trimmed); err == nil && len(decoded) > 0 {
			if mime, w, h, vErr := promptimg.SniffAndValidate(declaredMIME, decoded); vErr == nil {
				return provider.InlineData{MIMEType: mime, Data: decoded, Width: w, Height: h}, ""
			}
		}
	}
	_, _, _, err := promptimg.SniffAndValidate(declaredMIME, raw)
	return provider.InlineData{}, fmt.Sprintf("MCP image rejected: %v", err)
}
