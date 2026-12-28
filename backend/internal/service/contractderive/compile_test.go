package contractderive

import (
	"encoding/json"
	"strings"
	"testing"

	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/modelcontract"
	"lingdong-api/internal/service/contract"
)

func paramByKey(params []modelcontract.ParamElement, key string) *modelcontract.ParamElement {
	for i := range params {
		if params[i].Key == key {
			return &params[i]
		}
	}
	return nil
}

func optionValues(param *modelcontract.ParamElement) []string {
	if param == nil {
		return nil
	}
	out := make([]string, 0, len(param.Options))
	for _, option := range param.Options {
		if option.Value == nil {
			continue
		}
		if option.Value.String != nil {
			out = append(out, *option.Value.String)
		} else if option.Value.Double != nil {
			out = append(out, jsonNumber(*option.Value.Double))
		}
	}
	return out
}

func jsonNumber(v float64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestCompileImageRules(t *testing.T) {
	rules := modelcap.Rules{
		Kind:            "image",
		ReferenceImages: &modelcap.RefImages{Max: 2},
		Image: &modelcap.ImageRules{
			Edit:    true,
			Async:   true,
			Tiers:   []modelcap.Option{{Value: "1K"}, {Value: "2K"}},
			Aspects: []modelcap.Option{{Value: "1:1"}, {Value: "16:9"}},
			Pixels: map[string]map[string]string{
				"1K": {"1:1": "1024x1024", "16:9": "1280x720"},
				"2K": {"1:1": "2048x2048", "16:9": "2560x1440"},
			},
			Counts: []int64{1, 2, 4},
		},
	}
	payload, issues := Compile(model.Model{ID: "img", Modality: "image"}, rules, nil, nil)
	if len(issues) != 0 {
		t.Fatalf("不应有 issue: %v", issues)
	}
	if !payloadHas(payload, modelcontract.ImageGenerate) || !payloadHas(payload, modelcontract.ImageEdit) {
		t.Fatalf("图片操作错误: %+v", payload.Operations)
	}
	size := paramByKey(payload.Params, "size")
	if got := optionValues(size); len(got) != 4 || got[0] != "1024x1024" {
		t.Fatalf("size 选项应为像素: %v", got)
	}
	if payload.Capabilities.Image == nil || len(payload.Capabilities.Image.Pixels) != 2 {
		t.Fatalf("像素矩阵未下发: %+v", payload.Capabilities.Image)
	}
	if got := optionValues(paramByKey(payload.Params, "n")); len(got) != 3 {
		t.Fatalf("张数选项错误: %v", got)
	}
	if payload.Limits.MaxRefImages == nil || *payload.Limits.MaxRefImages != 2 {
		t.Fatalf("参考图上限错误: %+v", payload.Limits)
	}
}

func TestCompileImageRejectsMissingCell(t *testing.T) {
	rules := modelcap.Rules{
		Kind: "image",
		Image: &modelcap.ImageRules{
			Tiers: []modelcap.Option{{Value: "1K"}}, Aspects: []modelcap.Option{{Value: "1:1"}},
			Pixels: map[string]map[string]string{"1K": {}}, Counts: []int64{1},
		},
	}
	_, issues := Compile(model.Model{ID: "img", Modality: "image"}, rules, nil, nil)
	if len(issues) == 0 {
		t.Fatal("缺格必须报错")
	}
}

func TestCompileVideoRules(t *testing.T) {
	rules := modelcap.Rules{
		Kind:            "video",
		ReferenceImages: &modelcap.RefImages{Max: 3},
		Video: &modelcap.VideoRules{
			Aspects:     []modelcap.Option{{Value: "16:9"}},
			Resolutions: []modelcap.Option{{Value: "720p"}, {Value: "1080p"}},
			DurationGroups: []modelcap.DurationGroup{
				{Durations: []int64{5}, Resolutions: []string{"720p"}},
				{Durations: []int64{10}, Resolutions: []string{"720p", "1080p"}},
			},
			Audio:          true,
			FirstLastFrame: true,
		},
	}
	payload, issues := Compile(model.Model{ID: "vid", Modality: "video"}, rules, nil, nil)
	if len(issues) != 0 {
		t.Fatalf("不应有 issue: %v", issues)
	}
	if !payloadHas(payload, modelcontract.VideoSubmit) {
		t.Fatalf("视频操作错误: %+v", payload.Operations)
	}
	if got := optionValues(paramByKey(payload.Params, "seconds")); len(got) != 2 {
		t.Fatalf("时长并集错误: %v", got)
	}
	if payload.Capabilities.Video == nil || len(payload.Capabilities.Video.DurationGroups) != 2 {
		t.Fatalf("时长组合未下发: %+v", payload.Capabilities.Video)
	}
	if paramByKey(payload.Params, "first_frame") == nil || paramByKey(payload.Params, "last_frame") == nil {
		t.Fatal("首尾帧参数应生成")
	}
}

func TestCompileVideoRefAudioDurationConstraints(t *testing.T) {
	minSec, maxSec, totalSec := 2.0, 15.0, 15.0
	rules := modelcap.Rules{
		Kind:            "video",
		ReferenceAudios: &modelcap.RefCount{Max: 3, MinSeconds: &minSec, MaxSeconds: &maxSec, MaxTotalSeconds: &totalSec},
		Video: &modelcap.VideoRules{
			Aspects:     []modelcap.Option{{Value: "16:9"}},
			Resolutions: []modelcap.Option{{Value: "720p"}},
			DurationGroups: []modelcap.DurationGroup{
				{Durations: []int64{5}, Resolutions: []string{"720p"}},
			},
		},
	}
	payload, issues := Compile(model.Model{ID: "vid", Modality: "video"}, rules, nil, nil)
	if len(issues) != 0 {
		t.Fatalf("不应有 issue: %v", issues)
	}
	ra := payload.Capabilities.ReferenceAudios
	if ra == nil || ra.Max == nil || *ra.Max != 3 ||
		ra.MinSeconds == nil || *ra.MinSeconds != 2 ||
		ra.MaxSeconds == nil || *ra.MaxSeconds != 15 ||
		ra.MaxTotalSeconds == nil || *ra.MaxTotalSeconds != 15 {
		t.Fatalf("参考音频时长约束未下发：%+v", ra)
	}

	badMin, badMax := 20.0, 15.0
	bad := rules
	bad.ReferenceAudios = &modelcap.RefCount{Max: 3, MinSeconds: &badMin, MaxSeconds: &badMax}
	if _, badIssues := Compile(model.Model{ID: "vid", Modality: "video"}, bad, nil, nil); len(badIssues) == 0 {
		t.Fatal("minSeconds > maxSeconds 应产生校验 issue")
	}
}

func TestCompileLlmReasoning(t *testing.T) {
	rules := modelcap.Rules{
		Kind: "llm",
		LLM: &modelcap.LlmRules{Reasoning: &modelcap.Reasoning{
			Levels: []string{"low", "high", "max"}, Default: "high", DefaultEnabled: true, AllowOff: true,
			Fields: map[string]map[string]any{
				"low":  {"reasoning_effort": "low"},
				"high": {"reasoning_effort": "high"},
				"max":  {"reasoning_effort": "max"},
				"off":  {"reasoning_effort": "none"},
			},
		}},
	}
	payload, issues := Compile(model.Model{ID: "deepseek-v4", Modality: "chat"}, rules, nil, nil)
	if len(issues) != 0 {
		t.Fatalf("不应有 issue: %v", issues)
	}
	effort := paramByKey(payload.Params, "reasoning_effort")
	if got := optionValues(effort); len(got) != 3 || got[1] != "high" {
		t.Fatalf("思考档位错误: %v", got)
	}
	if payload.Capabilities.Llm == nil || payload.Capabilities.Llm.Reasoning == nil {
		t.Fatal("公开契约必须下发思考档位")
	}
}

func TestApplyReasoningNearestAndOff(t *testing.T) {
	llm := &modelcap.LlmRules{Reasoning: &modelcap.Reasoning{
		Levels: []string{"low", "high", "max"}, Default: "high", DefaultEnabled: true, AllowOff: true,
		Fields: map[string]map[string]any{
			"low":  {"reasoning_effort": "low"},
			"high": {"reasoning_effort": "high"},
			"max":  {"reasoning_effort": "max"},
			"off":  {"reasoning_effort": "none"},
		},
	}}
	body := map[string]json.RawMessage{
		"reasoning_enabled": json.RawMessage(`true`),
		"reasoning_effort":  json.RawMessage(`"medium"`),
	}
	applyReasoning(body, llm)
	if _, ok := body["reasoning_enabled"]; ok {
		t.Fatal("平台参数必须剥离")
	}
	var effort string
	_ = json.Unmarshal(body["reasoning_effort"], &effort)
	if effort != "low" {
		t.Fatalf("medium 应回退到较弱的 low，实际 %q", effort)
	}

	off := map[string]json.RawMessage{"reasoning_enabled": json.RawMessage(`false`)}
	applyReasoning(off, llm)
	_ = json.Unmarshal(off["reasoning_effort"], &effort)
	if effort != "none" {
		t.Fatalf("关闭应注入 none，实际 %q", effort)
	}
}

func TestApplyReasoningForcedModelIgnoresOff(t *testing.T) {
	llm := &modelcap.LlmRules{Reasoning: &modelcap.Reasoning{
		Levels: []string{"high", "max"}, Default: "high", DefaultEnabled: true, AllowOff: false,
		Fields: map[string]map[string]any{
			"high": {"thinking": map[string]any{"type": "enabled"}, "reasoning_effort": "high"},
			"max":  {"thinking": map[string]any{"type": "enabled"}, "reasoning_effort": "max"},
		},
	}}
	body := map[string]json.RawMessage{
		"reasoning_enabled": json.RawMessage(`false`),
		"reasoning_effort":  json.RawMessage(`"max"`),
	}
	applyReasoning(body, llm)
	var effort string
	_ = json.Unmarshal(body["reasoning_effort"], &effort)
	if effort != "max" {
		t.Fatalf("强制思考模型不应关闭，应注入 max，实际 %q", effort)
	}
	var thinking struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(body["thinking"], &thinking)
	if thinking.Type != "enabled" {
		t.Fatalf("强制思考模型应注入 thinking.type=enabled，实际 %q", thinking.Type)
	}
}

func TestValidateLlmReasoningMissingFields(t *testing.T) {
	rules := modelcap.Rules{
		Kind: "llm",
		LLM: &modelcap.LlmRules{Reasoning: &modelcap.Reasoning{
			Levels: []string{"low", "high"}, Default: "high", DefaultEnabled: true, AllowOff: true,
			Fields: map[string]map[string]any{"high": {"reasoning_effort": "high"}},
		}},
	}
	_, issues := Compile(model.Model{ID: "missing-fields", Modality: "chat"}, rules, nil, nil)
	if len(issues) < 2 {
		t.Fatalf("缺字段应报 issue，实际 %+v", issues)
	}
}

func TestApplyReasoningNoneMeansOffWhenAllowed(t *testing.T) {
	llm := &modelcap.LlmRules{Reasoning: &modelcap.Reasoning{
		Levels: []string{"high", "max"}, Default: "high", DefaultEnabled: true, AllowOff: true,
		Fields: map[string]map[string]any{
			"high": {"reasoning_effort": "high"},
			"max":  {"reasoning_effort": "max"},
			"off":  {"reasoning_effort": "none"},
		},
	}}
	body := map[string]json.RawMessage{
		"reasoning_enabled": json.RawMessage(`true`),
		"reasoning_effort":  json.RawMessage(`"none"`),
	}
	applyReasoning(body, llm)
	var effort string
	_ = json.Unmarshal(body["reasoning_effort"], &effort)
	if effort != "none" {
		t.Fatalf("effort=none 应按关闭处理，实际 %q", effort)
	}
}

func TestApplyReasoningNoneForcedUsesDefault(t *testing.T) {
	llm := &modelcap.LlmRules{Reasoning: &modelcap.Reasoning{
		Levels: []string{"low", "high"}, Default: "high", DefaultEnabled: true, AllowOff: false,
		Fields: map[string]map[string]any{
			"low":  {"reasoning_effort": "low"},
			"high": {"reasoning_effort": "high"},
		},
	}}
	body := map[string]json.RawMessage{"reasoning_effort": json.RawMessage(`"none"`)}
	applyReasoning(body, llm)
	var effort string
	_ = json.Unmarshal(body["reasoning_effort"], &effort)
	if effort != "high" {
		t.Fatalf("不可关闭模型 effort=none 应回落默认档 high，实际 %q", effort)
	}
}

func TestInjectReasoningBodyPreserveClient(t *testing.T) {
	raw := []byte(`{"model":"m","reasoning_effort":"low","reasoning_enabled":true}`)
	kept := injectReasoningBody(raw, nil, true)
	if string(kept) != string(raw) {
		t.Fatalf("无规则且 preserveClient 时应保留客户端参数，实际 %s", kept)
	}
	stripped := injectReasoningBody(raw, nil, false)
	if strings.Contains(string(stripped), "reasoning_enabled") || strings.Contains(string(stripped), "reasoning_effort") {
		t.Fatalf("平台模式必须剥离思考参数，实际 %s", stripped)
	}
	if !strings.Contains(string(stripped), `"model":"m"`) {
		t.Fatalf("其余字段应保留，实际 %s", stripped)
	}
	off := stripPlatformReasoning([]byte(`{"model":"m","reasoning_enabled":true,"reasoning_effort":"none"}`))
	if strings.Contains(string(off), "reasoning_enabled") || strings.Contains(string(off), "reasoning_effort") {
		t.Fatalf("stripPlatformReasoning 应剥离平台参数，实际 %s", off)
	}
}

func TestValidateReasoningBudget(t *testing.T) {
	rules := modelcap.Rules{
		Kind: "llm",
		LLM: &modelcap.LlmRules{Reasoning: &modelcap.Reasoning{
			Levels: []string{"high"}, Default: "high", DefaultEnabled: true, AllowOff: true,
			Fields: map[string]map[string]any{
				"high": {"thinking": map[string]any{"type": "enabled", "budget_tokens": float64(8192)}},
				"off":  {"thinking": map[string]any{"type": "disabled"}},
			},
		}},
	}
	_, issues := Compile(model.Model{ID: "claude-old", Modality: "chat", MaxOutputTokens: 4096}, rules, nil, nil)
	if len(issues) == 0 {
		t.Fatal("budget_tokens >= max_tokens 应报 issue")
	}
	_, okIssues := Compile(model.Model{ID: "claude-old", Modality: "chat", MaxOutputTokens: 16384}, rules, nil, nil)
	if len(okIssues) != 0 {
		t.Fatalf("budget_tokens < max_tokens 不应报 issue：%+v", okIssues)
	}
}

func TestCompileTtsRules(t *testing.T) {
	rules := modelcap.Rules{Kind: "tts", TTS: &modelcap.TtsRules{
		Voices:     []modelcap.VoiceOption{{Value: "alloy"}, {Value: "nova"}},
		Formats:    []modelcap.Option{{Value: "mp3"}, {Value: "opus"}},
		SpeedRange: &modelcap.SpeedRange{Min: 0.5, Max: 2},
	}}
	payload, issues := Compile(model.Model{ID: "tts", Modality: "tts"}, rules, nil, nil)
	if len(issues) != 0 {
		t.Fatalf("不应有 issue: %v", issues)
	}
	if got := optionValues(paramByKey(payload.Params, "voice")); len(got) != 2 {
		t.Fatalf("音色错误: %v", got)
	}
	if payload.Capabilities.TTS == nil || payload.Capabilities.TTS.SpeedRange == nil {
		t.Fatal("语速区间未下发")
	}
}

func TestCompileTtsReferenceAudioFromSpec(t *testing.T) {
	rules := modelcap.Rules{Kind: "tts", TTS: &modelcap.TtsRules{
		Formats: []modelcap.Option{{Value: "mp3"}, {Value: "wav"}},
	}}
	facts := []BindingFacts{{
		RequestFields: []RequestField{
			{Name: "reference_audio", Type: "url", Required: true, Desc: "参考音频地址"},
			{Name: "emo_control_method", Type: "string", Desc: "情绪控制方式"},
		},
	}}
	payload, issues := Compile(model.Model{ID: "tts-ref", Modality: "audio"}, rules, nil, facts)
	if len(issues) != 0 {
		t.Fatalf("参考音频规格不应有 issue: %v", issues)
	}
	ref := paramByKey(payload.Params, "reference_audio")
	if ref == nil {
		t.Fatal("reference_audio 未进入契约")
	}
	if ref.Format == nil || *ref.Format != modelcontract.AudioURL {
		t.Fatalf("reference_audio format = %v, want audio_url", ref.Format)
	}
	if ref.Required == nil || !*ref.Required {
		t.Fatal("reference_audio 必填标记未带入")
	}
	if paramByKey(payload.Params, "emo_control_method") == nil {
		t.Fatal("emo_control_method 未进入契约")
	}
}

func TestCompileMusicRoles(t *testing.T) {
	no := false
	cases := []struct {
		name     string
		music    *modelcap.MusicRules
		musicOp  bool
		lyricsOp bool
	}{
		{
			name:    "generate-only",
			music:   &modelcap.MusicRules{Generate: boolPtr(true), CustomMode: true, Instrumental: true},
			musicOp: true,
		},
		{
			name:     "lyrics-only",
			music:    &modelcap.MusicRules{Generate: &no, Lyrics: true},
			lyricsOp: true,
		},
		{
			name:     "both",
			music:    &modelcap.MusicRules{Generate: boolPtr(true), Lyrics: true, CustomMode: true},
			musicOp:  true,
			lyricsOp: true,
		},
		{
			name:    "legacy-missing-generate",
			music:   &modelcap.MusicRules{Lyrics: true, CustomMode: true},
			musicOp: true,
			// 旧行 generate 缺失：lyrics 旧语义同时保留作曲参数
			lyricsOp: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload, issues := Compile(model.Model{ID: "music", Modality: "music"},
				modelcap.Rules{Kind: "music", Music: tc.music}, nil, nil)
			if len(issues) != 0 {
				t.Fatalf("不应有 issue: %v", issues)
			}
			if payloadHas(payload, modelcontract.MusicGenerate) != tc.musicOp {
				t.Fatalf("music.generate 期望 %v，实际 %+v", tc.musicOp, payload.Operations)
			}
			if payloadHas(payload, modelcontract.LyricsGenerate) != tc.lyricsOp {
				t.Fatalf("lyrics.generate 期望 %v，实际 %+v", tc.lyricsOp, payload.Operations)
			}
			if tc.lyricsOp && !tc.musicOp {
				if paramByKey(payload.Params, "title") != nil ||
					paramByKey(payload.Params, "instrumental") != nil ||
					paramByKey(payload.Params, "custom_mode") != nil {
					t.Fatalf("写词模型不应带作曲参数: %+v", payload.Params)
				}
			}
		})
	}
}

func TestCompileMusicRejectsEmptyRole(t *testing.T) {
	no := false
	_, issues := Compile(model.Model{ID: "music", Modality: "music"},
		modelcap.Rules{Kind: "music", Music: &modelcap.MusicRules{Generate: &no}}, nil, nil)
	if len(issues) == 0 {
		t.Fatal("既不可作曲也不可写词必须报错")
	}
}

func payloadHas(payload contract.Payload, shape modelcontract.ShapeID) bool {
	for _, op := range payload.Operations {
		if op.Shape == shape {
			return true
		}
	}
	return false
}
