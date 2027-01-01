package tools

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/promptimg"
	"github.com/undeadindustries/sagittarius/internal/provider"
)

const (
	readFileStreamThreshold = 256 * 1024
	readFileChunkBytes      = 64 * 1024
	maxReadLineBytes        = 128 * 1024
	maxUnwindowedReadBytes  = 2 * 1024 * 1024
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
			"of the file using the 'start_line' and 'end_line' parameters. " +
			"Also reads .png, .jpg/.jpeg, .webp, and .gif image files as visual attachments (start_line/end_line apply to text files only).",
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
	res, err := t.ExecuteMultimodal(ctx, args)
	if err != nil {
		return nil, err
	}
	return res.Data, nil
}

func (t *readFileTool) ExecuteMultimodal(ctx context.Context, args map[string]any) (ToolResult, error) {
	if err := ctx.Err(); err != nil {
		return ToolResult{}, err
	}
	path, err := stringArg(args, ParamFilePath)
	if err != nil {
		return ToolResult{}, err
	}
	abs, host, _, _, _, err := t.ws.ResolveFileIO(path, false)
	if err != nil {
		spillAbs, ok := resolveSpillReadPathWithHost(t.ws.Host(), path, t.spillDir)
		if !ok {
			return ToolResult{}, err
		}
		abs = spillAbs
		host = t.ws.Host()
	}
	start, hasStart, err := intArg(args, ReadFileParamStartLine)
	if err != nil {
		return ToolResult{}, err
	}
	end, hasEnd, err := intArg(args, ReadFileParamEndLine)
	if err != nil {
		return ToolResult{}, err
	}
	if hasStart && start < 1 {
		return ToolResult{}, fmt.Errorf("start_line must be >= 1")
	}
	if hasEnd && end < 1 {
		return ToolResult{}, fmt.Errorf("end_line must be >= 1")
	}
	if hasStart && hasEnd && start > end {
		return ToolResult{}, fmt.Errorf("start_line cannot be greater than end_line")
	}

	if promptimg.IsImageExtension(abs) {
		if hasStart || hasEnd {
			return ToolResult{}, fmt.Errorf("start_line and end_line are not supported for image files; call read_file with file_path only")
		}
		return t.readImageFileWithHost(host, path, abs)
	}

	if rr, ok := host.(RangeReader); ok {
		info, statErr := host.Stat(abs)
		if hasStart || hasEnd || (statErr == nil && info.Size() > readFileStreamThreshold) {
			content, err := readFileStreaming(ctx, rr, abs, start, hasStart, end, hasEnd)
			if err != nil {
				return ToolResult{}, fmt.Errorf("read file: %w", err)
			}
			return ToolResult{Data: map[string]any{
				"file_path": path,
				"content":   content,
			}}, nil
		}
	}

	data, err := host.ReadFile(abs)
	if err != nil {
		return ToolResult{}, fmt.Errorf("read file: %w", err)
	}
	if !hasStart && !hasEnd && promptimg.SniffMIME(data) != "" {
		return buildImageToolResult(path, data)
	}
	var content string
	if hasStart || hasEnd {
		sliced, err := sliceLines(data, start, hasStart, end, hasEnd)
		if err != nil {
			return ToolResult{}, err
		}
		content = string(sliced)
	} else {
		content = string(data)
	}
	return ToolResult{Data: map[string]any{
		"file_path": path,
		"content":   content,
	}}, nil
}

func (t *readFileTool) readImageFileWithHost(host Host, displayPath, abs string) (ToolResult, error) {
	if host == nil {
		host = t.ws.Host()
	}
	if info, statErr := host.Stat(abs); statErr == nil && info.Size() > promptimg.DefaultMaxBytes {
		return ToolResult{}, fmt.Errorf("read image %s: file is %d bytes (max %d)", displayPath, info.Size(), promptimg.DefaultMaxBytes)
	}
	data, err := host.ReadFile(abs)
	if err != nil {
		return ToolResult{}, fmt.Errorf("read file: %w", err)
	}
	return buildImageToolResult(displayPath, data)
}

func buildImageToolResult(displayPath string, data []byte) (ToolResult, error) {
	mime, w, h, err := promptimg.SniffAndValidate("", data)
	if err != nil {
		return ToolResult{}, fmt.Errorf("read image %s: %w", displayPath, err)
	}
	meta := map[string]any{
		"file_path": displayPath,
		"mime_type": mime,
		"bytes":     len(data),
	}
	if w > 0 && h > 0 {
		meta["width"] = w
		meta["height"] = h
	}
	return ToolResult{
		Data: meta,
		Images: []provider.InlineData{{
			MIMEType: mime,
			Data:     data,
			Width:    w,
			Height:   h,
		}},
	}, nil
}

// readFileStreaming extracts the requested 1-based [start, end] line window
// using bounded ReadFileRange chunks so huge files never load fully into RAM
// and single multi-megabyte lines cannot OOM the process.
func readFileStreaming(
	ctx context.Context,
	rr RangeReader,
	abs string,
	start int, hasStart bool,
	end int, hasEnd bool,
) (string, error) {
	from := 1
	if hasStart {
		from = start
	}
	var (
		out         strings.Builder
		offset      int64
		lineNum     = 1
		lineLen     int
		lineClipped bool
		truncated   bool
		stopped     bool
	)

	writeByteToLine := func(b byte) {
		if lineNum < from {
			return
		}
		if !hasStart && !hasEnd && out.Len() >= maxUnwindowedReadBytes {
			truncated = true
			stopped = true
			return
		}
		if lineClipped {
			return
		}
		if lineLen >= maxReadLineBytes {
			out.WriteString("... [line truncated]")
			lineClipped = true
			return
		}
		out.WriteByte(b)
		lineLen++
	}

	for !stopped {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		chunk, err := rr.ReadFileRange(abs, offset, readFileChunkBytes)
		if err != nil {
			return "", err
		}
		if len(chunk) == 0 {
			break
		}
		offset += int64(len(chunk))
		for _, b := range chunk {
			if b == '\n' {
				if lineNum >= from {
					if hasEnd && lineNum == end {
						stopped = true
						break
					}
					if !hasStart && !hasEnd && out.Len() >= maxUnwindowedReadBytes {
						truncated = true
						stopped = true
						break
					}
					out.WriteByte('\n')
				}
				lineNum++
				lineLen = 0
				lineClipped = false
				continue
			}
			writeByteToLine(b)
			if stopped {
				break
			}
		}
		if len(chunk) < readFileChunkBytes {
			break
		}
	}
	if truncated {
		out.WriteString("\n[... file truncated at 2 MiB; pass start_line and end_line to read further ...]")
	}
	return out.String(), nil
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
