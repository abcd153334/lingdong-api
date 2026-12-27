// Package voice 是平台统一的音色资源服务（设计 / 复刻 / 查询 / 更新 / 删除 / 预览）。
//
// 归属判定、状态机、配额、路由亲和与预览音频存储都收敛在这里；
// relay 只通过 AudioVoiceResolver 消费解析结果，不直接读表。
package voice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/ulid"
	"lingdong-api/internal/relay"
	"lingdong-api/internal/service/storage"
)

const (
	StatusProcessing = "processing"
	StatusReady      = "ready"
	StatusFailed     = "failed"
	StatusDeleting   = "deleting"

	TypeDesign = "design"
	TypeClone  = "clone"

	// maxVoicesPerUser 是首期用户音色配额（上游账号共享 1000 上限，需防单用户耗尽）。
	maxVoicesPerUser = 50
	// processingTimeout 是上游音色部署超时阈值：超时置 failed，避免永久占用配额。
	processingTimeout = 30 * time.Minute
	// syncStaleAfter 是查询时触发上游状态刷新的节流间隔。
	syncStaleAfter = 3 * time.Second
)

// View 是对外音色对象（不暴露任何渠道/上游拓扑字段）。
type View struct {
	ID               string `json:"id"`
	Object           string `json:"object"`
	Model            string `json:"model"`
	Type             string `json:"type"`
	Name             string `json:"name"`
	Status           string `json:"status"`
	Language         string `json:"language,omitempty"`
	ErrorCode        string `json:"error_code,omitempty"`
	PreviewAvailable bool   `json:"preview_available"`
	PreviewURL       string `json:"preview_url,omitempty"`
	CreatedAt        int64  `json:"created_at"`
	UpdatedAt        int64  `json:"updated_at"`
}

func viewOf(rec *model.AudioVoice) View {
	v := View{
		ID:        rec.ID,
		Object:    "audio.voice",
		Model:     rec.ModelID,
		Type:      rec.Type,
		Name:      rec.Name,
		Status:    rec.Status,
		Language:  rec.Language,
		ErrorCode: rec.ErrorCode,
		CreatedAt: rec.CreatedAt.Unix(),
		UpdatedAt: rec.UpdatedAt.Unix(),
	}
	if rec.PreviewKey != "" {
		v.PreviewAvailable = true
		v.PreviewURL = "/v1/audio/voices/" + rec.ID + "/preview"
	}
	return v
}

func newVoiceID() string { return "ldv_" + ulid.New() }

// upstreamPrefix 从平台音色 ID 派生上游 prefix（仅字母数字、长度 ≤ 10）。
func upstreamPrefix(id string) string {
	raw := strings.ToLower(strings.TrimPrefix(id, "ldv_"))
	var b strings.Builder
	b.WriteByte('v')
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			if b.Len() >= 9 {
				break
			}
		}
	}
	for b.Len() < 9 {
		b.WriteByte('0')
	}
	return b.String()
}

func loadRules(modelID string) (modelcap.Rules, error) {
	var row model.ModelCapabilityConfig
	err := db.DB.Where("model_id = ?", modelID).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return modelcap.Rules{}, nil
	}
	if err != nil {
		return modelcap.Rules{}, err
	}
	var rules modelcap.Rules
	if len(row.Rules) > 0 {
		if err := json.Unmarshal(row.Rules, &rules); err != nil {
			return modelcap.Rules{}, err
		}
	}
	return rules, nil
}

func requireModelEnabled(modelID string) error {
	var m model.Model
	if err := db.DB.First(&m, "id = ?", modelID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return errs.ModelNotFound
		}
		return err
	}
	if !m.Enabled {
		return errs.ModelNotFound
	}
	return nil
}

// pickVoiceCandidate 选一个实现了 VoiceAdapter 的可用渠道（创建/更新音色用）。
func pickVoiceCandidate(modelID string) (*relay.Candidate, error) {
	cands, err := relay.SelectCandidatesForAdmin(modelID)
	if err != nil {
		return nil, err
	}
	for i := range cands {
		if _, ok := relay.GetVoiceAdapter(cands[i].AdapterID); ok {
			return &cands[i], nil
		}
	}
	return nil, errs.VoiceUnavailable
}

func adapterForCandidate(cand *relay.Candidate) (relay.VoiceAdapter, *relay.ChannelConfig, error) {
	if cand == nil || cand.Channel == nil {
		return nil, nil, errs.VoiceUnavailable
	}
	va, ok := relay.GetVoiceAdapter(cand.AdapterID)
	if !ok {
		return nil, nil, errs.VoiceUnavailable
	}
	ref, err := relay.PickKey(cand.Channel, nil)
	if err != nil {
		return nil, nil, errs.VoiceUnavailable
	}
	return va, relay.ChannelConfigFor(cand.Channel, ref.Key), nil
}

func mapUpstreamStatus(status string) string {
	switch strings.ToUpper(strings.TrimSpace(status)) {
	case "OK", "READY", "SUCCESS", "ACTIVE":
		return StatusReady
	case "DEPLOYING", "PROCESSING", "PENDING", "RUNNING":
		return StatusProcessing
	case "UNDEPLOYED", "FAILED", "ERROR", "REJECTED":
		return StatusFailed
	case "":
		return StatusProcessing
	default:
		return StatusProcessing
	}
}

func countUserVoices(userID uint64) (int64, error) {
	var n int64
	err := db.DB.Model(&model.AudioVoice{}).
		Where("user_id = ? AND status <> ?", userID, StatusDeleting).
		Count(&n).Error
	return n, err
}

func checkQuota(userID uint64) error {
	n, err := countUserVoices(userID)
	if err != nil {
		return err
	}
	if n >= maxVoicesPerUser {
		return errs.VoiceLimitExceeded
	}
	return nil
}

func previewContentType(format string, fallback string) string {
	if strings.TrimSpace(fallback) != "" {
		return fallback
	}
	switch strings.ToLower(strings.TrimPrefix(strings.TrimSpace(format), ".")) {
	case "mp3":
		return "audio/mpeg"
	case "wav":
		return "audio/wav"
	case "pcm":
		return "audio/pcm"
	case "opus":
		return "audio/opus"
	case "m4a":
		return "audio/mp4"
	case "ogg":
		return "audio/ogg"
	}
	return "application/octet-stream"
}

func storePreview(ctx context.Context, rec *model.AudioVoice, data []byte, contentType string) {
	if len(data) == 0 {
		return
	}
	key := "audio-voices/" + rec.ID + "/preview"
	ref, err := storage.PutActive(ctx, key, bytes.NewReader(data), int64(len(data)), contentType)
	if err != nil {
		logger.L().Warn("音色预览音频存储失败", zap.String("voice_id", rec.ID), zap.Error(err))
		return
	}
	rec.PreviewBackend = ref.Backend
	rec.PreviewBucket = ref.Bucket
	rec.PreviewKey = ref.Key
	rec.PreviewContentType = contentType
	rec.PreviewSize = int64(len(data))
}

func deletePreviewObject(ctx context.Context, rec *model.AudioVoice) {
	if rec == nil || rec.PreviewKey == "" {
		return
	}
	ref := storage.Ref{Backend: rec.PreviewBackend, Bucket: rec.PreviewBucket, Key: rec.PreviewKey}
	if _, err := storage.DeleteRefVerified(ctx, ref); err != nil {
		logger.L().Warn("音色预览音频删除失败", zap.String("voice_id", rec.ID), zap.Error(err))
	}
}

func paramsJSON(m map[string]any) model.JSON {
	raw, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	return model.JSON(raw)
}

// validateVoiceText 校验文本字段为合法 UTF-8：multipart 表单可能带本地编码字节，
// 不拦会在写库时变成 500；在这里统一按参数错误返回 400。
func validateVoiceText(fields ...string) error {
	for _, s := range fields {
		if !utf8.ValidString(s) {
			return errs.InvalidParam.WithMessage("文本字段不是合法的 UTF-8 编码")
		}
	}
	return nil
}

// voiceUpstreamError 统一处理音色上游错误：保留内部日志，对外按 4xx/429/其它分类。
func voiceUpstreamError(op, voiceID string, err error, fallback errs.Def) error {
	if err == nil {
		return fallback
	}
	logger.L().Warn("音色上游操作失败",
		zap.String("op", op), zap.String("voice_id", voiceID), zap.Error(err))
	switch relay.StatusOf(err) {
	case 400, 413, 422:
		return errs.InvalidParam.WithMessage("音色参数不符合模型要求，请检查参考音频时长、格式或描述内容")
	case 429:
		return errs.RateLimited
	default:
		return fallback
	}
}

// resolver 实现 relay.AudioVoiceResolver。
type resolver struct{}

func (resolver) ResolveForTTS(ctx context.Context, userID uint64, modelID, voiceID string) (*relay.VoiceRef, error) {
	voiceID = strings.TrimSpace(voiceID)
	// 系统音色不是平台音色：直接放行，避免每次 TTS 都查一次库（并打 record not found 噪音）。
	if !strings.HasPrefix(voiceID, "ldv_") {
		return nil, nil
	}
	var rec model.AudioVoice
	err := db.DB.WithContext(ctx).Where("id = ?", voiceID).First(&rec).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errs.VoiceNotFound
		}
		return nil, err
	}
	if rec.UserID != userID {
		return nil, errs.VoiceNotFound
	}
	if rec.Status != StatusReady {
		return nil, errs.VoiceNotReady
	}
	if rec.ModelID != modelID {
		return nil, errs.VoiceModelMismatch
	}
	return &relay.VoiceRef{
		ID:              rec.ID,
		UserID:          rec.UserID,
		ModelID:         rec.ModelID,
		Status:          rec.Status,
		ChannelID:       rec.ChannelID,
		AdapterID:       rec.AdapterID,
		UpstreamVoiceID: rec.UpstreamVoiceID,
		UpstreamModel:   rec.UpstreamModel,
	}, nil
}

func init() {
	relay.SetAudioVoiceResolver(resolver{})
}
