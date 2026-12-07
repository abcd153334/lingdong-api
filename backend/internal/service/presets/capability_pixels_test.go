package presets

import (
	"testing"

	"lingdong-api/internal/modelcap"
)

func TestEnsurePixelMatrixUsesCanonicalPresetTable(t *testing.T) {
	img := &modelcap.ImageRules{
		Tiers:   []modelcap.Option{{Value: "1K"}, {Value: "2K"}, {Value: "4K"}},
		Aspects: []modelcap.Option{{Value: "1:1"}, {Value: "16:9"}},
		Pixels:  map[string]map[string]string{},
	}
	ensurePixelMatrix(img, []string{"1:1", "16:9"})

	if got := img.Pixels["1K"]["16:9"]; got != "1280x720" {
		t.Fatalf("1K × 16:9 = %q, want 1280x720", got)
	}
	if got := img.Pixels["4K"]["1:1"]; got != "2880x2880" {
		t.Fatalf("4K × 1:1 = %q, want 2880x2880", got)
	}
}

func TestEnsurePixelMatrixKeepsExplicitPixels(t *testing.T) {
	img := &modelcap.ImageRules{
		Tiers:   []modelcap.Option{{Value: "1K"}},
		Aspects: []modelcap.Option{{Value: "16:9"}},
		Pixels:  map[string]map[string]string{"1K": {"16:9": "1600x900"}},
	}
	ensurePixelMatrix(img, []string{"16:9"})
	if got := img.Pixels["1K"]["16:9"]; got != "1600x900" {
		t.Fatalf("explicit pixel overwritten: %q", got)
	}
}

func TestNormalizeGPTImagePixelsUsesOfficialTable(t *testing.T) {
	img := &modelcap.ImageRules{
		Tiers:   []modelcap.Option{{Value: "1K"}, {Value: "4K"}},
		Aspects: []modelcap.Option{{Value: "1:1"}, {Value: "16:9"}},
		Pixels:  map[string]map[string]string{},
	}
	got := normalizeGPTImagePixels(img)
	if got["1K"]["16:9"] != "1280x720" || got["4K"]["1:1"] != "2880x2880" {
		t.Fatalf("normalizeGPTImagePixels = %#v", got)
	}
}
