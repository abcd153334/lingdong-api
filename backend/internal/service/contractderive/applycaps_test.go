package contractderive

import (
	"testing"

	"lingdong-api/internal/apidoc"
	"lingdong-api/internal/modelcap"
)

// TestApplyCapsOverridesGroupInference 锁定「Caps 是能力的唯一显式声明」。
//
// 5.0 pro/flash 的 max_n=17 会让 SuggestRules 得出 counts>1，从而误带 image_group。
// ApplyCaps 必须依据 Caps 显式把 Group 设为 false、Layer 设为 true。
func TestApplyCapsOverridesGroupInference(t *testing.T) {
	rules := modelcap.Rules{
		Kind: "image",
		Image: &modelcap.ImageRules{
			Edit:   true,
			Group:  true, // 来自 counts>1 的错误推断
			Counts: []int64{1, 2, 4},
		},
	}
	got := ApplyCaps(rules, []apidoc.Cap{
		apidoc.CapT2I, apidoc.CapI2I, apidoc.CapImageLayer, apidoc.CapImageNative,
	})
	if got.Image.Group {
		t.Fatal("只声明图层、未声明组图的模型，Group 必须被显式覆盖为 false")
	}
	if !got.Image.Layer || !got.Image.Native {
		t.Fatal("Layer/Native 必须按 Caps 置位")
	}
	if len(got.Image.Counts) != 1 || got.Image.Counts[0] != 1 {
		t.Fatalf("图层单图模型的 counts 应为 [1]，实际 %v", got.Image.Counts)
	}
}

func TestApplyCapsMusicSplitsRoles(t *testing.T) {
	music := &modelcap.MusicRules{Generate: boolPtr(true), Lyrics: true, CustomMode: true, Instrumental: true}
	got := ApplyCaps(modelcap.Rules{Kind: "music", Music: music}, []apidoc.Cap{apidoc.CapMusic})
	if got.Music == nil || got.Music.Generate == nil || !*got.Music.Generate {
		t.Fatal("声明 music 应保留作曲")
	}
	if got.Music.Lyrics {
		t.Fatal("未声明 lyrics 不应保留写词")
	}
	lyricsOnly := ApplyCaps(
		modelcap.Rules{Kind: "music", Music: &modelcap.MusicRules{Generate: boolPtr(true), CustomMode: true, Instrumental: true}},
		[]apidoc.Cap{apidoc.CapLyrics},
	)
	if lyricsOnly.Music == nil || lyricsOnly.Music.Generate == nil || *lyricsOnly.Music.Generate {
		t.Fatal("只声明 lyrics 必须关闭作曲")
	}
	if !lyricsOnly.Music.Lyrics || lyricsOnly.Music.CustomMode || lyricsOnly.Music.Instrumental {
		t.Fatal("写词模型不应保留作曲开关")
	}
}

func TestApplyCapsMusicKeepsSuggestionWithoutCaps(t *testing.T) {
	rules := modelcap.Rules{Kind: "music", Music: &modelcap.MusicRules{Generate: boolPtr(true), Lyrics: true}}
	got := ApplyCaps(rules, nil)
	if got.Music == nil || !got.Music.Lyrics {
		t.Fatal("Caps 为空时不应清空建议值")
	}
}
func TestApplyCapsKeepsGroupForLite(t *testing.T) {
	rules := modelcap.Rules{Kind: "image", Image: &modelcap.ImageRules{Counts: []int64{1, 2, 4}}}
	got := ApplyCaps(rules, []apidoc.Cap{
		apidoc.CapT2I, apidoc.CapImageGroup, apidoc.CapImageStream, apidoc.CapImageSearch,
	})
	if !got.Image.Group || !got.Image.Stream || !got.Image.Search {
		t.Fatal("lite 的组图/流式/联网搜索必须按 Caps 置位")
	}
	if got.Image.Layer {
		t.Fatal("未声明图层的模型不应被置位")
	}
}
