package provider

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAllFourWireMappersHandleInlineImageData(t *testing.T) {
	t.Parallel()

	pngBytes := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}
	userMsg := Message{
		Role: RoleUser,
		Parts: []Part{
			{Text: "inspect this screenshot"},
			{InlineData: &InlineData{MIMEType: "image/png", Data: pngBytes}},
		},
	}

	t.Run("gemini native", func(t *testing.T) {
		contents := MessagesToGenaiContents([]Message{userMsg})
		if len(contents) != 1 || len(contents[0].Parts) != 2 {
			t.Fatalf("genai contents = %+v, want 1 message with 2 parts", contents)
		}
		if contents[0].Parts[1].InlineData == nil || contents[0].Parts[1].InlineData.MIMEType != "image/png" {
			t.Fatalf("genai inline data = %+v", contents[0].Parts[1].InlineData)
		}
	})

	t.Run("openai-chat keeps text-only as string and image as array while preserving reasoning_content", func(t *testing.T) {
		textOnly := MessagesToOpenAIMessages([]Message{{Role: RoleUser, Parts: []Part{{Text: "hello"}}}}, "gpt-4o")
		rawText, err := json.Marshal(textOnly[0])
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(rawText), `"content":"hello"`) {
			t.Fatalf("text-only wire = %s, want string content", rawText)
		}

		withImg := MessagesToOpenAIMessages([]Message{userMsg}, "gpt-4o")
		rawImg, err := json.Marshal(withImg[0])
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(rawImg), `"type":"image_url"`) || !strings.Contains(string(rawImg), "data:image/png;base64,") {
			t.Fatalf("openai-chat image wire = %s", rawImg)
		}

		reason := "step-by-step"
		txt := "answer"
		assistant := OpenAIMessage{Role: OpenAIRoleAssistant, Content: &txt, ReasoningContent: &reason}
		rawAsst, err := json.Marshal(assistant)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(rawAsst), `"reasoning_content":"step-by-step"`) {
			t.Fatalf("MarshalJSON dropped reasoning_content: %s", rawAsst)
		}
	})

	t.Run("openai-responses", func(t *testing.T) {
		plan := BuildResponsesRequestPlan(&GenerateRequest{Messages: []Message{userMsg}}, false)
		raw, err := json.Marshal(plan.Input)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"type":"input_image"`) || !strings.Contains(string(raw), "data:image/png;base64,") {
			t.Fatalf("openai-responses image wire = %s", raw)
		}
	})

	t.Run("anthropic native", func(t *testing.T) {
		plan := BuildAnthropicRequestPlan(&GenerateRequest{
			Model:    "claude-opus-5-5",
			Messages: []Message{userMsg},
		}, AnthropicPlanOptions{})
		raw, err := json.Marshal(plan.Body)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"type":"image"`) || !strings.Contains(string(raw), `"media_type":"image/png"`) {
			t.Fatalf("anthropic image wire = %s", raw)
		}
	})
}

func TestAllFourWireMappersHandleInlinePDFData(t *testing.T) {
	t.Parallel()

	pdfBytes := []byte("%PDF-1.7\n1 0 obj\n<<>>\nendobj\n")
	userMsg := Message{
		Role: RoleUser,
		Parts: []Part{
			{Text: "summarize this pdf"},
			{InlineData: &InlineData{MIMEType: "application/pdf", Data: pdfBytes}},
		},
	}

	t.Run("gemini native", func(t *testing.T) {
		contents := MessagesToGenaiContents([]Message{userMsg})
		if len(contents) != 1 || len(contents[0].Parts) != 2 {
			t.Fatalf("genai contents = %+v, want 1 message with 2 parts", contents)
		}
		if contents[0].Parts[1].InlineData == nil || contents[0].Parts[1].InlineData.MIMEType != "application/pdf" {
			t.Fatalf("genai pdf inline data = %+v", contents[0].Parts[1].InlineData)
		}
	})

	t.Run("openai-chat emits file part", func(t *testing.T) {
		msgs := MessagesToOpenAIMessages([]Message{userMsg}, "gpt-4o")
		raw, err := json.Marshal(msgs[0])
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"type":"file"`) || !strings.Contains(string(raw), "data:application/pdf;base64,") {
			t.Fatalf("openai-chat pdf wire = %s", raw)
		}
	})

	t.Run("openai-responses emits input_file part", func(t *testing.T) {
		plan := BuildResponsesRequestPlan(&GenerateRequest{Messages: []Message{userMsg}}, false)
		raw, err := json.Marshal(plan.Input)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"type":"input_file"`) || !strings.Contains(string(raw), "data:application/pdf;base64,") {
			t.Fatalf("openai-responses pdf wire = %s", raw)
		}
	})

	t.Run("anthropic native emits document block", func(t *testing.T) {
		plan := BuildAnthropicRequestPlan(&GenerateRequest{
			Model:    "claude-opus-5-5",
			Messages: []Message{userMsg},
		}, AnthropicPlanOptions{})
		raw, err := json.Marshal(plan.Body)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"type":"document"`) || !strings.Contains(string(raw), `"media_type":"application/pdf"`) {
			t.Fatalf("anthropic pdf wire = %s", raw)
		}
	})
}
