package canvasmedia

import "testing"

func TestOutputPortOf(t *testing.T) {
	cases := map[string]string{
		"image/png":     "image",
		"image/jpeg":    "image",
		"video/mp4":     "video",
		"audio/mpeg":    "audio",
		"audio/wav":     "audio",
		"text/plain":    "text",
		"text/x-lyrics": "text",
	}
	for mime, want := range cases {
		if got := OutputPortOf(mime); got != want {
			t.Fatalf("OutputPortOf(%q) = %q，期望 %q", mime, got, want)
		}
	}
}
