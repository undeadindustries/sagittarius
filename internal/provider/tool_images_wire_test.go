package provider

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
)

func makeTinyTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 255, G: 0, B: 0, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func TestCloneMessagesDeepCopiesFunctionResponseImages(t *testing.T) {
	t.Parallel()
	raw := makeTinyTestPNG(t, 4, 3)
	orig := []Message{{
		Role: RoleUser,
		Parts: []Part{{
			FunctionResponse: &FunctionResponse{
				Name:     "read_file",
				CallID:   "call_1",
				Response: map[string]any{"file_path": "shot.png"},
				Images:   []InlineData{{MIMEType: "image/png", Data: raw, Width: 4, Height: 3}},
			},
		}},
	}}

	cloned := CloneMessages(orig)
	cloned[0].Parts[0].FunctionResponse.Images[0].Data[0] ^= 0xFF
	if orig[0].Parts[0].FunctionResponse.Images[0].Data[0] == cloned[0].Parts[0].FunctionResponse.Images[0].Data[0] {
		t.Fatal("CloneMessages aliased FunctionResponse.Images byte slice")
	}
}

func TestAnthropicWireToolResultWithImages(t *testing.T) {
	t.Parallel()
	raw := makeTinyTestPNG(t, 2, 2)
	b64 := base64.StdEncoding.EncodeToString(raw)

	t.Run("text-only keeps compact string content", func(t *testing.T) {
		t.Parallel()
		msgs := []Message{
			{Role: RoleModel, Parts: []Part{{FunctionCall: &ToolCall{ID: "toolu_1", Name: "read_file", Args: map[string]any{"file_path": "a.go"}}}}},
			{Role: RoleUser, Parts: []Part{{FunctionResponse: &FunctionResponse{CallID: "toolu_1", Name: "read_file", Response: map[string]any{"output": "ok"}}}}},
		}
		plan := BuildAnthropicRequestPlan(&GenerateRequest{Model: "claude-sonnet-4-5", Messages: msgs}, AnthropicPlanOptions{})
		body, err := json.Marshal(plan.Body)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		var parsed struct {
			Messages []struct {
				Role    string            `json:"role"`
				Content []json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			t.Fatalf("json.Unmarshal: %v", err)
		}
		var toolRes struct {
			Type    string          `json:"type"`
			Content json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(parsed.Messages[1].Content[0], &toolRes); err != nil {
			t.Fatalf("unmarshal tool_result: %v", err)
		}
		if len(toolRes.Content) == 0 || toolRes.Content[0] != '"' {
			t.Fatalf("expected string content for text-only tool_result, got: %s", string(toolRes.Content))
		}
	})

	t.Run("multimodal emits content array with text and image blocks", func(t *testing.T) {
		t.Parallel()
		msgs := []Message{
			{Role: RoleModel, Parts: []Part{{FunctionCall: &ToolCall{ID: "toolu_1", Name: "read_file", Args: map[string]any{"file_path": "shot.png"}}}}},
			{Role: RoleUser, Parts: []Part{{FunctionResponse: &FunctionResponse{
				CallID:   "toolu_1",
				Name:     "read_file",
				Response: map[string]any{"file_path": "shot.png"},
				Images:   []InlineData{{MIMEType: "image/png", Data: raw, Width: 2, Height: 2}},
			}}}},
		}
		plan := BuildAnthropicRequestPlan(&GenerateRequest{Model: "claude-sonnet-4-5", Messages: msgs}, AnthropicPlanOptions{})
		body, err := json.Marshal(plan.Body)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		var parsed struct {
			Messages []struct {
				Content []struct {
					Type    string `json:"type"`
					Content []struct {
						Type   string                `json:"type"`
						Text   string                `json:"text"`
						Source *anthropicImageSource `json:"source"`
					} `json:"content"`
				} `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			t.Fatalf("json.Unmarshal: %v", err)
		}
		blocks := parsed.Messages[1].Content[0].Content
		if len(blocks) != 2 {
			t.Fatalf("expected 2 blocks in tool_result content, got %d", len(blocks))
		}
		if blocks[0].Type != "text" || !strings.Contains(blocks[0].Text, "shot.png") {
			t.Fatalf("unexpected first block: %+v", blocks[0])
		}
		if blocks[1].Type != "image" || blocks[1].Source == nil || blocks[1].Source.MediaType != "image/png" || blocks[1].Source.Data != b64 {
			t.Fatalf("unexpected image block: %+v", blocks[1])
		}
	})
}

func TestGeminiWireToolResultWithImages(t *testing.T) {
	t.Parallel()
	raw := makeTinyTestPNG(t, 3, 2)
	msgs := []Message{{
		Role: RoleUser,
		Parts: []Part{{
			FunctionResponse: &FunctionResponse{
				CallID:   "call_1",
				Name:     "mcp_blender_render",
				Response: map[string]any{"status": "ok"},
				Images:   []InlineData{{MIMEType: "image/png", Data: raw}},
			},
		}},
	}}

	t.Run("gemini-3 nests inside FunctionResponse.Parts", func(t *testing.T) {
		t.Parallel()
		contents := MessagesToGenaiContentsForModel(msgs, "gemini-3.5-flash")
		if len(contents) != 1 || len(contents[0].Parts) != 1 {
			t.Fatalf("expected 1 content with 1 FunctionResponse part, got %d/%d", len(contents), len(contents[0].Parts))
		}
		fr := contents[0].Parts[0].FunctionResponse
		if fr == nil || len(fr.Parts) != 1 || fr.Parts[0].InlineData == nil {
			t.Fatalf("expected nested FunctionResponse.Parts inlineData, got %+v", fr)
		}
		if fr.Parts[0].InlineData.MIMEType != "image/png" || !bytes.Equal(fr.Parts[0].InlineData.Data, raw) {
			t.Fatalf("unexpected nested inlineData: %+v", fr.Parts[0].InlineData)
		}
	})

	t.Run("gemini-2.5 uses trailing sibling InlineData parts", func(t *testing.T) {
		t.Parallel()
		contents := MessagesToGenaiContentsForModel(msgs, "gemini-2.5-pro")
		if len(contents) != 1 || len(contents[0].Parts) != 3 {
			t.Fatalf("expected FunctionResponse + label + InlineData (3 parts), got %d", len(contents[0].Parts))
		}
		if contents[0].Parts[0].FunctionResponse == nil || len(contents[0].Parts[0].FunctionResponse.Parts) != 0 {
			t.Fatalf("gemini-2.5 should not populate FunctionResponse.Parts")
		}
		if contents[0].Parts[2].InlineData == nil || !bytes.Equal(contents[0].Parts[2].InlineData.Data, raw) {
			t.Fatalf("expected trailing InlineData part, got %+v", contents[0].Parts[2])
		}
	})
}

func TestOpenAIChatWireMultiToolBatchKeepsToolResultsContiguous(t *testing.T) {
	t.Parallel()
	raw := makeTinyTestPNG(t, 2, 2)
	msgs := []Message{
		{Role: RoleModel, Parts: []Part{
			{FunctionCall: &ToolCall{ID: "call_img", Name: "mcp_blender_snap", Args: map[string]any{}}},
			{FunctionCall: &ToolCall{ID: "call_txt", Name: "read_file", Args: map[string]any{"file_path": "main.go"}}},
		}},
		{Role: RoleUser, Parts: []Part{
			{FunctionResponse: &FunctionResponse{
				CallID:   "call_img",
				Name:     "mcp_blender_snap",
				Response: map[string]any{"result": "captured"},
				Images:   []InlineData{{MIMEType: "image/png", Data: raw}},
			}},
			{FunctionResponse: &FunctionResponse{
				CallID:   "call_txt",
				Name:     "read_file",
				Response: map[string]any{"content": "package main"},
			}},
		}},
	}

	wire := MessagesToOpenAIMessagesWithReasoning(msgs, "gpt-4o", false)
	// Must be: assistant(2 tool_calls), tool(call_img), tool(call_txt), user(image)
	if len(wire) != 4 {
		t.Fatalf("expected 4 OpenAI messages, got %d: %+v", len(wire), wire)
	}
	if wire[1].Role != OpenAIRoleTool || wire[1].ToolCallID != "call_img" {
		t.Fatalf("msg[1] want tool call_img, got %+v", wire[1])
	}
	if wire[2].Role != OpenAIRoleTool || wire[2].ToolCallID != "call_txt" {
		t.Fatalf("msg[2] want tool call_txt, got %+v", wire[2])
	}
	if wire[3].Role != OpenAIRoleUser || len(wire[3].Parts) != 2 || wire[3].Parts[1].Type != "image_url" {
		t.Fatalf("msg[3] want trailing user image message, got %+v", wire[3])
	}
}

func TestOpenAIResponsesWireMultimodalFunctionCallOutput(t *testing.T) {
	t.Parallel()
	raw := makeTinyTestPNG(t, 2, 2)
	msgs := []Message{
		{Role: RoleModel, Parts: []Part{{FunctionCall: &ToolCall{ID: "call_1", Name: "read_file", Args: map[string]any{"file_path": "shot.png"}}}}},
		{Role: RoleUser, Parts: []Part{{FunctionResponse: &FunctionResponse{
			CallID:   "call_1",
			Name:     "read_file",
			Response: map[string]any{"file_path": "shot.png"},
			Images:   []InlineData{{MIMEType: "image/png", Data: raw}},
		}}}},
	}

	plan := BuildResponsesRequestPlan(&GenerateRequest{Model: "gpt-5", Messages: msgs}, true)
	rawJSON, err := json.Marshal(plan.Input)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var items []struct {
		Type   string          `json:"type"`
		CallID string          `json:"call_id"`
		Output json.RawMessage `json:"output"`
	}
	if err := json.Unmarshal(rawJSON, &items); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if len(items) != 2 || items[1].Type != "function_call_output" {
		t.Fatalf("unexpected items: %+v", items)
	}
	var outParts []responsesInputContent
	if err := json.Unmarshal(items[1].Output, &outParts); err != nil {
		t.Fatalf("expected output array for multimodal function_call_output, got %s: %v", string(items[1].Output), err)
	}
	if len(outParts) != 2 || outParts[0].Type != "input_text" || outParts[1].Type != "input_image" {
		t.Fatalf("unexpected function_call_output content items: %+v", outParts)
	}
	if !strings.HasPrefix(outParts[1].ImageURL, "data:image/png;base64,") {
		t.Fatalf("unexpected image_url: %q", outParts[1].ImageURL)
	}
}

func TestGeminiEnterpriseWireDegradesToolImagesToTextNote(t *testing.T) {
	t.Parallel()
	raw := makeTinyTestPNG(t, 2, 2)
	text := formatEnterpriseToolResult(&FunctionResponse{
		CallID:   "c1",
		Name:     "read_file",
		Response: map[string]any{"file_path": "shot.png"},
		Images:   []InlineData{{MIMEType: "image/png", Data: raw}},
	})
	if !strings.Contains(text, "[image omitted: image/png, unsupported by wire]") {
		t.Fatalf("expected graceful degradation note, got: %s", text)
	}
}
