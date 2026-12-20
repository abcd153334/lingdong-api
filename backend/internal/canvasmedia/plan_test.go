package canvasmedia

import "testing"

func ptrInt(v int) *int { return &v }

func TestOutputDirectoryMatchesDesktop(t *testing.T) {
	cases := []struct {
		in   GenerateInput
		want string
	}{
		{GenerateInput{OutputDirectory: "/assets/n1/"}, "assets/n1/"},
		{GenerateInput{NodeID: "n2"}, "assets/n2"},
		{GenerateInput{}, "assets/generated"},
		{GenerateInput{OutputDirectory: `assets\n3`}, "assets/n3"},
	}
	for _, c := range cases {
		if got := OutputDirectory(c.in); got != c.want {
			t.Fatalf("OutputDirectory(%+v)=%q want %q", c.in, got, c.want)
		}
	}
}

func TestResolveVideoModeRequiresCanonical(t *testing.T) {
	for _, mode := range []string{"text_only", "image_to_video", "first_last_frame", "multi_ref", "library_multi_ref"} {
		if got, err := ResolveVideoMode(GenerateInput{Mode: mode}); err != nil || got != mode {
			t.Fatalf("canonical mode %q rejected: %q %v", mode, got, err)
		}
	}
	for _, invalid := range []any{nil, "", "startEndRequired", "endFrameOptional", "startFrameOptional"} {
		if _, err := ResolveVideoMode(GenerateInput{Mode: invalid}); err == nil {
			t.Fatalf("invalid mode %v must fail", invalid)
		}
	}
}

func TestBuildVideoRefs(t *testing.T) {
	first := &Ref{Path: "first.png"}
	last := &Ref{Path: "last.png"}
	refs, lastRef, err := BuildVideoRefs(GenerateInput{FirstFrame: first, LastFrame: last}, "first_last_frame")
	if err != nil || len(refs) != 1 || refs[0] != "first.png" || lastRef == nil || *lastRef != "last.png" {
		t.Fatalf("first_last_frame refs wrong: %v %v %v", refs, lastRef, err)
	}
	if _, _, err := BuildVideoRefs(GenerateInput{FirstFrame: first}, "first_last_frame"); err == nil {
		t.Fatal("missing last frame must fail")
	}
	refs, _, _ = BuildVideoRefs(GenerateInput{Images: []Ref{{Path: "a"}, {Path: "b"}}}, "image_to_video")
	if len(refs) != 2 {
		t.Fatalf("i2v should keep all images, got %v", refs)
	}
}

func TestBuildDraftAudioMapping(t *testing.T) {
	draft, err := BuildDraft(GenerateInput{
		MediaType: "audio", Prompt: "hi",
		Other: map[string]any{"title": "t", "tags": "pop", "lyrics": "la", "instrumental": false, "custom_mode": false},
	})
	if err != nil {
		t.Fatalf("BuildDraft: %v", err)
	}
	if draft.MusicTitle != "t" || draft.MusicStyleTags != "" || draft.MusicLyrics != "" {
		t.Fatalf("画布只保留 title，不读取 tags/lyrics：%+v", draft)
	}
	if draft.MakeInstrumental == nil || *draft.MakeInstrumental != 0 {
		t.Fatal("instrumental false should map to 0")
	}
	if draft.CustomMode == nil || *draft.CustomMode != 0 {
		t.Fatal("custom_mode false should map to 0")
	}
}

// 音乐字段兼容前端规则命名（style/make_instrumental）与历史开关值；
// 画布不读取 style/lyrics（只有提示词一个文本源）。
func TestBuildDraftMusicFieldFallbacks(t *testing.T) {
	draft, err := BuildDraft(GenerateInput{
		MediaType: "audio", Prompt: "hi",
		Other: map[string]any{
			"style": "jazz", "lyrics": "la", "make_instrumental": 1, "custom_mode": "false",
		},
	})
	if err != nil {
		t.Fatalf("BuildDraft: %v", err)
	}
	if draft.MusicStyleTags != "" {
		t.Fatalf("画布不读取 style：%+v", draft)
	}
	if draft.MakeInstrumental == nil || *draft.MakeInstrumental != 1 {
		t.Fatalf("make_instrumental 应回落成 1：%+v", draft)
	}
	if draft.CustomMode == nil || *draft.CustomMode != 0 {
		t.Fatalf("字符串 false 应归一成 0：%+v", draft)
	}
	// 纯音乐必须清空歌词，否则服务端报 instrumental_lyrics_conflict。
	if draft.MusicLyrics != "" {
		t.Fatalf("纯音乐不应保留歌词：%+v", draft)
	}
}

// 画布音乐开关必须显式下发 false：缺省不能落到渠道默认值（部分渠道默认纯音乐）。
func TestBuildDraftMusicDeterministicDefaults(t *testing.T) {
	draft, err := BuildDraft(GenerateInput{MediaType: "audio", Prompt: "轻快民谣"})
	if err != nil {
		t.Fatalf("BuildDraft: %v", err)
	}
	if draft.MakeInstrumental == nil || *draft.MakeInstrumental != 0 {
		t.Fatalf("缺省 instrumental 必须是 0：%+v", draft)
	}
	if draft.CustomMode == nil || *draft.CustomMode != 0 {
		t.Fatalf("缺省 custom_mode 必须是 0：%+v", draft)
	}
	if draft.MusicLyrics != "" {
		t.Fatalf("非自定义模式不应带歌词：%+v", draft)
	}
}

// 模型没有 lyrics 字段时，画布约定歌词写在提示词里。
func TestBuildDraftMusicCustomModeUsesPromptAsLyrics(t *testing.T) {
	draft, err := BuildDraft(GenerateInput{
		MediaType: "audio", Prompt: "第一句\n第二句",
		Other: map[string]any{"custom_mode": true},
	})
	if err != nil {
		t.Fatalf("BuildDraft: %v", err)
	}
	if draft.CustomMode == nil || *draft.CustomMode != 1 {
		t.Fatalf("custom_mode 应为 1：%+v", draft)
	}
	if draft.MusicLyrics != "第一句\n第二句" {
		t.Fatalf("自定义模式应把提示词当作歌词：%+v", draft)
	}
}

// 画布只有提示词一个文本源：历史 lyrics/tags/style 不得覆盖，也不得二次下发。
func TestBuildDraftMusicIgnoresSemanticOverrides(t *testing.T) {
	draft, err := BuildDraft(GenerateInput{
		MediaType: "audio", Prompt: "节点提示词",
		Other: map[string]any{
			"custom_mode": true, "lyrics": "历史歌词", "tags": "pop", "style": "jazz",
			"extra_flag": "keep",
		},
	})
	if err != nil {
		t.Fatalf("BuildDraft: %v", err)
	}
	if draft.MusicLyrics != "节点提示词" {
		t.Fatalf("自定义模式歌词应来自提示词：%+v", draft)
	}
	if draft.MusicStyleTags != "" {
		t.Fatalf("画布不读取 tags/style：%+v", draft)
	}
	if draft.ParamOverrides["lyrics"] != nil || draft.ParamOverrides["custom_mode"] != nil ||
		draft.ParamOverrides["tags"] != nil || draft.ParamOverrides["style"] != nil {
		t.Fatalf("语义键不得进入扩展参数：%+v", draft.ParamOverrides)
	}
	if draft.ParamOverrides["extra_flag"] != "keep" {
		t.Fatalf("非语义扩展参数应保留：%+v", draft.ParamOverrides)
	}
}

// 纯音乐与自定义歌词互斥：歌词清空、custom_mode 归零。
func TestBuildDraftMusicInstrumentalDropsCustomMode(t *testing.T) {
	draft, err := BuildDraft(GenerateInput{
		MediaType: "audio", Prompt: "配乐",
		Other: map[string]any{"instrumental": true, "custom_mode": true, "lyrics": "第一句"},
	})
	if err != nil {
		t.Fatalf("BuildDraft: %v", err)
	}
	if draft.MakeInstrumental == nil || *draft.MakeInstrumental != 1 {
		t.Fatalf("instrumental 应为 1：%+v", draft)
	}
	if draft.CustomMode == nil || *draft.CustomMode != 0 {
		t.Fatalf("纯音乐必须关闭 custom_mode：%+v", draft)
	}
	if draft.MusicLyrics != "" {
		t.Fatalf("纯音乐不应保留歌词：%+v", draft)
	}
}

func TestBuildDraftCarriesReferenceAudio(t *testing.T) {
	draft, err := BuildDraft(GenerateInput{
		MediaType: "audio", Prompt: "hi",
		ReferenceAudio: &Ref{Path: "https://cdn/voice.mp3", MimeType: "audio/mpeg"},
	})
	if err != nil {
		t.Fatalf("BuildDraft: %v", err)
	}
	if draft.ReferenceAudioURL != "https://cdn/voice.mp3" {
		t.Fatalf("参考音频未进入草稿：%+v", draft)
	}
}

func TestBuildDraftVideoPrimaryIndex(t *testing.T) {
	draft, err := BuildDraft(GenerateInput{
		MediaType: "video", Prompt: "p", Ratio: "16:9",
		Duration: ptrInt(5), Resolution: "720p",
		Images: []Ref{{Path: "a.png"}}, Mode: "image_to_video",
	})
	if err != nil {
		t.Fatalf("BuildDraft: %v", err)
	}
	if draft.VideoMode != "image_to_video" || draft.AspectRatio != "16:9" ||
		draft.DurationSec == nil || *draft.DurationSec != 5 || draft.VideoResolution != "720p" {
		t.Fatalf("video fields wrong: %+v", draft)
	}
	if draft.PrimaryReferenceIndex == nil || *draft.PrimaryReferenceIndex != 0 {
		t.Fatal("non-multi_ref with refs must set primaryReferenceIndex=0")
	}
	// multi_ref 不设 primary（与桌面一致）。
	multi, _ := BuildDraft(GenerateInput{MediaType: "video", Mode: "multi_ref", Images: []Ref{{Path: "a"}, {Path: "b"}}})
	if multi.PrimaryReferenceIndex != nil {
		t.Fatal("multi_ref must not set primaryReferenceIndex")
	}
}
