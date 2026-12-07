package contractderive

import (
	"testing"

	"lingdong-api/internal/model"
	"lingdong-api/internal/modelfield"
)

func TestSuggestPixelsUsesCanonicalPresetTable(t *testing.T) {
	got := suggestPixels(
		[]string{"1K", "2K", "4K"},
		[]string{"1:1", "16:9", "3:2", "21:9"},
	)
	want := map[string]map[string]string{
		"1K": {"1:1": "1024x1024", "16:9": "1280x720", "3:2": "1536x1024", "21:9": "1456x624"},
		"2K": {"1:1": "2048x2048", "16:9": "2048x1152", "3:2": "2048x1360", "21:9": "2912x1248"},
		"4K": {"1:1": "2880x2880", "16:9": "3840x2160", "3:2": "3504x2336", "21:9": "3840x1648"},
	}
	for tier, row := range want {
		for aspect, px := range row {
			if got[tier][aspect] != px {
				t.Fatalf("%s × %s = %q, want %q", tier, aspect, got[tier][aspect], px)
			}
		}
	}
}

func TestSuggestPixelsKeepsMissingCellsEmpty(t *testing.T) {
	got := suggestPixels([]string{"4K"}, []string{"bad"})
	if len(got) != 0 {
		t.Fatalf("无法解析的画幅不应生成矩阵: %#v", got)
	}
}

func TestSuggestImageDefaultTierFirst(t *testing.T) {
	m := model.Model{
		ID:       "doubao-seedream-5-5-261028",
		Modality: "image",
		SpecPrices: model.SpecPrices{
			Kind: "per_image",
			TierPrice: map[string]int64{
				"1K": 1, "1.5K": 1, "2K": 1,
			},
			ResolutionFixed: "2K",
		},
	}
	tpl, _ := modelfield.Template("image")
	rules := suggestImage(m, nil, tpl)
	if rules == nil || len(rules.Tiers) == 0 || rules.Tiers[0].Value != "2K" {
		t.Fatalf("默认档应排在首位: %#v", rules)
	}
	/* 提档是「旋转」不是「复制」：重复档位会让契约因选项值重复而编译失败 */
	seen := map[string]bool{}
	for _, tier := range rules.Tiers {
		if seen[tier.Value] {
			t.Fatalf("档位重复: %#v", rules.Tiers)
		}
		seen[tier.Value] = true
	}
	if len(rules.Tiers) != 3 {
		t.Fatalf("档位数应保持 3，实际 %#v", rules.Tiers)
	}
}
