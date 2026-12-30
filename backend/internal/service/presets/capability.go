package presets

import (
	"strings"

	"lingdong-api/internal/apidoc"
	"lingdong-api/internal/modelcap"
)

// applyPresetCapability 把预置覆盖项落到规则上（全量覆盖；首次写入使用）。
func applyPresetCapability(rules *modelcap.Rules, cap *presetCapability) {
	if rules == nil || cap == nil {
		return
	}
	if cap.TTS != nil {
		rules.TTS = cap.TTS
	}
	if cap.ASR != nil {
		rules.ASR = cap.ASR
	}
	if cap.AudioCaption != nil {
		rules.AudioCaption = cap.AudioCaption
	}
	// 参考素材上限对图片/视频通用。
	if cap.RefImagesMax > 0 {
		rules.ReferenceImages = &modelcap.RefImages{Max: cap.RefImagesMax}
	}
	if cap.RefAudiosMax > 0 {
		rules.ReferenceAudios = &modelcap.RefCount{
			Max:             cap.RefAudiosMax,
			MinSeconds:      cap.RefAudiosMinSeconds,
			MaxSeconds:      cap.RefAudiosMaxSeconds,
			MaxTotalSeconds: cap.RefAudiosMaxTotalSeconds,
		}
	}
	if cap.RefVideosMax > 0 {
		rules.ReferenceVideos = &modelcap.RefCount{Max: cap.RefVideosMax}
	}
	if rules.Image != nil {
		if cap.Edit != nil {
			rules.Image.Edit = *cap.Edit
		}
		if cap.Async != nil {
			rules.Image.Async = *cap.Async
		}
		if cap.MaskField != "" {
			rules.Image.MaskField = strings.TrimSpace(cap.MaskField)
		}
		if cap.EditRegion != nil {
			v := *cap.EditRegion
			rules.Image.EditRegion = &v
		}
		if len(cap.Counts) > 0 {
			rules.Image.Counts = append([]int64(nil), cap.Counts...)
		}
		if len(cap.Aspects) > 0 {
			rules.Image.Aspects = stringOptions(cap.Aspects)
		}
		if len(cap.Pixels) > 0 {
			rules.Image.Pixels = cap.Pixels
		}
		ensurePixelMatrix(rules.Image, cap.Aspects)
		if len(cap.Qualities) > 0 {
			rules.Image.Qualities = stringOptions(cap.Qualities)
		}
	}
	if rules.Video != nil {
		if cap.Audio != nil {
			rules.Video.Audio = *cap.Audio
		}
		if cap.Native != nil {
			rules.Video.Native = *cap.Native
		}
		if cap.TextToVideo != nil {
			rules.Video.TextToVideo = cap.TextToVideo
		}
		if cap.FirstLastFrame != nil {
			rules.Video.FirstLastFrame = *cap.FirstLastFrame
		}
		if len(cap.VideoAspects) > 0 {
			rules.Video.Aspects = stringOptions(cap.VideoAspects)
		}
		if len(cap.DurationGroups) > 0 {
			groups := make([]modelcap.DurationGroup, 0, len(cap.DurationGroups))
			for _, g := range cap.DurationGroups {
				res := g.Resolutions
				if len(res) == 0 {
					res = modelcap.Values(rules.Video.Resolutions)
				}
				groups = append(groups, modelcap.DurationGroup{
					Durations:   append([]int64(nil), g.Durations...),
					Resolutions: append([]string(nil), res...),
				})
			}
			rules.Video.DurationGroups = groups
		} else if len(cap.Durations) > 0 {
			rules.Video.DurationGroups = []modelcap.DurationGroup{{
				Durations:   append([]int64(nil), cap.Durations...),
				Resolutions: modelcap.Values(rules.Video.Resolutions),
			}}
		}
		if cap.ReferencePolicy != nil {
			rules.Video.ReferencePolicy = referencePolicyOf(cap.ReferencePolicy)
		}
	}
}

// mergePresetCapability 把后写入组的覆盖项合并进既有规则（跨组共享模型使用）。
//
// 规则：参考素材 / 画幅 / 像素 / 时长**只补空**，蒙版协议仅在未声明（nil）时补齐（含显式 false），
// MaskField 仅在规则为空时补齐（不覆盖管理员显式值，如多米内置模型 mask_url），
// 其余布尔能力取并集，质量档追加缺失项。
// 先写入的组决定冲突项（与价目「先写入者生效」一致）；后写入组仍能补齐前者没声明的
// 能力（例如 Grsai 给多米共用的 GPT Image 模型补质量档）。
func mergePresetCapability(rules *modelcap.Rules, cap *presetCapability) {
	if rules == nil || cap == nil {
		return
	}
	if cap.TTS != nil && rules.TTS == nil {
		rules.TTS = cap.TTS
	}
	if cap.ASR != nil && rules.ASR == nil {
		rules.ASR = cap.ASR
	}
	if cap.AudioCaption != nil && rules.AudioCaption == nil {
		rules.AudioCaption = cap.AudioCaption
	}
	if cap.RefImagesMax > 0 && (rules.ReferenceImages == nil || rules.ReferenceImages.Max == 0) {
		rules.ReferenceImages = &modelcap.RefImages{Max: cap.RefImagesMax}
	}
	if cap.RefAudiosMax > 0 {
		if rules.ReferenceAudios == nil || rules.ReferenceAudios.Max == 0 {
			rules.ReferenceAudios = &modelcap.RefCount{Max: cap.RefAudiosMax}
		}
		if rules.ReferenceAudios != nil {
			if rules.ReferenceAudios.MinSeconds == nil && cap.RefAudiosMinSeconds != nil {
				v := *cap.RefAudiosMinSeconds
				rules.ReferenceAudios.MinSeconds = &v
			}
			if rules.ReferenceAudios.MaxSeconds == nil && cap.RefAudiosMaxSeconds != nil {
				v := *cap.RefAudiosMaxSeconds
				rules.ReferenceAudios.MaxSeconds = &v
			}
			if rules.ReferenceAudios.MaxTotalSeconds == nil && cap.RefAudiosMaxTotalSeconds != nil {
				v := *cap.RefAudiosMaxTotalSeconds
				rules.ReferenceAudios.MaxTotalSeconds = &v
			}
		}
	}
	if cap.RefVideosMax > 0 && (rules.ReferenceVideos == nil || rules.ReferenceVideos.Max == 0) {
		rules.ReferenceVideos = &modelcap.RefCount{Max: cap.RefVideosMax}
	}
	if rules.Image != nil {
		if cap.Edit != nil && *cap.Edit {
			rules.Image.Edit = true
		}
		if cap.Async != nil && *cap.Async {
			rules.Image.Async = true
		}
		if cap.MaskField != "" && strings.TrimSpace(rules.Image.MaskField) == "" {
			rules.Image.MaskField = strings.TrimSpace(cap.MaskField)
		}
		if cap.EditRegion != nil && rules.Image.EditRegion == nil {
			v := *cap.EditRegion
			rules.Image.EditRegion = &v
		}
		if len(cap.Counts) > 0 && len(rules.Image.Counts) == 0 {
			rules.Image.Counts = append([]int64(nil), cap.Counts...)
		}
		if len(cap.Aspects) > 0 && len(rules.Image.Aspects) == 0 {
			rules.Image.Aspects = stringOptions(cap.Aspects)
		}
		if len(cap.Pixels) > 0 && len(rules.Image.Pixels) == 0 {
			rules.Image.Pixels = cap.Pixels
		}
		ensurePixelMatrix(rules.Image, cap.Aspects)
		if len(cap.Qualities) > 0 {
			have := make(map[string]bool, len(rules.Image.Qualities))
			for _, q := range rules.Image.Qualities {
				have[q.Value] = true
			}
			for _, q := range cap.Qualities {
				if !have[q] {
					rules.Image.Qualities = append(rules.Image.Qualities, modelcap.Option{Value: q})
					have[q] = true
				}
			}
		}
	}
	if rules.Video != nil {
		if cap.Audio != nil && *cap.Audio {
			rules.Video.Audio = true
		}
		if cap.Native != nil && *cap.Native {
			rules.Video.Native = true
		}
		if cap.TextToVideo != nil && !*cap.TextToVideo {
			rules.Video.TextToVideo = cap.TextToVideo
		}
		if cap.FirstLastFrame != nil && *cap.FirstLastFrame {
			rules.Video.FirstLastFrame = true
		}
		if len(cap.VideoAspects) > 0 && len(rules.Video.Aspects) == 0 {
			rules.Video.Aspects = stringOptions(cap.VideoAspects)
		}
		if len(cap.DurationGroups) > 0 && len(rules.Video.DurationGroups) == 0 {
			for _, g := range cap.DurationGroups {
				res := g.Resolutions
				if len(res) == 0 {
					res = modelcap.Values(rules.Video.Resolutions)
				}
				rules.Video.DurationGroups = append(rules.Video.DurationGroups, modelcap.DurationGroup{
					Durations:   append([]int64(nil), g.Durations...),
					Resolutions: append([]string(nil), res...),
				})
			}
		} else if len(cap.Durations) > 0 && len(rules.Video.DurationGroups) == 0 {
			rules.Video.DurationGroups = []modelcap.DurationGroup{{
				Durations:   append([]int64(nil), cap.Durations...),
				Resolutions: modelcap.Values(rules.Video.Resolutions),
			}}
		}
		if cap.ReferencePolicy != nil && rules.Video.ReferencePolicy == nil {
			rules.Video.ReferencePolicy = referencePolicyOf(cap.ReferencePolicy)
		}
	}
}

func referencePolicyOf(p *presetReferencePolicy) *modelcap.VideoReferencePolicy {
	if p == nil {
		return nil
	}
	out := &modelcap.VideoReferencePolicy{}
	if p.FirstLastFrame != nil {
		out.FirstLastFrame = &modelcap.VideoRefExclusion{
			ExcludesReferenceImages: p.FirstLastFrame.ExcludesReferenceImages,
			ExcludesReferenceAudios: p.FirstLastFrame.ExcludesReferenceAudios,
			ExcludesReferenceVideos: p.FirstLastFrame.ExcludesReferenceVideos,
		}
	}
	if p.ReferenceAudios != nil {
		out.ReferenceAudios = &modelcap.VideoRefRequirement{RequiresImages: p.ReferenceAudios.RequiresImages}
	}
	if p.ReferenceVideos != nil {
		out.ReferenceVideos = &modelcap.VideoRefRequirement{RequiresImages: p.ReferenceVideos.RequiresImages}
	}
	return out
}

// ensurePixelMatrix 保证画幅与像素矩阵一致：上游声明了新的比例，但像素表只有旧比例时，
// 前端的尺寸选择器会缺项。按档位短边推导缺失比例的宽高（偶数）。
func ensurePixelMatrix(img *modelcap.ImageRules, aspects []string) {
	if img == nil || len(aspects) == 0 {
		return
	}
	if len(img.Pixels) == 0 {
		img.Pixels = make(map[string]map[string]string, len(img.Tiers))
		for _, tier := range modelcap.Values(img.Tiers) {
			img.Pixels[tier] = map[string]string{}
		}
	}
	for tier, row := range img.Pixels {
		if row == nil {
			row = map[string]string{}
			img.Pixels[tier] = row
		}
		for _, aspect := range aspects {
			if v, exists := row[aspect]; exists && v != "" {
				continue
			}
			if px := apidoc.PixelForTierAspect(tier, aspect); px != "" {
				row[aspect] = px
			}
		}
	}
}

func stringOptions(values []string) []modelcap.Option {
	out := make([]modelcap.Option, 0, len(values))
	for _, v := range values {
		out = append(out, modelcap.Option{Value: v})
	}
	return out
}
