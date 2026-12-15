package agent

import (
	"context"
	"fmt"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/tools"
)

// saveMemoryTool is the model-callable counterpart to /memory add: a thin,
// append-only, confirmation-gated wrapper over AddMemory. It deliberately
// cannot list or remove entries — the user owns deletion, and the model
// already sees every memory file's content in its system prompt.
type saveMemoryTool struct {
	runner *Runner
}

func newSaveMemoryTool(r *Runner) tools.Tool {
	return &saveMemoryTool{runner: r}
}

func (t *saveMemoryTool) Name() string { return tools.SaveMemoryToolName }

func (t *saveMemoryTool) projectDirName() string {
	if t.runner != nil {
		return t.runner.ProjectDirName()
	}
	return config.SagittariusDir
}

func (t *saveMemoryTool) Description() string {
	globalDisplay := "~/" + config.SagittariusDir
	if gDir, err := config.ResolveSagittariusDir(); err == nil && gDir != "" {
		globalDisplay = config.FormatGlobalDirDisplay(gDir)
	}
	projDir := t.projectDirName()
	return fmt.Sprintf("Save a durable fact, preference, or instruction for future sessions. "+
		"Appends one dated line to MEMORY.md (global %s/MEMORY.md by default, "+
		"or the current project's %s/MEMORY.md). "+
		"Use sparingly, for things worth remembering across the whole conversation history, not one-off task details.",
		globalDisplay, projDir)
}

func (t *saveMemoryTool) Declaration() provider.ToolDeclaration {
	globalDisplay := "~/" + config.SagittariusDir
	if gDir, err := config.ResolveSagittariusDir(); err == nil && gDir != "" {
		globalDisplay = config.FormatGlobalDirDisplay(gDir)
	}
	projDir := t.projectDirName()
	return provider.ToolDeclaration{
		Name:        t.Name(),
		Description: t.Description(),
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				tools.SaveMemoryParamText: map[string]any{
					"type":        "string",
					"description": "The fact to remember, as a single self-contained sentence.",
				},
				tools.SaveMemoryParamScope: map[string]any{
					"type":        "string",
					"enum":        []string{"global", "project"},
					"description": fmt.Sprintf("Where to save it: \"global\" (default, %s/MEMORY.md) or \"project\" (this repository's %s/MEMORY.md).", globalDisplay, projDir),
				},
			},
			"required": []string{tools.SaveMemoryParamText},
		},
	}
}

func (t *saveMemoryTool) RequiresConfirmation() bool { return true }

func (t *saveMemoryTool) Execute(ctx context.Context, args map[string]any) (map[string]any, error) {
	text, err := stringArg(args, tools.SaveMemoryParamText)
	if err != nil {
		return nil, err
	}
	scope := parseMemoryScopeArg(args)

	maxRunes := memoryMaxRunes(t.runner)
	result, err := AddMemoryWithHostAndDir(scope, t.runner.workDir, t.projectDirName(), text, maxRunes, t.runner.hostOrLocal())
	if err != nil {
		return nil, fmt.Errorf("save memory: %w", err)
	}
	path := result.Path
	if t.runner != nil {
		t.runner.MarkSystemInstructionDirty()
	}

	out := map[string]any{
		"status": "saved",
		"path":   path,
		"scope":  scope.String(),
		"text":   text,
	}
	if result.Warning != "" {
		out["warning"] = result.Warning
	}
	return out, nil
}

func memoryMaxRunes(r *Runner) int {
	if r == nil {
		return config.DefaultMemoryMaxRunes
	}
	settings := r.settingsSnapshot()
	if settings == nil {
		return config.DefaultMemoryMaxRunes
	}
	return config.ResolveMemoryMaxRunes(settings.Sagittarius)
}

// parseMemoryScopeArg reads the optional "scope" argument, defaulting to
// global (matching gemini-cli's save_memory target) for any missing or
// unrecognized value.
func parseMemoryScopeArg(args map[string]any) config.SettingScope {
	if s, _ := stringArg(args, tools.SaveMemoryParamScope); s == "project" {
		return config.ScopeProject
	}
	return config.ScopeGlobal
}
