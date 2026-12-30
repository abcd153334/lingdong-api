package voice

import (
	"context"
	"errors"
	"io"
	"net/url"
	"strings"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/relay"
	"lingdong-api/internal/service/storage"
)

// Get 返回单个音色；非终态时按节流刷新上游状态。
func Get(ctx context.Context, userID uint64, id string) (*View, error) {
	rec, err := loadOwned(ctx, userID, id)
	if err != nil {
		return nil, err
	}
	if rec.Status == StatusProcessing && (rec.LastSyncedAt == nil || time.Since(*rec.LastSyncedAt) >= syncStaleAfter) {
		syncVoice(ctx, rec)
	}
	v := viewOf(rec)
	return &v, nil
}

// ListFilter 是音色列表过滤条件。
type ListFilter struct {
	UserID  uint64
	ModelID string
	Type    string
	Status  string
	Limit   int
	Offset  int
}

// List 返回当前用户的音色列表（分页）。
func List(ctx context.Context, f ListFilter) ([]View, int64, error) {
	q := db.DB.WithContext(ctx).Model(&model.AudioVoice{}).Where("user_id = ?", f.UserID)
	if strings.TrimSpace(f.ModelID) != "" {
		q = q.Where("model_id = ?", strings.TrimSpace(f.ModelID))
	}
	if strings.TrimSpace(f.Type) != "" {
		q = q.Where("type = ?", strings.TrimSpace(f.Type))
	}
	if strings.TrimSpace(f.Status) != "" {
		q = q.Where("status = ?", strings.TrimSpace(f.Status))
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	var rows []model.AudioVoice
	if err := q.Order("created_at DESC, id DESC").Limit(limit).Offset(f.Offset).Find(&rows).Error; err != nil {
		return nil, 0, err
	}
	out := make([]View, 0, len(rows))
	for i := range rows {
		out = append(out, viewOf(&rows[i]))
	}
	return out, total, nil
}

// Update 更新复刻音色的参考音频（仅 JSON 公网地址）。
func Update(ctx context.Context, userID uint64, id, audioURL string) (*View, error) {
	rec, err := loadOwned(ctx, userID, id)
	if err != nil {
		return nil, err
	}
	if rec.Type != TypeClone {
		return nil, errs.VoiceOperationUnsupported
	}
	rules, err := loadRules(rec.ModelID)
	if err != nil {
		return nil, err
	}
	if rules.TTS == nil || rules.TTS.VoiceClone == nil || !rules.TTS.VoiceClone.Enabled || !rules.TTS.VoiceClone.Update {
		return nil, errs.VoiceOperationUnsupported
	}
	audioURL = strings.TrimSpace(audioURL)
	if err := validateVoiceText(audioURL); err != nil {
		return nil, err
	}
	if audioURL == "" {
		return nil, errs.InvalidParam.WithMessage("缺少 audio（公网音频地址）")
	}
	u, perr := url.Parse(audioURL)
	if perr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errs.InvalidParam.WithMessage("audio 必须是公网 http(s) 地址")
	}
	cand, cerr := candidateForVoice(rec)
	if cerr != nil {
		return nil, cerr
	}
	if cand == nil {
		return nil, errs.VoiceUnavailable
	}
	va, cfg, err := adapterForCandidate(cand)
	if err != nil {
		return nil, err
	}
	res, err := va.UpdateVoice(ctx, cfg, rec.UpstreamVoiceID, rec.UpstreamModel, &relay.VoiceCreateRequest{
		Kind:          TypeClone,
		UpstreamModel: rec.UpstreamModel,
		AudioURL:      audioURL,
	})
	if err != nil {
		return nil, voiceUpstreamError("update_voice", rec.ID, err, errs.VoiceCreateFailed)
	}
	if res == nil {
		return nil, errs.VoiceCreateFailed
	}
	rec.Status = mapUpstreamStatus(res.Status)
	rec.ErrorCode = res.ErrorCode
	rec.UpdatedAt = time.Now().UTC()
	rec.LastSyncedAt = nil
	if err := db.DB.WithContext(ctx).Model(rec).Updates(map[string]any{
		"status": rec.Status, "error_code": rec.ErrorCode,
		"updated_at": rec.UpdatedAt, "last_synced_at": nil,
	}).Error; err != nil {
		return nil, err
	}
	v := viewOf(rec)
	return &v, nil
}

// Delete 删除音色：上游删除成功后硬删行与预览对象；上游失败保留 deleting 由后台重试。
// 不存在/不属于当前用户按幂等成功处理（不泄露存在性）。
func Delete(ctx context.Context, userID uint64, id string) error {
	var rec model.AudioVoice
	err := db.DB.WithContext(ctx).Where("id = ? AND user_id = ?", id, userID).First(&rec).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	if rec.Status != StatusDeleting {
		if err := db.DB.WithContext(ctx).Model(&rec).Updates(map[string]any{
			"status": StatusDeleting, "updated_at": time.Now().UTC(),
		}).Error; err != nil {
			return err
		}
		rec.Status = StatusDeleting
	}
	if err := deleteUpstreamAndRow(ctx, &rec); err != nil {
		return errs.VoiceUnavailable
	}
	return nil
}

// deleteUpstreamAndRow 调上游删除并硬删记录与预览对象；返回 nil 表示已删除或上游对象无需再删。
func deleteUpstreamAndRow(ctx context.Context, rec *model.AudioVoice) error {
	cand, err := candidateForVoice(rec)
	if err != nil {
		return err
	}
	if cand != nil {
		va, cfg, aerr := adapterForCandidate(cand)
		if aerr != nil {
			return aerr
		}
		if derr := va.DeleteVoice(ctx, cfg, rec.UpstreamVoiceID, rec.UpstreamModel); derr != nil {
			// 上游明确返回 400/404（音色不存在/已删除）时按幂等成功继续清理本地记录；
			// 其它错误保留 deleting 状态交给后台重试，避免本地记录与上游脱节。
			switch relay.StatusOf(derr) {
			case 400, 404:
				logger.L().Warn("音色上游已不存在，按删除成功处理",
					zap.String("voice_id", rec.ID), zap.Error(derr))
			default:
				return derr
			}
		}
	}
	deletePreviewObject(ctx, rec)
	return db.DB.WithContext(ctx).Where("id = ?", rec.ID).Delete(&model.AudioVoice{}).Error
}

// OpenPreview 打开音色预览音频（按记录路由存储；支持区间读取）。
func OpenPreview(ctx context.Context, userID uint64, id string, start, length int64, ranged bool) (io.ReadCloser, int64, int64, string, error) {
	rec, err := loadOwned(ctx, userID, id)
	if err != nil {
		return nil, 0, 0, "", err
	}
	if rec.PreviewKey == "" {
		return nil, 0, 0, "", errs.VoiceNotFound
	}
	ref := storage.Ref{Backend: rec.PreviewBackend, Bucket: rec.PreviewBucket, Key: rec.PreviewKey}
	ct := rec.PreviewContentType
	if ct == "" {
		ct = previewContentType("", "")
	}
	if ranged {
		rc, oerr := storage.OpenRangeRef(ctx, ref, start, length)
		if oerr == nil {
			total := rec.PreviewSize
			if total <= 0 {
				total = length
			}
			return rc, length, total, ct, nil
		}
		if !errors.Is(oerr, storage.ErrRangeUnsupported) {
			return nil, 0, 0, "", errs.Internal
		}
	}
	rc, size, oerr := storage.OpenRef(ctx, ref)
	if oerr != nil {
		if errors.Is(oerr, storage.ErrObjectNotFound) {
			return nil, 0, 0, "", errs.VoiceNotFound
		}
		return nil, 0, 0, "", errs.Internal
	}
	return rc, size, size, ct, nil
}

func loadOwned(ctx context.Context, userID uint64, id string) (*model.AudioVoice, error) {
	var rec model.AudioVoice
	err := db.DB.WithContext(ctx).Where("id = ? AND user_id = ?", strings.TrimSpace(id), userID).First(&rec).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errs.VoiceNotFound
		}
		return nil, err
	}
	return &rec, nil
}

// candidateForVoice 按音色记录锁定所属渠道候选（nil = 渠道/绑定已不可用）。
func candidateForVoice(rec *model.AudioVoice) (*relay.Candidate, error) {
	return relay.SelectCandidateForVoice(rec.ModelID, &relay.VoiceRef{
		ID: rec.ID, UserID: rec.UserID, ModelID: rec.ModelID, Status: rec.Status,
		ChannelID: rec.ChannelID, AdapterID: rec.AdapterID,
		UpstreamVoiceID: rec.UpstreamVoiceID, UpstreamModel: rec.UpstreamModel,
	})
}

// syncVoice 刷新 processing 音色的上游状态；超时置 failed。
func syncVoice(ctx context.Context, rec *model.AudioVoice) {
	now := time.Now().UTC()
	if rec.Status == StatusProcessing && now.Sub(rec.CreatedAt) > processingTimeout {
		rec.Status = StatusFailed
		rec.ErrorCode = "voice_create_failed"
		rec.UpdatedAt = now
		rec.LastSyncedAt = &now
		_ = db.DB.WithContext(ctx).Model(rec).Updates(map[string]any{
			"status": rec.Status, "error_code": rec.ErrorCode,
			"updated_at": rec.UpdatedAt, "last_synced_at": rec.LastSyncedAt,
		}).Error
		return
	}
	cand, err := candidateForVoice(rec)
	if err != nil || cand == nil {
		return
	}
	va, cfg, err := adapterForCandidate(cand)
	if err != nil {
		return
	}
	res, err := va.QueryVoice(ctx, cfg, rec.UpstreamVoiceID, rec.UpstreamModel)
	if err != nil || res == nil {
		return
	}
	status := mapUpstreamStatus(res.Status)
	if res.Status == "" {
		// 上游暂未返回状态也记录同步时间，保持 syncStaleAfter 节流语义。
		rec.LastSyncedAt = &now
		_ = db.DB.WithContext(ctx).Model(rec).Update("last_synced_at", now).Error
		return
	}
	rec.Status = status
	if status == StatusFailed {
		rec.ErrorCode = res.ErrorCode
		if rec.ErrorCode == "" {
			rec.ErrorCode = "voice_create_failed"
		}
	} else if status == StatusReady {
		rec.ErrorCode = ""
	}
	rec.UpdatedAt = now
	rec.LastSyncedAt = &now
	_ = db.DB.WithContext(ctx).Model(rec).Updates(map[string]any{
		"status": rec.Status, "error_code": rec.ErrorCode,
		"updated_at": rec.UpdatedAt, "last_synced_at": rec.LastSyncedAt,
	}).Error
}

// SyncPending 由后台任务调用：刷新处理中音色的上游状态并处理超时。
func SyncPending(ctx context.Context) (int, error) {
	var rows []model.AudioVoice
	if err := db.DB.WithContext(ctx).
		Where("status = ?", StatusProcessing).
		Order("updated_at ASC").Limit(100).Find(&rows).Error; err != nil {
		return 0, err
	}
	n := 0
	for i := range rows {
		syncVoice(ctx, &rows[i])
		n++
	}
	return n, nil
}

// RetryDeleting 由后台任务调用：重试 deleting 状态音色的上游删除。
func RetryDeleting(ctx context.Context) (int, error) {
	var rows []model.AudioVoice
	if err := db.DB.WithContext(ctx).
		Where("status = ?", StatusDeleting).
		Order("updated_at ASC").Limit(100).Find(&rows).Error; err != nil {
		return 0, err
	}
	n := 0
	for i := range rows {
		if err := deleteUpstreamAndRow(ctx, &rows[i]); err == nil {
			n++
		}
	}
	return n, nil
}
