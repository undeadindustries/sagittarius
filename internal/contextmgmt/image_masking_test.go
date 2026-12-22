package contextmgmt

import (
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/provider"
)

func TestEstimateImageTokens(t *testing.T) {
	t.Parallel()
	small := provider.InlineData{MIMEType: "image/png", Data: []byte("abc"), Width: 512, Height: 512}
	if got := EstimateImageTokens(small); got != 258 {
		t.Fatalf("512x512 tokens = %d, want 258", got)
	}
	hd := provider.InlineData{MIMEType: "image/png", Data: []byte("abc"), Width: 1280, Height: 720}
	if got := EstimateImageTokens(hd); got != 516 {
		t.Fatalf("1280x720 tokens = %d, want 516", got)
	}
	unknown := provider.InlineData{MIMEType: "image/png", Data: []byte("abc")}
	if got := EstimateImageTokens(unknown); got != imageDefaultTokens {
		t.Fatalf("unknown dims tokens = %d, want %d", got, imageDefaultTokens)
	}
	partTokens := EstimateTokens([]provider.Part{{
		FunctionResponse: &provider.FunctionResponse{
			Name:     "read_file",
			Response: map[string]any{"file_path": "shot.png"},
			Images:   []provider.InlineData{hd},
		},
	}})
	if partTokens < 516 {
		t.Fatalf("expected FunctionResponse with 1280x720 image >= 516 tokens, got %d", partTokens)
	}
}

func TestMaskerEvictsAgedToolImagesWhileKeepingRecentTurns(t *testing.T) {
	t.Parallel()
	makeImgTurn := func(id string) Message {
		return Message{
			Role: RoleUser,
			Parts: []Part{{
				FunctionResponse: &FunctionResponse{
					CallID:   id,
					Name:     "mcp_blender_snap",
					Response: map[string]any{"result": "ok"},
					Images: []provider.InlineData{{
						MIMEType: "image/png",
						Data:     []byte{0x89, 'P', 'N', 'G', 1, 2, 3, 4},
						Width:    1280,
						Height:   720,
					}},
				},
			}},
		}
	}

	history := []Message{
		makeImgTurn("c1"),
		makeImgTurn("c2"),
		makeImgTurn("c3"),
		makeImgTurn("c4"),
		makeImgTurn("c5"),
	}

	m := &Masker{}
	res, err := m.Mask(history, ToolOutputMaskingConfig{
		ProtectionThresholdTokens:  50_000,
		MinPrunableThresholdTokens: 30_000,
		ProtectLatestTurn:          true,
		MaxUnmaskedImageTurns:      3,
	})
	if err != nil {
		t.Fatalf("Mask: %v", err)
	}
	if res.MaskedCount != 2 {
		t.Fatalf("MaskedCount = %d, want 2", res.MaskedCount)
	}
	if res.TokensSaved <= 0 {
		t.Fatalf("expected TokensSaved > 0, got %d", res.TokensSaved)
	}

	// Oldest 2 turns must be evicted; newest 3 must remain intact.
	for _, idx := range []int{0, 1} {
		fr := res.NewHistory[idx].Parts[0].FunctionResponse
		if len(fr.Images) != 0 {
			t.Fatalf("turn %d should have images evicted, got %d", idx, len(fr.Images))
		}
		note, _ := fr.Response["images_masked"].(string)
		if !strings.Contains(note, "[image masked after") || !strings.Contains(note, "image/png 1280x720") {
			t.Fatalf("turn %d missing eviction stub: %q", idx, note)
		}
		// Input history must not be mutated.
		if len(history[idx].Parts[0].FunctionResponse.Images) != 1 {
			t.Fatalf("input history[%d] was mutated in place", idx)
		}
	}
	for _, idx := range []int{2, 3, 4} {
		if len(res.NewHistory[idx].Parts[0].FunctionResponse.Images) != 1 {
			t.Fatalf("recent turn %d should keep image intact", idx)
		}
	}
}

func TestSummarizerAndCapOversizedMessagesEvictToolImages(t *testing.T) {
	t.Parallel()
	imgMsg := Message{
		Role: RoleUser,
		Parts: []Part{{
			FunctionResponse: &FunctionResponse{
				CallID:   "c1",
				Name:     "read_file",
				Response: map[string]any{"file_path": "shot.png"},
				Images: []provider.InlineData{{
					MIMEType: "image/png",
					Data:     []byte{0x89, 'P', 'N', 'G', 1, 2, 3, 4},
					Width:    1920,
					Height:   1080,
				}},
			},
		}},
	}

	// 1. CapMessagesForSummarizer must strip FunctionResponse.Images even on short JSON.
	forSum := CapMessagesForSummarizer([]Message{imgMsg}, SummarizerMessageMaxChars)
	frSum := forSum[0].Parts[0].FunctionResponse
	if len(frSum.Images) != 0 {
		t.Fatalf("expected summarizer capper to strip images, got %d", len(frSum.Images))
	}
	if omitted, _ := frSum.Response["images_omitted"].(string); !strings.Contains(omitted, "omitted for summarizer") {
		t.Fatalf("missing summarizer omission marker: %+v", frSum.Response)
	}

	// 2. CapOversizedMessages must evict FunctionResponse.Images when over targetTokens
	// even though the JSON response text is < 4000 chars.
	capRes, err := CapOversizedMessages([]Message{imgMsg}, 100, EstimateTokens, t.TempDir(), "sess1")
	if err != nil {
		t.Fatalf("CapOversizedMessages: %v", err)
	}
	if capRes.CappedCount != 1 {
		t.Fatalf("CappedCount = %d, want 1", capRes.CappedCount)
	}
	if len(capRes.NewHistory[0].Parts[0].FunctionResponse.Images) != 0 {
		t.Fatal("expected CapOversizedMessages to evict FunctionResponse.Images")
	}
}
