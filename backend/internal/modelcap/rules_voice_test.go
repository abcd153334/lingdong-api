package modelcap

import "testing"

func TestValidateVoiceOptions(t *testing.T) {
	valid := []VoiceOption{
		{
			Value: "longanlingxin_v3.1", Label: "龙安灵心·旗舰多语种女声", Gender: "female", Age: 25,
			Traits: []string{"知心"}, Scenes: []string{"社交陪伴"},
			Languages: []Option{{Value: "zh", Label: "中文（普通话）"}},
			Source:    "system", Category: "旗舰",
			Features: &VoiceFeatures{Ssml: true, Instruction: true, Timestamp: true},
			Previews: []VoicePreview{{Label: "试听1", URL: "https://example.com/a.wav"}},
		},
		{Value: "custom", Label: "自定义"},
	}
	if problems := ValidateVoiceOptions(valid); len(problems) > 0 {
		t.Fatalf("合法音色被误拒: %v", problems)
	}
	bad := [][]VoiceOption{
		{{Value: ""}},
		{{Value: "a"}, {Value: "a"}},
		{{Value: "a", Label: "   "}},
		{{Value: "a", Gender: "robot"}},
		{{Value: "a", Age: -1}},
		{{Value: "a", Source: "cloud"}},
		{{Value: "a", Languages: []Option{{Value: ""}}}},
		{{Value: "a", Previews: []VoicePreview{{URL: "ftp://example.com/a.wav"}}}},
		{{Value: "a", Previews: []VoicePreview{{URL: ""}}}},
	}
	for i, options := range bad {
		if problems := ValidateVoiceOptions(options); len(problems) == 0 {
			t.Fatalf("第 %d 组非法音色未被拦截: %+v", i, options)
		}
	}
}
