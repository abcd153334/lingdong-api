package apidoc

import (
	"fmt"
	"sort"
	"strings"
)

// Seedream 官方「档位 × 画幅 → 像素」事实表。
//
// 依据：官方《图片生成 API》的 size 一节，逐格照抄，不推导。
// 5.5 / 5.0 pro / 5.0 flash 共用 1K/1.5K/2K；lite / 4.5 / 4.0 共用 2K/3K/4K。
//
// 为什么必须单独成表：预置 rules.image.pixels、对外文档的换算表、测试三处
// 都要读同一份数据。手写两遍必然漂移（GptImage 曾出现文档与代码两套像素）。
var (
	// Seedream55TierPixels 是 5.5 / 5.0 pro / 5.0 flash 的像素表。
	Seedream55TierPixels = map[string]map[string]string{
		"1K": {
			"1:1": "1024x1024", "4:3": "1152x864", "3:4": "864x1152",
			"16:9": "1424x800", "9:16": "800x1424", "3:2": "1248x832",
			"2:3": "832x1248", "21:9": "1568x672", "9:21": "672x1568",
			// 4:5 / 5:4 不在官方 size 表中，按档位面积与画幅比例推导（实测可用）。
			"4:5": "896x1120", "5:4": "1120x896",
		},
		"1.5K": {
			"1:1": "1536x1536", "4:3": "1792x1344", "3:4": "1344x1792",
			"16:9": "2048x1152", "9:16": "1152x2048", "3:2": "1872x1248",
			"2:3": "1248x1872", "21:9": "2352x1008", "9:21": "1008x2352",
			"4:5": "1344x1680", "5:4": "1680x1344",
		},
		"2K": {
			"1:1": "2048x2048", "4:3": "2368x1776", "3:4": "1776x2368",
			"16:9": "2816x1584", "9:16": "1584x2816", "3:2": "2496x1664",
			"2:3": "1664x2496", "21:9": "3136x1344", "9:21": "1344x3136",
			"4:5": "1792x2240", "5:4": "2240x1792",
		},
	}

	// SeedreamLiteTierPixels 是 5.0 lite / 4.5 / 4.0 的像素表。
	SeedreamLiteTierPixels = map[string]map[string]string{
		"2K": {
			"1:1": "2048x2048", "4:3": "2304x1728", "3:4": "1728x2304",
			"16:9": "2848x1600", "9:16": "1600x2848", "3:2": "2496x1664",
			"2:3": "1664x2496", "21:9": "3136x1344", "9:21": "1344x3136",
			"4:5": "1792x2240", "5:4": "2240x1792",
		},
		"3K": {
			"1:1": "3072x3072", "4:3": "3456x2592", "3:4": "2592x3456",
			"16:9": "4096x2304", "9:16": "2304x4096", "3:2": "3744x2496",
			"2:3": "2496x3744", "21:9": "4704x2016", "9:21": "2016x4704",
			"4:5": "2688x3360", "5:4": "3360x2688",
		},
		"4K": {
			"1:1": "4096x4096", "4:3": "4704x3520", "3:4": "3520x4704",
			"16:9": "5504x3040", "9:16": "3040x5504", "3:2": "4992x3328",
			"2:3": "3328x4992", "21:9": "6240x2656", "9:21": "2656x6240",
			"4:5": "3584x4480", "5:4": "4480x3584",
		},
	}
)

// SeedreamTierTableNote 把一张像素表渲染成文档里的 Markdown 文本。
//
// 与事实表同源：改表即改文档，不需要再手写第二份。
func SeedreamTierTableNote(tiers map[string]map[string]string) string {
	if len(tiers) == 0 {
		return ""
	}
	// 档位顺序：1K → 1.5K → 2K → 3K → 4K
	order := []string{"1K", "1.5K", "2K", "3K", "4K"}
	keys := make([]string, 0, len(tiers))
	for _, k := range order {
		if _, ok := tiers[k]; ok {
			keys = append(keys, k)
		}
	}
	// 不在标准顺序里的档位按字典序补在后面（防御未来新增档）。
	extra := make([]string, 0)
	for k := range tiers {
		if !containsString(order, k) {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	keys = append(keys, extra...)

	aspects := []string{"1:1", "4:3", "3:4", "16:9", "9:16", "3:2", "2:3", "21:9", "9:21", "4:5", "5:4"}
	var b strings.Builder
	b.WriteString("同一行依次是 " + strings.Join(keys, " / ") + "：\n")
	for _, aspect := range aspects {
		cells := make([]string, 0, len(keys))
		for _, tier := range keys {
			v := strings.TrimSpace(tiers[tier][aspect])
			if v == "" {
				v = "—"
			}
			cells = append(cells, v)
		}
		b.WriteString(fmt.Sprintf("%s　%s\n", aspect, strings.Join(cells, " · ")))
	}
	return b.String()
}

func containsString(list []string, value string) bool {
	for _, v := range list {
		if v == value {
			return true
		}
	}
	return false
}
