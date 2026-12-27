package relay

import (
	"context"
	"errors"
	"strings"

	"gorm.io/gorm"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
)

// VoiceCreateRequest 是音色设计/复刻的统一入参（厂商差异由适配器翻译）。
type VoiceCreateRequest struct {
	Kind                      string // design | clone
	UpstreamModel             string
	Prefix                    string
	Name                      string
	Prompt                    string
	PreviewText               string
	LanguageHints             []string
	SampleRate                int
	PreviewFormat             string
	AudioURL                  string
	AudioBytes                []byte
	AudioMime                 string
	AudioFormat               string
	MaxPromptAudioLength      float64
	EnablePreprocess          *bool
	EnableVolumeNormalization *bool
}

// VoiceResult 是音色设计/复刻/查询的统一结果。
type VoiceResult struct {
	VoiceID            string
	Status             string // processing | ready | failed
	ErrorCode          string
	PreviewAudio       []byte
	PreviewContentType string
	RawStatus          string
}

// VoiceAdapter 是音色资源能力的可选适配器接口（对 Adapter 只增不改）。
type VoiceAdapter interface {
	CreateVoice(ctx context.Context, cfg *ChannelConfig, req *VoiceCreateRequest) (*VoiceResult, error)
	QueryVoice(ctx context.Context, cfg *ChannelConfig, upstreamVoiceID, upstreamModel string) (*VoiceResult, error)
	UpdateVoice(ctx context.Context, cfg *ChannelConfig, upstreamVoiceID, upstreamModel string, req *VoiceCreateRequest) (*VoiceResult, error)
	DeleteVoice(ctx context.Context, cfg *ChannelConfig, upstreamVoiceID, upstreamModel string) error
}

// GetVoiceAdapter 取适配器的音色资源能力（未注册或未实现返回 false）。
func GetVoiceAdapter(adapterID string) (VoiceAdapter, bool) {
	a, ok := GetAdapter(adapterID)
	if !ok {
		return nil, false
	}
	v, ok := a.(VoiceAdapter)
	return v, ok
}

// VoiceRef 是平台音色解析结果：relay 只消费，不重复判定归属与状态。
type VoiceRef struct {
	ID              string
	UserID          uint64
	ModelID         string
	Status          string
	ChannelID       uint64
	AdapterID       string
	UpstreamVoiceID string
	UpstreamModel   string
}

// AudioVoiceResolver 由 service/voice 注入，避免 relay ↔ service/voice 循环依赖。
type AudioVoiceResolver interface {
	// ResolveForTTS 解析平台音色；非平台音色返回 (nil, nil)。
	ResolveForTTS(ctx context.Context, userID uint64, modelID, voice string) (*VoiceRef, error)
}

var audioVoiceResolver AudioVoiceResolver

// SetAudioVoiceResolver 注入平台音色解析器（传 nil 关闭）。
func SetAudioVoiceResolver(r AudioVoiceResolver) { audioVoiceResolver = r }

// ResolvePlatformVoice 解析平台音色：ldv_ 前缀或本人音色表命中视为平台音色，其余按系统音色透传。
func ResolvePlatformVoice(ctx context.Context, userID uint64, modelID, voice string) (*VoiceRef, error) {
	voice = strings.TrimSpace(voice)
	if voice == "" {
		return nil, nil
	}
	if audioVoiceResolver == nil {
		if strings.HasPrefix(voice, "ldv_") {
			return nil, errs.VoiceNotFound
		}
		return nil, nil
	}
	return audioVoiceResolver.ResolveForTTS(ctx, userID, modelID, voice)
}

// SelectCandidateForVoice 按音色记录锁定唯一候选（绕过分组过滤与加权随机）。
//
// 音色天然绑定创建它的渠道账号与上游模型，回退到其他渠道会串账号/串模型。
// 返回 (nil, nil) 表示所属渠道/绑定不可用。
func SelectCandidateForVoice(modelID string, voice *VoiceRef) (*Candidate, error) {
	if voice == nil {
		return nil, nil
	}
	var binding model.ModelBinding
	err := db.DB.Where("model_id = ? AND channel_id = ? AND enabled = ?", modelID, voice.ChannelID, true).
		First(&binding).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	var ch model.Channel
	err = db.DB.Where("id = ? AND status = ?", voice.ChannelID, 1).First(&ch).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	adapterID := model.EffectiveAdapterID(binding.AdapterID, ch.AdapterID)
	upstream := binding.UpstreamModel
	if upstream == "" {
		upstream = modelID
	}
	if adapterID != voice.AdapterID || upstream != voice.UpstreamModel {
		return nil, nil
	}
	return &Candidate{
		Channel: &ch, AdapterID: adapterID, UpstreamModel: upstream,
		Weight: binding.Weight, Priority: binding.Priority,
	}, nil
}
