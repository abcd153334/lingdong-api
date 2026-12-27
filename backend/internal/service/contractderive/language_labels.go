package contractderive

import (
	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/modelfield"
)

// NormalizeLanguageLabels 用语种目录统一规则里的语种中文标签。
//
// 规则级语种字段（TTS/设计/复刻/ASR）使用规范中文名覆盖已知代码；
// 音色自带语种仅在缺少标签（或标签退化为代码）时补全，避免覆盖音色目录既有元数据。
func NormalizeLanguageLabels(rules modelcap.Rules) modelcap.Rules {
	if rules.TTS != nil {
		tts := *rules.TTS
		tts.Languages = normalizeLanguageOptions(tts.Languages)
		if tts.VoiceDesign != nil {
			design := *tts.VoiceDesign
			design.Languages = normalizeLanguageOptions(design.Languages)
			tts.VoiceDesign = &design
		}
		if tts.VoiceClone != nil {
			clone := *tts.VoiceClone
			clone.Languages = normalizeLanguageOptions(clone.Languages)
			tts.VoiceClone = &clone
		}
		if len(tts.Voices) > 0 {
			voices := make([]modelcap.VoiceOption, len(tts.Voices))
			copy(voices, tts.Voices)
			for i := range voices {
				voices[i].Languages = fillMissingLanguageLabels(voices[i].Languages)
			}
			tts.Voices = voices
		}
		rules.TTS = &tts
	}
	if rules.ASR != nil {
		asr := *rules.ASR
		asr.Languages = normalizeLanguageOptions(asr.Languages)
		rules.ASR = &asr
	}
	return rules
}

func normalizeLanguageOptions(options []modelcap.Option) []modelcap.Option {
	if len(options) == 0 {
		return options
	}
	out := make([]modelcap.Option, len(options))
	copy(out, options)
	for i := range out {
		if label := modelfield.LanguageLabel(out[i].Value); label != "" {
			out[i].Label = label
		}
	}
	return out
}

func fillMissingLanguageLabels(options []modelcap.Option) []modelcap.Option {
	if len(options) == 0 {
		return options
	}
	out := make([]modelcap.Option, len(options))
	copy(out, options)
	for i := range out {
		if out[i].Label != "" && out[i].Label != out[i].Value {
			continue
		}
		if label := modelfield.LanguageLabel(out[i].Value); label != "" {
			out[i].Label = label
		}
	}
	return out
}
