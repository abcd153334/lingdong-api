package canvasapi

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"

	"lingdong-api/internal/pkg/uploadcfg"
)

func fixedReader(data []byte, mime string) func(context.Context) ([]byte, string, error) {
	return func(context.Context) ([]byte, string, error) { return data, mime, nil }
}

func TestBuildChatContentKinds(t *testing.T) {
	png, err := base64.StdEncoding.DecodeString(
		"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jRZkAAAAASUVORK5CYII=",
	)
	if err != nil {
		t.Fatalf("png fixture: %v", err)
	}
	parts := []ChatInputPart{
		{Kind: "text", Text: "hello"},
		{Kind: "image", Read: fixedReader(png, "image/png")},
		{Kind: "audio", Read: fixedReader([]byte("RIFF....WAVE"), "audio/wav")},
		{Kind: "video", URL: "https://cdn/v.mp4", Read: fixedReader([]byte("video"), "video/mp4")},
		{Kind: "file", Read: fixedReader([]byte("文档正文"), "text/plain")},
	}
	out, err := buildChatContent(context.Background(), ChatInputCaps{Image: true, Audio: true, Video: true}, parts)
	if err != nil {
		t.Fatalf("buildChatContent: %v", err)
	}
	if len(out) != 5 {
		t.Fatalf("应产出 5 个块，实际 %d", len(out))
	}
	first, _ := out[0].(map[string]any)
	if first["type"] != "text" || first["text"] != "hello" {
		t.Fatalf("text 块不正确: %+v", first)
	}
	image, _ := out[1].(map[string]any)
	imageURL, _ := image["image_url"].(map[string]any)
	url, _ := imageURL["url"].(string)
	if !strings.HasPrefix(url, "data:image/") || !strings.Contains(url, ";base64,") {
		t.Fatalf("image 块应为 data URL，实际 %q", url)
	}
	audio, _ := out[2].(map[string]any)
	audioPart, _ := audio["input_audio"].(map[string]any)
	if audio["type"] != "input_audio" || audioPart["format"] != "wav" {
		t.Fatalf("audio 块不正确: %+v", audio)
	}
	video, _ := out[3].(map[string]any)
	videoPart, _ := video["video_url"].(map[string]any)
	if video["type"] != "video_url" || videoPart["url"] != "https://cdn/v.mp4" {
		t.Fatalf("video 块不正确: %+v", video)
	}
	file, _ := out[4].(map[string]any)
	if file["type"] != "text" || file["text"] != "文档正文" {
		t.Fatalf("file 块应抽成 text，实际 %+v", file)
	}
}

func TestBuildChatContentCapabilityGate(t *testing.T) {
	png, _ := base64.StdEncoding.DecodeString(
		"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jRZkAAAAASUVORK5CYII=",
	)
	cases := []struct {
		name string
		caps ChatInputCaps
		kind string
	}{
		{"图片", ChatInputCaps{}, "image"},
		{"音频", ChatInputCaps{}, "audio"},
		{"视频", ChatInputCaps{}, "video"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			part := ChatInputPart{Kind: tc.kind, Read: fixedReader(png, "image/png")}
			if _, err := buildChatContent(context.Background(), tc.caps, []ChatInputPart{part}); err == nil {
				t.Fatal("不支持的类型应报错")
			}
		})
	}
}

func TestBuildChatContentLimits(t *testing.T) {
	limit := uploadcfg.LLMPolicy().MaxAttachments
	parts := make([]ChatInputPart, 0, limit+1)
	for i := 0; i < limit+1; i++ {
		parts = append(parts, ChatInputPart{Kind: "image", Read: fixedReader([]byte("x"), "image/png")})
	}
	if _, err := buildChatContent(context.Background(), ChatInputCaps{Image: true}, parts); err == nil {
		t.Fatalf("超过 %d 个非文本引用应报错", limit)
	}
}

func TestAudioFormatOf(t *testing.T) {
	if audioFormatOf("audio/wav") != "wav" || audioFormatOf("audio/mpeg") != "mp3" {
		t.Fatal("音频格式映射不正确")
	}
	if audioFormatOf("audio/ogg") != "" {
		t.Fatal("不支持的音频格式应返回空")
	}
}
