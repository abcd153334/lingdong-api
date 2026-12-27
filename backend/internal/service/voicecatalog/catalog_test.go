package voicecatalog

import (
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"lingdong-api/internal/modelcap"
)

var sha256Re = regexp.MustCompile(`^[0-9a-f]{64}$`)

func TestCatalogMetadata(t *testing.T) {
	cat, err := Load()
	if err != nil {
		t.Fatalf("加载目录失败: %v", err)
	}
	if cat.Version != 1 {
		t.Fatalf("version = %d, want 1", cat.Version)
	}
	if !strings.HasPrefix(cat.Source, "https://platform.qianwenai.com/") {
		t.Fatalf("source 非法: %q", cat.Source)
	}
	if !sha256Re.MatchString(cat.SourceSha256) {
		t.Fatalf("sourceSha256 非法: %q", cat.SourceSha256)
	}
	if !strings.HasPrefix(cat.BaseAudioArchive.URL, "https://") {
		t.Fatalf("baseAudioArchive.url 非法: %q", cat.BaseAudioArchive.URL)
	}
	if len(cat.Models) != 4 {
		t.Fatalf("模型数量 = %d, want 4", len(cat.Models))
	}
	for _, id := range ModelIDs() {
		if _, ok := cat.Models[id]; !ok {
			t.Fatalf("目录缺少模型 %s", id)
		}
	}
}

func TestCatalogCountsAndCategories(t *testing.T) {
	cases := []struct {
		model  string
		total  int
		first  string
		groups map[string]int
	}{
		{
			model: "qwen-audio-3.1-tts-plus", total: 4, first: "longanlingxin_v3.1",
			groups: map[string]int{"旗舰": 4},
		},
		{
			model: "qwen-audio-3.1-tts-flash", total: 153, first: "longanhuan_v3.1",
			groups: map[string]int{"多语种与方言": 4, "精品中文": 42, "精品英文": 15, "其他系统": 27, "小语种": 65},
		},
		{
			model: "qwen-audio-3.0-tts-plus", total: 599, first: "longanlingxin",
			groups: map[string]int{"系统音色": 2, "基础音色": 597},
		},
		{
			model: "qwen-audio-3.0-tts-flash", total: 609, first: "longanfengyue",
			groups: map[string]int{"系统音色": 12, "基础音色": 597},
		},
	}
	for _, c := range cases {
		voices := VoicesForModel(c.model)
		if len(voices) != c.total {
			t.Fatalf("%s 音色数 = %d, want %d", c.model, len(voices), c.total)
		}
		if voices[0].Value != c.first {
			t.Fatalf("%s 首项音色 = %q, want %q", c.model, voices[0].Value, c.first)
		}
		counts := map[string]int{}
		for _, v := range voices {
			counts[v.Category]++
		}
		if len(counts) != len(c.groups) {
			t.Fatalf("%s 分组 = %v, want %v", c.model, counts, c.groups)
		}
		for group, want := range c.groups {
			if counts[group] != want {
				t.Fatalf("%s 分组 %s = %d, want %d", c.model, group, counts[group], want)
			}
		}
	}
}

func TestCatalogVoiceFields(t *testing.T) {
	for _, modelID := range ModelIDs() {
		voices := VoicesForModel(modelID)
		if problems := modelcap.ValidateVoiceOptions(voices); len(problems) > 0 {
			t.Fatalf("%s 目录校验失败: %v", modelID, problems)
		}
		seen := map[string]bool{}
		for _, v := range voices {
			if seen[v.Value] {
				t.Fatalf("%s 音色重复: %s", modelID, v.Value)
			}
			seen[v.Value] = true
			if strings.TrimSpace(v.Label) == "" || utf8.RuneCountInString(v.Label) > 64 {
				t.Fatalf("%s 音色 %s label 非法: %q", modelID, v.Value, v.Label)
			}
			if v.Category == "" {
				t.Fatalf("%s 音色 %s 缺少 category", modelID, v.Value)
			}
			if len(v.Languages) == 0 {
				t.Fatalf("%s 音色 %s 缺少 languages", modelID, v.Value)
			}
			for _, lang := range v.Languages {
				if strings.TrimSpace(lang.Label) == "" {
					t.Fatalf("%s 音色 %s 的语种 %s 缺少 label", modelID, v.Value, lang.Value)
				}
			}
			switch v.Source {
			case "system":
				if v.Features == nil {
					t.Fatalf("%s 系统音色 %s 缺少 features", modelID, v.Value)
				}
				if len(v.Previews) == 0 {
					t.Fatalf("%s 系统音色 %s 缺少 previews", modelID, v.Value)
				}
				for _, p := range v.Previews {
					if !strings.HasPrefix(p.URL, "https://") {
						t.Fatalf("%s 系统音色 %s 试听地址非法: %q", modelID, v.Value, p.URL)
					}
				}
			case "base":
				if v.Features != nil {
					t.Fatalf("%s 基础音色 %s 不应带 features（官网未声明）", modelID, v.Value)
				}
				if len(v.Previews) != 0 {
					t.Fatalf("%s 基础音色 %s 不应带 previews（官方无单文件直链）", modelID, v.Value)
				}
				if v.Age <= 0 || len(v.Traits) != 1 || len(v.Scenes) != 1 {
					t.Fatalf("%s 基础音色 %s 元数据不完整: %+v", modelID, v.Value, v)
				}
			default:
				t.Fatalf("%s 音色 %s source 非法: %q", modelID, v.Value, v.Source)
			}
		}
	}
}

func TestCatalogPreviewCounts(t *testing.T) {
	want := map[string]int{
		"qwen-audio-3.1-tts-plus":  12,
		"qwen-audio-3.1-tts-flash": 166,
		"qwen-audio-3.0-tts-plus":  2,
		"qwen-audio-3.0-tts-flash": 12,
	}
	for modelID, total := range want {
		count := 0
		for _, v := range VoicesForModel(modelID) {
			count += len(v.Previews)
		}
		if count != total {
			t.Fatalf("%s 试听片段数 = %d, want %d", modelID, count, total)
		}
	}
}

func TestCatalogLabels(t *testing.T) {
	cases := []struct {
		model string
		value string
		label string
	}{
		{"qwen-audio-3.1-tts-plus", "longanlingxin_v3.1", "龙安灵心·旗舰多语种女声"},
		{"qwen-audio-3.1-tts-flash", "longanhuan_v3.1", "龙安欢·多语种方言女声"},
		{"qwen-audio-3.1-tts-flash", "yuxiaoyun_v3.1", "于小云·元气亲切女声"},
		{"qwen-audio-3.1-tts-flash", "Emily_v3.1", "Emily·英式女声"},
		{"qwen-audio-3.1-tts-flash", "longanyuanfei_v3.1", "龙安元妃·高傲妃子女声"},
		{"qwen-audio-3.1-tts-flash", "qwen-audio-3.1-tts-flash-zora_bg", "Zora·保加利亚语男声"},
		{"qwen-audio-3.0-tts-plus", "longanlingxin", "龙安灵心·知心温暖女声"},
		{"qwen-audio-3.0-tts-flash", "longanhuan_v3.6", "龙安欢·社交陪伴女声"},
		{"qwen-audio-3.0-tts-flash", "loongmary", "loongmary·温暖英音女声"},
		{"qwen-audio-3.0-tts-plus", "qwen-audio-3.0-tts-plus-longcanzhuyue", "龙璨竹月·平实质朴女声"},
		{"qwen-audio-3.0-tts-plus", "qwen-audio-3.0-tts-plus-longchuanrongshuo", "龙川蓉朔·沉稳大气音色"},
	}
	for _, c := range cases {
		voice := findVoice(t, c.model, c.value)
		if voice.Label != c.label {
			t.Fatalf("%s/%s label = %q, want %q", c.model, c.value, voice.Label, c.label)
		}
	}
}

func TestCatalogFeatures(t *testing.T) {
	zh := findVoice(t, "qwen-audio-3.1-tts-plus", "longanlingxin_v3.1")
	if zh.Features == nil || !zh.Features.Ssml || !zh.Features.Instruction || !zh.Features.Timestamp {
		t.Fatalf("3.1 旗舰音色 features 应全为 true: %+v", zh.Features)
	}
	en := findVoice(t, "qwen-audio-3.0-tts-flash", "loongmary")
	if en.Features == nil || en.Features.Ssml || en.Features.Instruction || en.Features.Timestamp {
		t.Fatalf("loongmary 三个特性应全为 false: %+v", en.Features)
	}
}

func TestCatalogBaseVoiceParity(t *testing.T) {
	plus := VoicesForModel("qwen-audio-3.0-tts-plus")[2:]
	flash := VoicesForModel("qwen-audio-3.0-tts-flash")[12:]
	if len(plus) != 597 || len(flash) != 597 {
		t.Fatalf("基础音色数量 = %d/%d, want 597/597", len(plus), len(flash))
	}
	for i := range plus {
		p, f := plus[i], flash[i]
		if !strings.HasPrefix(p.Value, "qwen-audio-3.0-tts-plus-") || !strings.HasPrefix(f.Value, "qwen-audio-3.0-tts-flash-") {
			t.Fatalf("第 %d 条基础音色 value 前缀错误: %q / %q", i+1, p.Value, f.Value)
		}
		ps := strings.TrimPrefix(p.Value, "qwen-audio-3.0-tts-plus-")
		fs := strings.TrimPrefix(f.Value, "qwen-audio-3.0-tts-flash-")
		if ps != fs {
			t.Fatalf("第 %d 条基础音色后缀不一致: %q / %q", i+1, ps, fs)
		}
		if p.Label != f.Label || p.Gender != f.Gender || p.Age != f.Age ||
			strings.Join(p.Traits, "|") != strings.Join(f.Traits, "|") ||
			strings.Join(p.Scenes, "|") != strings.Join(f.Scenes, "|") ||
			p.Languages[0].Value != f.Languages[0].Value {
			t.Fatalf("第 %d 条基础音色 plus/flash 元数据不一致: %+v / %+v", i+1, p, f)
		}
	}
}

func TestCatalogMultilingualLanguages(t *testing.T) {
	want := []string{
		"zh", "en", "ja", "ko", "fr", "de", "pt", "it", "vi", "id",
		"zh-sh", "zh-yue", "zh-ne", "zh-cq", "zh-sx", "zh-yn", "zh-nb", "zh-gs",
	}
	for _, modelID := range []string{"qwen-audio-3.1-tts-plus", "qwen-audio-3.1-tts-flash"} {
		for _, value := range []string{"longanlingxin_v3.1", "xunanchuan_v3.1", "longanhuan_v3.1", "longanfengyue_v3.1"} {
			voice := findVoice(t, modelID, value)
			if len(voice.Languages) != len(want) {
				t.Fatalf("%s/%s 语种数 = %d, want %d", modelID, value, len(voice.Languages), len(want))
			}
			for i, code := range want {
				if voice.Languages[i].Value != code {
					t.Fatalf("%s/%s 第 %d 个语种 = %q, want %q", modelID, value, i, voice.Languages[i].Value, code)
				}
			}
		}
	}
}

func TestCatalogGenderWhitelist(t *testing.T) {
	voice := findVoice(t, "qwen-audio-3.0-tts-plus", "qwen-audio-3.0-tts-plus-longchuanrongshuo")
	if voice.Gender != "unknown" {
		t.Fatalf("龙川蓉朔 gender = %q, want unknown", voice.Gender)
	}
}

func findVoice(t *testing.T, modelID, value string) modelcap.VoiceOption {
	t.Helper()
	for _, v := range VoicesForModel(modelID) {
		if v.Value == value {
			return v
		}
	}
	t.Fatalf("%s 缺少音色 %s", modelID, value)
	return modelcap.VoiceOption{}
}
