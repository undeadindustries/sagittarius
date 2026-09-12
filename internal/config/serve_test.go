package config

import "testing"

func TestServeEnabledDefaultsOff(t *testing.T) {
	t.Parallel()
	if ServeEnabled(nil, nil) {
		t.Fatal("serve.enabled default must be false")
	}
	on := true
	off := false
	if !ServeEnabled(&Settings{Sagittarius: &SagittariusSettings{Serve: &SagittariusServeConfig{Enabled: &on}}}, nil) {
		t.Fatal("global true should enable")
	}
	if ServeEnabled(
		&Settings{Sagittarius: &SagittariusSettings{Serve: &SagittariusServeConfig{Enabled: &on}}},
		&Settings{Sagittarius: &SagittariusSettings{Serve: &SagittariusServeConfig{Enabled: &off}}},
	) {
		t.Fatal("project false should win")
	}
}

func TestMaxImageBytesDefaultAndOverride(t *testing.T) {
	t.Parallel()
	if got := MaxImageBytes(nil, nil); got != defaultMaxImageBytes {
		t.Fatalf("default = %d, want %d", got, defaultMaxImageBytes)
	}
	n := 1024
	got := MaxImageBytes(&Settings{Sagittarius: &SagittariusSettings{Prompt: &SagittariusPromptConfig{MaxImageBytes: &n}}}, nil)
	if got != 1024 {
		t.Fatalf("override = %d", got)
	}
}

func TestServeAndPromptRoundTrip(t *testing.T) {
	on := true
	n := 2048
	raw, err := marshalSagittarius(&SagittariusSettings{
		Serve:  &SagittariusServeConfig{Enabled: &on},
		Prompt: &SagittariusPromptConfig{MaxImageBytes: &n},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := unmarshalSagittarius(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got.Serve == nil || got.Serve.Enabled == nil || !*got.Serve.Enabled {
		t.Fatalf("serve.enabled lost: %+v", got.Serve)
	}
	if got.Prompt == nil || got.Prompt.MaxImageBytes == nil || *got.Prompt.MaxImageBytes != 2048 {
		t.Fatalf("prompt.maxImageBytes lost: %+v", got.Prompt)
	}
	if _, leaked := got.Extra["serve"]; leaked {
		t.Fatal("serve leaked into Extra")
	}
	if _, leaked := got.Extra["prompt"]; leaked {
		t.Fatal("prompt leaked into Extra")
	}
}
