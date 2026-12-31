package agent

import (
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/provider"
)

func TestFormatPresetInfoPreservesPinnedNoticeWhenDefaultTemperatureNil(t *testing.T) {
	t.Parallel()

	pinned := formatPresetInfo(provider.PresetApplyResult{
		Label:                "Programmer",
		DefaultTemperature:   nil,
		TemperaturePinned:    true,
		CompressionThreshold: 0.45,
	})
	if !strings.Contains(pinned, "left to the model (kept at your custom value)") {
		t.Fatalf("formatPresetInfo pinned nil-default = %q, want kept-at-custom-value notice", pinned)
	}

	unpinned := formatPresetInfo(provider.PresetApplyResult{
		Label:                "Programmer",
		DefaultTemperature:   nil,
		TemperaturePinned:    false,
		CompressionThreshold: 0.45,
	})
	if strings.Contains(unpinned, "kept at your custom value") {
		t.Fatalf("formatPresetInfo unpinned = %q, unexpected custom-value notice", unpinned)
	}
}
