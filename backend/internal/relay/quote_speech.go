package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/service/billing"
	"lingdong-api/internal/service/pricing"
)

// SpeechQuote 是同步 TTS 报价结果（供画布统一任务内核冻结计费使用）。
type SpeechQuote struct {
	AmountMicro int64
	Snapshot    billing.Snapshot
	Modality    string
}

// QuoteSpeech 按 /v1/audio/speech 同一套定价口径估算 TTS 预扣金额。
//
// 与同步网关 relayRequest 共用 prepareAudioSpeechInput / buildSnapshot /
// estimateTokens / specUsageOf / billing.Estimate / SelectCandidates，
// 避免画布统一任务侧另写一份计费公式。
func QuoteSpeech(modelID string, body []byte, group string) (*SpeechQuote, error) {
	return QuoteSpeechForUser(modelID, body, group, 0)
}

// QuoteSpeechForUser 在 QuoteSpeech 基础上校验平台自定义音色归属与路由可用性。
func QuoteSpeechForUser(modelID string, body []byte, group string, userID uint64) (*SpeechQuote, error) {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		return nil, errors.New("缺少模型标识")
	}
	cat, err := pricing.Get()
	if err != nil {
		return nil, err
	}
	item := findModel(cat, modelID)
	if item == nil || !item.Enabled {
		return nil, fmt.Errorf("模型 %s 不存在或已停用", modelID)
	}
	kind := kindAudioSpeech
	if !modalityAllows(item, kind) {
		return nil, fmt.Errorf("模型 %s 不支持语音合成端点", modelID)
	}
	if billingModeOf(item) == model.BillingModeTokens && !tokenBillable(kind) {
		return nil, errors.New("模型计费模式未配置为按量计费")
	}
	audioIn, err := prepareAudioSpeechInput(body, body, "application/json", modelID)
	if err != nil {
		var ce *CallerParamError
		if errors.As(err, &ce) {
			return nil, errors.New(ce.Msg)
		}
		return nil, err
	}
	wireBody := audioIn.jsonBody()
	var head relayHead
	if err := json.Unmarshal(wireBody, &head); err != nil {
		return nil, errors.New("语音请求体不是合法 JSON 对象")
	}
	// 画布在报价阶段就校验平台音色：避免任务已建/已冻结后才在派发期失败。
	var platformVoice *VoiceRef
	if voiceName, ok := audioIn.fields["voice"].(string); ok && strings.TrimSpace(voiceName) != "" {
		ref, verr := ResolvePlatformVoice(context.Background(), userID, modelID, voiceName)
		if verr != nil {
			return nil, verr
		}
		platformVoice = ref
		// 非平台音色按模型规则校验系统音色归属，与同步网关共用同一套判断。
		if platformVoice == nil {
			if def, bad := validateTTSVoice(loadModelRules(modelID), voiceName); bad {
				return nil, def
			}
		}
	}
	group = strings.TrimSpace(group)
	if group == "" {
		group = "default"
	}
	snap := buildSnapshot(item, groupDiscount(cat, group))
	promptEst, completionEst := estimateTokens(head, kind, item.MaxOutputTokens)
	specUsage := specUsageOf(kind, head, billing.ImageSize{}, imageMaxN(snap.SpecPrice), imageCapsOf(head.Model))
	amount, perr := billing.Estimate(snap, promptEst, completionEst, specUsage)
	if perr != nil {
		return nil, fmt.Errorf("语音计费估算失败：%w", perr)
	}
	if platformVoice != nil {
		cand, cerr := SelectCandidateForVoice(modelID, platformVoice)
		if cerr != nil {
			return nil, cerr
		}
		if cand == nil {
			return nil, errs.VoiceUnavailable
		}
	} else {
		candidates, err := SelectCandidates(modelID, group)
		if err != nil {
			return nil, err
		}
		if len(candidates) == 0 {
			return nil, fmt.Errorf("模型 %s 当前没有可用渠道", modelID)
		}
	}
	modality := item.Modality
	if modality == "" {
		modality = endpointModality(kind)
	}
	return &SpeechQuote{AmountMicro: amount, Snapshot: snap, Modality: modality}, nil
}
