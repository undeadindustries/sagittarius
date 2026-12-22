package tools

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/promptimg"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

func TestReadFileImageViaScheduler(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	img := image.NewRGBA(image.Rect(0, 0, 20, 10))
	img.Set(0, 0, color.RGBA{R: 12, G: 34, B: 56, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	shotPath := filepath.Join(dir, "shot.png")
	if err := os.WriteFile(shotPath, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	ws, err := NewWorkspace(dir, LocalHost{})
	if err != nil {
		t.Fatalf("NewWorkspace: %v", err)
	}
	reg := NewBuiltinRegistry(ws)
	sched := NewScheduler(reg, Policy{Mode: ApprovalYolo}, false, func() modes.Mode { return modes.ModeAsk }, ws)

	var gotEvents []ui.StreamEvent
	emit := func(ev ui.StreamEvent) { gotEvents = append(gotEvents, ev) }

	t.Run("reads png in ModeAsk and attaches InlineData + StreamEvent.Images", func(t *testing.T) {
		gotEvents = nil
		resps, err := sched.Execute(context.Background(), []provider.ToolCall{{
			ID:   "call_img",
			Name: ReadFileToolName,
			Args: map[string]any{"file_path": "shot.png"},
		}}, emit)
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if len(resps) != 1 {
			t.Fatalf("expected 1 response, got %d", len(resps))
		}
		if len(resps[0].Images) != 1 {
			t.Fatalf("expected 1 image attached to FunctionResponse, got %d (resp=%+v)", len(resps[0].Images), resps[0].Response)
		}
		if resps[0].Images[0].MIMEType != promptimg.MIMEPNG || resps[0].Images[0].Width != 20 || resps[0].Images[0].Height != 10 {
			t.Fatalf("unexpected FunctionResponse image: %+v", resps[0].Images[0])
		}
		foundUIImage := false
		for _, ev := range gotEvents {
			if ev.Type == ui.StreamToolResult && len(ev.Images) == 1 {
				foundUIImage = ev.Images[0].MIMEType == promptimg.MIMEPNG && ev.Images[0].Path == "shot.png"
			}
		}
		if !foundUIImage {
			t.Fatalf("expected StreamToolResult with ui.ToolImage preview, events=%+v", gotEvents)
		}
	})

	t.Run("rejects start_line on image file", func(t *testing.T) {
		resps, err := sched.Execute(context.Background(), []provider.ToolCall{{
			ID:   "call_lines",
			Name: ReadFileToolName,
			Args: map[string]any{"file_path": "shot.png", "start_line": 1},
		}}, emit)
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		errMsg, _ := resps[0].Response["error"].(string)
		if !strings.Contains(errMsg, "not supported for image files") {
			t.Fatalf("expected start_line rejection error, got: %+v", resps[0].Response)
		}
	})

	t.Run("run_script propagates read_file images through BatchTool", func(t *testing.T) {
		scriptReg := NewBuiltinRegistry(ws)
		scriptReg.Register(newScriptTool(scriptReg))
		scriptSched := NewScheduler(scriptReg, Policy{Mode: ApprovalYolo}, false, func() modes.Mode { return modes.ModeAsk }, ws)
		resps, err := scriptSched.Execute(context.Background(), []provider.ToolCall{{
			ID:   "call_script_img",
			Name: ScriptToolName,
			Args: map[string]any{"script": `[{"tool":"read_file","args":{"file_path":"shot.png"}}]`},
		}}, emit)
		if err != nil {
			t.Fatalf("Execute(run_script): %v", err)
		}
		if len(resps) != 1 || len(resps[0].Images) != 1 {
			t.Fatalf("expected run_script to forward 1 image, got %+v", resps)
		}
		if resps[0].Images[0].Width != 20 || resps[0].Images[0].Height != 10 {
			t.Fatalf("unexpected batch image dims: %+v", resps[0].Images[0])
		}
	})
}
