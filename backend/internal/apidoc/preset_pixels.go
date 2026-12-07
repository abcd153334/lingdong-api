package apidoc

import (
	"math"
	"strconv"
	"strings"

	"lingdong-api/internal/service/billing"
)

// PresetTierPixels 是「档位 × 画幅 → 像素」的统一事实表。
//
// 必须与 packages/ai-core/src/meta/pixel-presets.json 逐格一致：
// 桌面本地矩阵和云端契约矩阵都从这份事实取值，禁止再按长边公式另造一套。
// 表内数值已满足主流图像模型约束：16 对齐、长边 ≤3840、长短边比 ≤3、
// 总像素 655,360–8,294,400（gpt-image 官方口径）。
var PresetTierPixels = map[string]map[string]string{
	"1K": {
		"1:1": "1024x1024", "16:9": "1280x720", "9:16": "720x1280",
		"4:3": "1152x864", "3:4": "864x1152", "3:2": "1536x1024",
		"2:3": "1024x1536", "5:4": "1120x896", "4:5": "896x1120",
		"21:9": "1456x624", "9:21": "624x1456", "1:3": "688x2048",
		"3:1": "2048x688", "2:1": "1536x768", "1:2": "768x1536",
	},
	"1.5K": {
		"1:1": "1536x1536", "16:9": "1536x864", "9:16": "864x1536",
		"4:3": "1536x1152", "3:4": "1152x1536", "3:2": "1632x1088",
		"2:3": "1088x1632", "5:4": "1536x1232", "4:5": "1232x1536",
		"21:9": "1536x656", "9:21": "656x1536", "1:3": "512x1536",
		"3:1": "1536x512", "2:1": "1664x832", "1:2": "832x1664",
	},
	"2K": {
		"1:1": "2048x2048", "16:9": "2048x1152", "9:16": "1152x2048",
		"4:3": "2304x1728", "3:4": "1728x2304", "3:2": "2048x1360",
		"2:3": "1360x2048", "5:4": "2240x1792", "4:5": "1792x2240",
		"21:9": "2912x1248", "9:21": "1248x2912", "1:3": "1280x3840",
		"3:1": "3840x1280", "2:1": "3072x1536", "1:2": "1536x3072",
	},
	"4K": {
		"1:1": "2880x2880", "16:9": "3840x2160", "9:16": "2160x3840",
		"4:3": "3264x2448", "3:4": "2448x3264", "3:2": "3504x2336",
		"2:3": "2336x3504", "5:4": "3200x2560", "4:5": "2560x3200",
		"21:9": "3840x1648", "9:21": "1648x3840", "2:1": "3840x1920",
		"1:2": "1920x3840",
	},
}

const presetDeriveMaxEdge = 3840

// PixelForTierAspect 返回档位 × 画幅的像素串；空串表示这一格没有可信值。
//
// 预设命中即用；未收录档位按与桌面 derivePixel 相同的公式推导：
// 长边取档位边长（最大 3840），两边对齐到 16。推不出来不猜，交给缺格校验。
func PixelForTierAspect(tier, aspect string) string {
	tier = strings.ToUpper(strings.TrimSpace(tier))
	aspect = strings.TrimSpace(aspect)
	if aspect == "auto" || aspect == "adaptive" {
		return "auto"
	}
	if row, ok := PresetTierPixels[tier]; ok {
		if px := strings.TrimSpace(row[aspect]); px != "" {
			return px
		}
	}

	side, ok := billing.TierSidePixels(tier)
	if !ok || side <= 0 {
		return ""
	}
	base := math.Min(float64(side), presetDeriveMaxEdge)
	parts := strings.Split(aspect, ":")
	if len(parts) != 2 {
		return ""
	}
	w, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
	h, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err1 != nil || err2 != nil || w <= 0 || h <= 0 {
		return ""
	}
	var width, height float64
	if w >= h {
		width = align16(base)
		height = align16(base * float64(h) / float64(w))
	} else {
		width = align16(base * float64(w) / float64(h))
		height = align16(base)
	}
	if width <= 0 || height <= 0 {
		return ""
	}
	return strconv.Itoa(int(width)) + "x" + strconv.Itoa(int(height))
}

func align16(n float64) float64 {
	return math.Max(16, math.Round(n/16)*16)
}
