package tools

import (
	"context"

	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

// Tool is a built-in callable function exposed to the model.
type Tool interface {
	Name() string
	Declaration() provider.ToolDeclaration
	Execute(ctx context.Context, args map[string]any) (map[string]any, error)
	RequiresConfirmation() bool
}

// ToolOutputSink accepts live incremental output from a long-running tool.
type ToolOutputSink func(text string)

// StreamingTool is an optional interface for tools that can emit live output
// before their final Execute result.
type StreamingTool interface {
	Tool
	ExecuteStream(ctx context.Context, args map[string]any, sink ToolOutputSink) (map[string]any, error)
}

// StartBadger is an optional interface for tools that want a short label in
// the tool card border (e.g. a subagent's resolved provider/model when routing
// pins send it somewhere other than the parent's live pair). The scheduler
// calls it once when emitting StreamToolStart; an empty string means no badge.
type StartBadger interface {
	Tool
	StartBadge() string
}

// InteractiveTool is an optional interface for tools that pose a structured
// question to the user and wait for a reply mid-execution (e.g. grill mode's
// ask_user). interactive reports whether a UI consumer is attached to answer
// emitted events; headless callers have nothing to answer them, so an
// InteractiveTool must degrade gracefully (e.g. auto-select a recommended
// default) rather than block forever when interactive is false.
type InteractiveTool interface {
	Tool
	ExecuteInteractive(ctx context.Context, args map[string]any, interactive bool, emit func(ui.StreamEvent)) (map[string]any, error)
}

// NestedToolRunner executes one nested call under the caller's gates and hooks.
type NestedToolRunner func(ctx context.Context, name string, args map[string]any) (map[string]any, error)

// BatchTool executes other tools. The scheduler supplies a runner so nested
// calls pass the same gates and lifecycle hooks as a direct invocation.
type BatchTool interface {
	Tool
	ExecuteBatch(ctx context.Context, args map[string]any, run NestedToolRunner) (map[string]any, error)
}

// ToolResult bundles structured JSON data with optional validated multimodal
// inline image payloads returned by a MultimodalTool.
type ToolResult struct {
	Data   map[string]any
	Images []provider.InlineData
}

// MultimodalTool is an optional interface for tools that can return inline
// images alongside structured JSON data (e.g., MCP screenshot tools and
// read_file on image files).
type MultimodalTool interface {
	Tool
	ExecuteMultimodal(ctx context.Context, args map[string]any) (ToolResult, error)
}
