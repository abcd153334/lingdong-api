package apidoc

import (
	"strconv"
	"strings"
	"testing"
)

func TestPresetTierPixelsMatchGPTImageTable(t *testing.T) {
	for aspect, cols := range GPTImageTierPixels {
		/* 1:3 / 3:1 在预设表里有额外的 1K 列，官方表没有；本轮不改这类画幅。 */
		if aspect == "1:3" || aspect == "3:1" {
			continue
		}
		for tier, want := range cols {
			if got := PixelForTierAspect(tier, aspect); got != want {
				t.Fatalf("PixelForTierAspect(%q, %q) = %q, want official %q", tier, aspect, got, want)
			}
		}
	}
}

func TestPresetTierPixelsRespectMainstreamBudget(t *testing.T) {
	for tier, row := range PresetTierPixels {
		for aspect, raw := range row {
			parts := strings.Split(raw, "x")
			if len(parts) != 2 {
				t.Fatalf("%s × %s: 非法像素 %q", tier, aspect, raw)
			}
			w, errW := strconv.Atoi(parts[0])
			h, errH := strconv.Atoi(parts[1])
			if errW != nil || errH != nil || w <= 0 || h <= 0 {
				t.Fatalf("%s × %s: 非法像素 %q", tier, aspect, raw)
			}
			if w%16 != 0 || h%16 != 0 {
				t.Fatalf("%s × %s = %s 不是 16 的倍数", tier, aspect, raw)
			}
			if w > 3840 || h > 3840 {
				t.Fatalf("%s × %s = %s 超过长边 3840", tier, aspect, raw)
			}
			if w > h*3 || h > w*3 {
				t.Fatalf("%s × %s = %s 长宽比超过 3:1", tier, aspect, raw)
			}
			area := w * h
			if area < 655_360 || area > 8_294_400 {
				t.Fatalf("%s × %s = %s 面积 %d 越界", tier, aspect, raw, area)
			}
		}
	}
}

func TestOnePointFiveKPresetRow(t *testing.T) {
	cases := map[string]string{
		"1:1":  "1536x1536",
		"16:9": "1536x864",
		"9:16": "864x1536",
		"4:3":  "1536x1152",
		"21:9": "1536x656",
		"5:4":  "1536x1232",
		"1:3":  "512x1536",
		"2:1":  "1664x832",
	}
	for aspect, want := range cases {
		if got := PixelForTierAspect("1.5K", aspect); got != want {
			t.Fatalf("1.5K × %s = %q, want %q", aspect, got, want)
		}
	}
}

func TestPixelForTierAspectFallback(t *testing.T) {
	cases := map[string]string{
		"3K|16:9": "3072x1728",
		"5K|16:9": "3840x2160",
		"3K|9:16": "1728x3072",
	}
	for key, want := range cases {
		parts := strings.Split(key, "|")
		if got := PixelForTierAspect(parts[0], parts[1]); got != want {
			t.Fatalf("PixelForTierAspect(%q) = %q, want %q", key, got, want)
		}
	}
	if got := PixelForTierAspect("2K", "auto"); got != "auto" {
		t.Fatalf("auto = %q, want auto", got)
	}
}

// TestPresetTierPixelsNoDuplicateAcrossTiers 保证「同一模型的多档位」不会出现
// 两个档位映射到同一像素：契约把像素当选项值，一旦重复整条契约编译失败，
// 模型就没有契约（云端直接不可用）。1.5K 曾是复制 2K 的值，正是这个坑。
func TestPresetTierPixelsNoDuplicateAcrossTiers(t *testing.T) {
	for _, subset := range [][]string{
		{"1K", "1.5K", "2K"},
		{"1K", "2K", "4K"},
		{"1K", "1.5K", "2K", "4K"},
		{"2K", "3K", "4K"},
	} {
		seen := map[string]string{}
		for _, tier := range subset {
			for aspect, px := range PresetTierPixels[tier] {
				if prev, ok := seen[px]; ok {
					t.Fatalf("%v 档位重复像素 %s（%s 与 %s × %s）", subset, px, prev, tier, aspect)
				}
				seen[px] = tier + " × " + aspect
			}
		}
	}
}
