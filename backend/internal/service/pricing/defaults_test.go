package pricing

import "testing"

func TestDeriveDefaultsASRAndImageEdit(t *testing.T) {
	items := []ModelItem{
		{ID: "asr-1", Modality: "asr"},
		{ID: "asr-2", Modality: "asr"},
		{ID: "img-1", Modality: "image"},
		{ID: "img-edit", Modality: "image"},
		{ID: "tts-1", Modality: "audio"},
	}
	out := deriveDefaults(items, map[string]string{
		"asr":       "asr-2",
		"imageEdit": "img-edit",
		"audio":     "tts-1",
	})
	if out["asr"] != "asr-2" {
		t.Fatalf("配置 asr 默认应生效: %+v", out)
	}
	if out["imageEdit"] != "img-edit" {
		t.Fatalf("配置 imageEdit 默认应匹配 image 模态模型: %+v", out)
	}
	if out["audio"] != "tts-1" {
		t.Fatalf("配置 audio 默认应生效: %+v", out)
	}
	// 未配置 imageEdit 时不生成该键，保留客户端/服务端回退默认图片模型的兼容行为。
	fallback := deriveDefaults(items, map[string]string{"image": "img-1"})
	if _, ok := fallback["imageEdit"]; ok {
		t.Fatalf("未配置 imageEdit 不应自动生成键: %+v", fallback)
	}
	if fallback["asr"] != "asr-1" {
		t.Fatalf("未配置 asr 应自动回落首个 ASR 模型: %+v", fallback)
	}
}
