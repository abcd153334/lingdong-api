package contract

import (
	"strings"
	"time"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcontract"
	"lingdong-api/internal/service/billing"
	"lingdong-api/internal/service/iconref"
	"lingdong-api/internal/service/pricing"
)

// Projection 是编译单个模型时从 models 行投影出的展示与计费快照。
// 作者数据里不允许出现这两块，保存/发布时一律以本结构覆盖。
type Projection struct {
	Display         modelcontract.Display
	Billing         modelcontract.Billing
	MaxOutputTokens int
	// ContextWindow 是 models.context_window 的模型真实窗口（>0 才有效；0 = 未声明）。
	ContextWindow int
}

// Project 从 models 行投影 display / billing。
//
// pm 是定价目录里的同一模型（可选）：它带供应商名、颜色与已派生的图标地址。
// 模型未上架时 pm 为 nil，仍可按 models 行投影（名称/描述/图标 token/标签/价格）。
func Project(m model.Model, pm *pricing.PublicModel) Projection {
	out := Projection{
		Display:         projectDisplay(m, pm),
		Billing:         projectBilling(m),
		MaxOutputTokens: m.MaxOutputTokens,
		ContextWindow:   m.ContextWindow,
	}
	return out
}

func projectDisplay(m model.Model, pm *pricing.PublicModel) modelcontract.Display {
	d := modelcontract.Display{Name: m.DisplayName}
	if d.Name == "" {
		d.Name = m.ID
	}
	if m.Description != "" {
		d.Description = &m.Description
	}
	if m.Vendor != "" {
		d.Vendor = &m.Vendor
	}
	// 图标 token 由 iconref 派生为可渲染地址；与定价目录同一套规则。
	if url := iconref.URL(iconref.BrowserBase, m.Icon); url != "" {
		d.IconURL = &url
	}
	tags := model.ActiveTags(model.DecodeTags(m.Tags), time.Now())
	if pm != nil {
		if pm.DisplayName != "" {
			d.Name = pm.DisplayName
		} else if d.Name == "" {
			d.Name = pm.ID
		}
		if pm.Description != "" {
			d.Description = &pm.Description
		}
		if pm.Vendor != "" {
			d.Vendor = &pm.Vendor
		}
		if pm.VendorName != "" {
			d.VendorName = &pm.VendorName
		}
		if pm.VendorColor != "" {
			d.VendorColor = &pm.VendorColor
		}
		if pm.IconURL != "" {
			d.IconURL = &pm.IconURL
		}
		if len(pm.Tags) > 0 {
			tags = pm.Tags
		}
	}
	if len(tags) > 0 {
		d.Tags = make([]modelcontract.TagElement, 0, len(tags))
		for _, t := range tags {
			label, color := t.Label, t.ColorHex
			d.Tags = append(d.Tags, modelcontract.TagElement{Label: label, ColorHex: &color})
		}
	}
	return d
}

func projectBilling(m model.Model) modelcontract.Billing {
	out := modelcontract.Billing{
		Currency: currencyOf(conf.SiteCurrency()),
		Scale:    1000000,
		Source:   "remote",
	}
	mode := billing.EffectiveModeFor(m.BillingMode, m.SpecPrices, m.Modality)
	if mode == "" {
		mode = model.BillingModeTokens
	}
	modality := strings.ToLower(strings.TrimSpace(m.Modality))
	if modality == "tts" || modality == "asr" || modality == "audiocaption" {
		modality = "audio"
	}
	switch mode {
	case model.BillingModeTokens:
		// 只有 chat 走 token 价；媒体模型若仍是 tokens，不猜成 LLM 价。
		if modality == "chat" {
			out.Llm = &modelcontract.BillingLlm{
				InputPerMillionMicros:        m.Prices.Input,
				OutputPerMillionMicros:       m.Prices.Output,
				CacheReadPerMillionMicros:    m.Prices.Cache,
				CacheWritePerMillionMicros:   m.Prices.CacheCreate,
				CacheWrite1HPerMillionMicros: m.Prices.CacheCreate1h,
				ImageInputPerMillionMicros:   m.Prices.Image,
				AudioInputPerMillionMicros:   m.Prices.Audio,
				AudioOutputPerMillionMicros:  m.Prices.AudioOutput,
			}
		}
	case model.BillingModeCall:
		switch modality {
		case "image":
			out.Image = &modelcontract.BillingImage{PerCallMicros: m.Prices.Call}
		case "video":
			out.Video = &modelcontract.BillingVideo{PerCallMicros: m.Prices.Call}
		case "audio":
			out.Audio = &modelcontract.Audio{TTSMode: ttsModePtr(modelcontract.PerCall), PerCallMicros: m.Prices.Call}
		case "music":
			out.Music = &modelcontract.BillingMusic{PerCallMicros: m.Prices.Call}
		}
	case model.BillingModeSpec:
		kind, _ := billing.EffectiveKindFor(m.SpecPrices, modality)
		sp := m.SpecPrices
		switch kind {
		case billing.SpecKindPerImage:
			out.Image = &modelcontract.BillingImage{
				PerImageMicros:         copyMicros(sp.TierPrice),
				RefImagePerCountMicros: sp.RefImagePrice,
				RefImageFreeCount:      sp.RefImageFree,
				PerCallMicros:          sp.PerTaskPrice,
				MaxN:                   sp.MaxN,
				ResolutionFixed:        stringPtr(sp.ResolutionFixed),
			}
		case billing.SpecKindPerVideo:
			out.Video = &modelcontract.BillingVideo{
				PerSecondMicros:           copyMicros(sp.SecondPrice),
				RefImagePerCountMicros:    sp.RefImagePrice,
				RefImageFreeCount:         sp.RefImageFree,
				RefAudioPerCountMicros:    sp.RefAudioPrice,
				PerCallMicros:             sp.PerTaskPrice,
				MaxSeconds:                sp.MaxSeconds,
				LongAfterSeconds:          sp.LongAfterSeconds,
				LongVideoMultiplierMicros: sp.LongVideoMultiplier,
				RefVideoPerCountMicros:    sp.RefVideoPrice,
				RefVideoPerSecondMicros:   copyMicros(sp.RefVideoSecondPrice),
			}
		case billing.SpecKindPerClip:
			out.Music = &modelcontract.BillingMusic{PerClipMicros: sp.PerClipPrice, MaxN: sp.MaxN}
		case billing.SpecKindPerSecond:
			out.Audio = &modelcontract.Audio{
				TTSMode:         ttsModePtr(modelcontract.PerSecond),
				PerSecondMicros: sp.PerSecondPrice,
				MinPriceMicros:  sp.MinPrice,
				MaxSeconds:      sp.MaxSeconds,
			}
		case billing.SpecKindPerTask:
			switch modality {
			case "image":
				out.Image = &modelcontract.BillingImage{PerCallMicros: sp.PerTaskPrice}
			case "video":
				out.Video = &modelcontract.BillingVideo{PerCallMicros: sp.PerTaskPrice}
			case "audio":
				out.Audio = &modelcontract.Audio{TTSMode: ttsModePtr(modelcontract.PerCall), PerCallMicros: sp.PerTaskPrice}
			case "music":
				out.Music = &modelcontract.BillingMusic{PerCallMicros: sp.PerTaskPrice}
			}
		}
	}
	return out
}

func currencyOf(code string) modelcontract.Currency {
	if strings.EqualFold(strings.TrimSpace(code), "USD") {
		return modelcontract.Usd
	}
	return modelcontract.Cny
}

func copyMicros(src map[string]int64) map[string]int64 {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]int64, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func ttsModePtr(v modelcontract.TTSMode) *modelcontract.TTSMode { return &v }

func stringPtr(v string) *string {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	return &v
}
