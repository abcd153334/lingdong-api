package upload

import (
	"bytes"
	"image"
	_ "image/jpeg"
	"image/png"
	"math/rand"
	"testing"
)

func TestRenderPreviewVariantShrinksAndDoesNotUpscale(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 800, 400))
	rng := rand.New(rand.NewSource(1))
	rng.Read(src.Pix)
	for i := 3; i < len(src.Pix); i += 4 {
		src.Pix[i] = 255
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, src); err != nil {
		t.Fatal(err)
	}
	out, mime, passthrough, err := RenderPreviewVariant(buf.Bytes(), "image/png", "card")
	if err != nil || passthrough || len(out) == 0 || mime != "image/jpeg" {
		t.Fatalf("want jpeg variant, got passthrough=%v mime=%q len=%d err=%v", passthrough, mime, len(out), err)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(out))
	if err == nil && cfg.Width > 640 {
		t.Fatalf("card variant too wide: %d", cfg.Width)
	}
	_, _, pass, err := RenderPreviewVariant(buf.Bytes(), "image/png", "cover")
	if err != nil || !pass {
		t.Fatalf("small source must passthrough, got passthrough=%v err=%v", pass, err)
	}
	if _, _, valid := ParsePreviewVariant("huge"); valid {
		t.Fatal("unknown variant must be rejected")
	}
	if _, present, _ := ParsePreviewVariant(""); present {
		t.Fatal("empty variant must not be present")
	}
}
