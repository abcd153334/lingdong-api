package uploadcfg

import "testing"

func TestLLMPolicyDerivesFromSettings(t *testing.T) {
	s := Defaults()
	s.Enabled = true
	s.Limits = map[string]int64{
		KindImage: 7, KindAudio: 9, KindVideo: 11, KindDocument: 13, KindText: 1,
	}
	s.Types = map[string]string{
		"png": KindImage, "gif": KindImage,
		"wav": KindAudio, "mp3": KindAudio, "ogg": KindAudio,
		"mp4": KindVideo, "webm": KindVideo, "mov": KindVideo,
		"pdf": KindDocument, "txt": KindText,
	}
	p := llmPolicyFrom(s)
	if !p.Enabled {
		t.Fatal("policy 应启用")
	}
	if p.Kinds[KindAudio].MaxBytes != 9<<20 || p.Kinds[KindVideo].MaxBytes != 11<<20 {
		t.Fatalf("上限必须来自 uploadcfg，实际 audio=%d video=%d", p.Kinds[KindAudio].MaxBytes, p.Kinds[KindVideo].MaxBytes)
	}
	if _, _, _, ok := p.LLMExtInfo("ogg"); ok {
		t.Fatal("LLM wire 不能表达的 ogg 不应进入 LLM 策略")
	}
	if _, _, _, ok := p.LLMExtInfo("gif"); ok {
		t.Fatal("未进入 LLM wire 支持的 gif 不应进入 LLM 策略")
	}
	if kind, _, format, ok := p.LLMExtInfo("mp3"); !ok || kind != KindAudio || format != "mp3" {
		t.Fatalf("mp3 策略异常 kind=%s format=%s ok=%v", kind, format, ok)
	}
	if p.MaxAttachments <= 0 || p.Version == "" {
		t.Fatal("策略必须带数量上限与版本")
	}
	v1 := p.Version
	s.Limits[KindAudio] = 10
	if llmPolicyFrom(s).Version == v1 {
		t.Fatal("上限变化后策略版本必须变化")
	}
}
