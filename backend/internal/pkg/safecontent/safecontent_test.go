package safecontent

import "testing"

func TestContentType(t *testing.T) {
	cases := []struct {
		in     string
		want   string
		inline bool
	}{
		{"image/png", "image/png", true},
		{"video/mp4", "video/mp4", true},
		{"audio/mpeg", "audio/mpeg", true},
		{"text/plain; charset=utf-8", "text/plain; charset=utf-8", true},
		{"image/svg+xml", "application/octet-stream", false},
		{"text/html", "application/octet-stream", false},
		{"application/javascript", "application/octet-stream", false},
		{"application/pdf", "application/octet-stream", false},
		{"", "application/octet-stream", false},
		{"  IMAGE/PNG ; foo=bar", "image/png", true},
	}
	for _, tc := range cases {
		got, inline := ContentType(tc.in)
		if got != tc.want || inline != tc.inline {
			t.Fatalf("ContentType(%q) = (%q, %v)，期望 (%q, %v)", tc.in, got, inline, tc.want, tc.inline)
		}
	}
}
