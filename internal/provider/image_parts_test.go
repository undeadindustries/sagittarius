package provider

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestMessagesToOpenAIMessagesImageKeepsTextOnlyString(t *testing.T) {
	msgs := MessagesToOpenAIMessages([]Message{{
		Role:  RoleUser,
		Parts: []Part{{Text: "hello"}},
	}}, "gpt")
	if len(msgs) != 1 || msgs[0].Content == nil || len(msgs[0].Parts) != 0 {
		t.Fatalf("text-only should stay a string content: %+v", msgs)
	}
	raw, err := json.Marshal(msgs[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"content":"hello"`) {
		t.Fatalf("wire body = %s", raw)
	}
}

func TestMessagesToOpenAIMessagesImageUsesArray(t *testing.T) {
	msgs := MessagesToOpenAIMessages([]Message{{
		Role: RoleUser,
		Parts: []Part{
			{Text: "see"},
			{InlineData: &InlineData{MIMEType: "image/png", Data: []byte{0x89, 'P', 'N', 'G'}}},
		},
	}}, "gpt")
	if len(msgs) != 1 || len(msgs[0].Parts) < 2 {
		t.Fatalf("want array parts, got %+v", msgs)
	}
	raw, err := json.Marshal(msgs[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"type":"image_url"`) {
		t.Fatalf("wire body = %s", raw)
	}
}
