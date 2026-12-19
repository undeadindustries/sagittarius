package tools

import (
	"bytes"
	"context"
	"fmt"

	"github.com/undeadindustries/sagittarius/internal/provider"
)

type readFileTool struct {
	ws       *Workspace
	spillDir string
}

func newReadFileTool(ws *Workspace, spillDir string) Tool {
	return &readFileTool{ws: ws, spillDir: spillDir}
}

func (t *readFileTool) Name() string { return ReadFileToolName }

func (t *readFileTool) RequiresConfirmation() bool { return false }

func (t *readFileTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{
		Name: ReadFileToolName,
		Description: "Reads and returns the content of a specified file. If the file is large, the content will be truncated. " +
			"The tool's response will clearly indicate if truncation has occurred and will provide details on how to read more " +
			"of the file using the 'start_line' and 'end_line' parameters.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				ParamFilePath: map[string]any{
					"type":        "string",
					"description": "The path to the file to read.",
				},
				ReadFileParamStartLine: map[string]any{
					"type":        "integer",
					"description": "Optional: The 1-based line number to start reading from.",
					"minimum":     1,
				},
				ReadFileParamEndLine: map[string]any{
					"type":        "integer",
					"description": "Optional: The 1-based line number to end reading at (inclusive).",
					"minimum":     1,
				},
			},
			"required": []string{ParamFilePath},
		},
	}
}

func (t *readFileTool) Execute(ctx context.Context, args map[string]any) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path, err := stringArg(args, ParamFilePath)
	if err != nil {
		return nil, err
	}
	abs, err := t.ws.ResolvePath(path)
	if err != nil {
		spillAbs, ok := resolveSpillReadPathWithHost(t.ws.Host(), path, t.spillDir)
		if !ok {
			return nil, err
		}
		abs = spillAbs
	}
	data, err := t.ws.Host().ReadFile(abs)
	if err != nil {
		return nil, fmt.Errorf("read file: %w", err)
	}
	start, hasStart, err := intArg(args, ReadFileParamStartLine)
	if err != nil {
		return nil, err
	}
	end, hasEnd, err := intArg(args, ReadFileParamEndLine)
	if err != nil {
		return nil, err
	}
	var content string
	if hasStart || hasEnd {
		sliced, err := sliceLines(data, start, hasStart, end, hasEnd)
		if err != nil {
			return nil, err
		}
		content = string(sliced)
	} else {
		content = string(data)
	}
	return map[string]any{
		"file_path": path,
		"content":   content,
	}, nil
}

// sliceLines extracts the 1-based inclusive [start, end] line window directly
// from data using bytes.IndexByte so callers do not allocate a full-file string
// or []string of every line. Semantics match strings.Split(string(data), "\n")
// followed by strings.Join(lines[from-1:to], "\n").
func sliceLines(data []byte, start int, hasStart bool, end int, hasEnd bool) ([]byte, error) {
	if hasStart && start < 1 {
		return nil, fmt.Errorf("start_line must be >= 1")
	}
	if hasEnd && end < 1 {
		return nil, fmt.Errorf("end_line must be >= 1")
	}
	from := 1
	if hasStart {
		from = start
	}

	// Skip (from - 1) newlines to find the byte offset where line `from` starts.
	startByte := 0
	for line := 1; line < from; line++ {
		idx := bytes.IndexByte(data[startByte:], '\n')
		if idx < 0 {
			// Fewer than `from` lines in data; mirrors `from > len(lines)` -> "".
			return nil, nil
		}
		startByte += idx + 1
	}

	if !hasEnd {
		return data[startByte:], nil
	}
	if from > end {
		return nil, fmt.Errorf("start_line cannot be greater than end_line")
	}

	// Scan forward to the end of line `end` (stopping before the `end`-th '\n').
	endByte := startByte
	for line := from; line <= end; line++ {
		idx := bytes.IndexByte(data[endByte:], '\n')
		if idx < 0 {
			endByte = len(data)
			break
		}
		if line == end {
			endByte += idx
			break
		}
		endByte += idx + 1
	}
	return data[startByte:endByte], nil
}
