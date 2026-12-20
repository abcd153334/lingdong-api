package canvasapi

import "testing"

func TestFfmpegPriority(t *testing.T) {
	for _, method := range []string{"prepare", "ffprobe", "availableFilters", "getAvailableCodecs"} {
		if got := ffmpegPriority(method); got != 10 {
			t.Fatalf("%s 应为探测优先级 10，实际 %d", method, got)
		}
	}
	for _, method := range []string{"run", "screenshots", "concat", ""} {
		if got := ffmpegPriority(method); got != 0 {
			t.Fatalf("%s 应为导出优先级 0，实际 %d", method, got)
		}
	}
}
