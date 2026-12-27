package modality

import "strings"

// GuessFromName 按模型名推断平台模态。
//
// 上游 /v1/models 通常不返回模态，按名称推断是唯一可用线索；导入弹窗会把它作为
// 默认值，管理员可修改。顺序即优先级，改动时同步补测试。
func GuessFromName(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return Default
	}
	switch {
	case strings.Contains(n, "embed"):
		return "embedding"
	case strings.Contains(n, "rerank"), strings.Contains(n, "reranker"):
		return "rerank"
	case strings.Contains(n, "moderation"), strings.Contains(n, "guard"), strings.Contains(n, "safety"):
		return "moderation"
	case strings.Contains(n, "music"), strings.Contains(n, "song"), strings.Contains(n, "suno"),
		strings.Contains(n, "chirp"), strings.Contains(n, "lyrics"):
		return "music"
	case strings.Contains(n, "asr"), strings.Contains(n, "whisper"), strings.Contains(n, "transcribe"):
		return "asr"
	case strings.Contains(n, "tts"), strings.Contains(n, "speech"),
		strings.Contains(n, "audio"), strings.Contains(n, "voice"):
		return "audio"
	case strings.Contains(n, "video"), strings.Contains(n, "sora"), strings.Contains(n, "kling"),
		strings.Contains(n, "veo"), strings.Contains(n, "seedance"), strings.Contains(n, "wan2"),
		strings.Contains(n, "hailuo"), strings.Contains(n, "runway"), strings.Contains(n, "pika"):
		return "video"
	case strings.Contains(n, "image"), strings.Contains(n, "dall-e"), strings.Contains(n, "dalle"),
		strings.Contains(n, "flux"), strings.Contains(n, "seedream"), strings.Contains(n, "imagen"),
		strings.Contains(n, "midjourney"), strings.Contains(n, "sd3"), strings.Contains(n, "kolors"),
		strings.Contains(n, "stable-diffusion"),
		// nano-banana 与 gemini-*-image 是同一族的两套命名。
		strings.Contains(n, "nano"), strings.Contains(n, "banana"):
		return "image"
	default:
		return Default
	}
}
