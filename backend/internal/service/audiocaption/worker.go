package audiocaption

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.uber.org/zap"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/taskstate"
	"lingdong-api/internal/relay"
)

const (
	maxResultBytes       = 64 << 20
	captionPollBatch     = 8
	captionPollHTTPLimit = 3 * time.Minute
	captionPollTimeout   = 90 * time.Second
)

// PollOnce 领取并轮询一批进行中的音频标注任务（供 worker 定时调用）。
//
// 上游成功后在后台用长超时下载 transcription_url → 校验 → 归一化 → 存 result_json → 结算；
// 上游无取消接口，取消只停轮询并释放计费（见 Cancel）。
func (s *Service) PollOnce(ctx context.Context) (int, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	now := time.Now()
	// 提交上游前进程崩溃/落库失败会留下 queued 且无 upstream_task_id 的孤儿任务；
	// 超时后标记失败并释放冻结，避免永久占额。
	var stale []model.AudioCaptionTask
	if err := s.db.WithContext(ctx).
		Where("status = ? AND upstream_task_id = '' AND created_at < ?", model.AudioCaptionStatusQueued, now.Add(-5*time.Minute)).
		Limit(captionPollBatch).Find(&stale).Error; err == nil {
		for i := range stale {
			_ = s.failTask(context.WithoutCancel(ctx), &stale[i], "音频标注任务提交超时，本次不计费", "audio_caption_submit_timeout", 504, "")
		}
	}
	var tasks []model.AudioCaptionTask
	if err := s.db.WithContext(ctx).
		Where("status IN ? AND upstream_task_id <> '' AND (lease_expires_at IS NULL OR lease_expires_at < ?)",
			[]string{model.AudioCaptionStatusQueued, model.AudioCaptionStatusRunning}, now).
		Order("updated_at ASC").Limit(captionPollBatch).Find(&tasks).Error; err != nil {
		return 0, err
	}
	processed := 0
	for i := range tasks {
		task := tasks[i]
		if ctx.Err() != nil {
			break
		}
		res := s.db.WithContext(ctx).Model(&model.AudioCaptionTask{}).
			Where("id = ? AND status IN ? AND (lease_expires_at IS NULL OR lease_expires_at < ?)",
				task.ID, []string{model.AudioCaptionStatusQueued, model.AudioCaptionStatusRunning}, now).
			Updates(map[string]any{
				"lease_expires_at": now.Add(PollLease),
				"updated_at":       now,
			})
		if res.Error != nil || res.RowsAffected == 0 {
			continue
		}
		processed++
		s.pollTask(ctx, &task)
	}
	s.retryPendingSettles(ctx)
	return processed, nil
}

func (s *Service) pollTask(ctx context.Context, task *model.AudioCaptionTask) {
	now := time.Now()
	if task.DeadlineAt != nil && now.After(*task.DeadlineAt) {
		_ = s.failTask(ctx, task, "音频标注任务超时，本次不计费", "audio_caption_timeout", 504, "")
		return
	}
	var ch model.Channel
	if err := s.db.WithContext(ctx).First(&ch, task.ChannelID).Error; err != nil {
		_ = s.failTask(ctx, task, "音频标注渠道不可用，本次不计费", "audio_caption_channel_invalid", 502, err.Error())
		return
	}
	ref, err := relay.PickKey(&ch, nil)
	if err != nil {
		s.recordPollFailure(ctx, task, "取渠道密钥失败："+err.Error())
		return
	}
	adapterID := strings.TrimSpace(task.AdapterID)
	if adapterID == "" {
		adapterID = model.EffectiveAdapterID("", ch.AdapterID)
	}
	ta, ok := relay.GetTaskAdapter(adapterID)
	if !ok {
		_ = s.failTask(ctx, task, "音频标注适配器不可用，本次不计费", "audio_caption_adapter_invalid", 502, "adapter="+adapterID)
		return
	}
	pollCtx, cancel := context.WithTimeout(ctx, captionPollTimeout)
	st, err := relay.PollTaskOf(pollCtx, ta, relay.ChannelConfigFor(&ch, ref.Key), &relay.TaskPollRequest{UpstreamTaskID: task.UpstreamTaskID})
	cancel()
	if err != nil {
		s.recordPollFailure(ctx, task, err.Error())
		return
	}
	if st == nil {
		s.recordPollFailure(ctx, task, "空状态响应")
		return
	}
	switch st.Status {
	case taskstate.Queued, taskstate.Running:
		status := model.AudioCaptionStatusRunning
		if st.Status == taskstate.Queued {
			status = model.AudioCaptionStatusQueued
		}
		progress := taskstate.Progress(st.Status)
		_ = s.db.WithContext(ctx).Model(&model.AudioCaptionTask{}).
			Where("id = ? AND status IN ?", task.ID, []string{model.AudioCaptionStatusQueued, model.AudioCaptionStatusRunning}).
			Updates(map[string]any{
				"status": status, "progress": progress, "poll_failures": 0,
				"lease_expires_at": nil, "updated_at": time.Now(),
			}).Error
	case taskstate.Failed, taskstate.Canceled, taskstate.Expired:
		_ = s.failTask(ctx, task, "音频标注任务失败，本次不计费", "audio_caption_failed", 502, st.Error)
	case taskstate.Succeeded:
		urls := st.NormalizedResultURLs()
		if len(urls) == 0 || strings.TrimSpace(urls[0]) == "" {
			_ = s.failTask(ctx, task, "音频标注任务未返回结果地址，本次不计费", "audio_caption_result_missing", 502, "")
			return
		}
		raw, derr := downloadCaptionResult(ctx, strings.TrimSpace(urls[0]))
		if derr != nil {
			// 结果下载可能瞬时失败（上游结果地址 24h 有效），走轮询重试而不是直接丢弃已完成的付费任务。
			s.recordPollFailure(ctx, task, "下载音频标注结果失败："+derr.Error())
			return
		}
		result, nerr := Normalize(raw, task.SourceDurationMs, task.ModelID)
		if nerr != nil {
			_ = s.failTask(ctx, task, "音频标注结果格式无法识别，本次不计费", "audio_caption_result_invalid", 502, nerr.Error())
			return
		}
		if result.SourceDurationMs <= 0 {
			_ = s.failTask(ctx, task, "音频标注结果缺少有效时长，本次不计费", "audio_caption_result_invalid", 502, "sourceDurationMs=0")
			return
		}
		// 客户端时长提示可伪造，结果真实时长必须服从模型能力上限，避免绕过时长限制或结算失败。
		if rules := relay.LoadModelRules(task.ModelID); rules.AudioCaption != nil &&
			rules.AudioCaption.MaxAudioSeconds > 0 && ceilSecs(result.SourceDurationMs) > rules.AudioCaption.MaxAudioSeconds {
			_ = s.failTask(ctx, task, "音频时长超过模型上限，本次不计费", "audio_caption_too_long", 400,
				fmt.Sprintf("sourceDurationMs=%d", result.SourceDurationMs))
			return
		}
		encoded, merr := json.Marshal(result)
		if merr != nil {
			_ = s.failTask(ctx, task, "音频标注结果保存失败，本次不计费", "audio_caption_result_invalid", 500, merr.Error())
			return
		}
		progress := 100
		finishedAt := time.Now()
		res := s.db.WithContext(ctx).Model(&model.AudioCaptionTask{}).
			Where("id = ? AND status IN ?", task.ID, []string{model.AudioCaptionStatusQueued, model.AudioCaptionStatusRunning}).
			Updates(map[string]any{
				"status": model.AudioCaptionStatusSucceeded, "progress": progress,
				"result_json": model.JSON(encoded), "poll_failures": 0,
				"source_duration_ms": result.SourceDurationMs,
				"finished_at": finishedAt, "lease_expires_at": nil, "updated_at": finishedAt,
			})
		if res.Error != nil {
			logger.L().Warn("音频标注结果落库失败", zap.String("task_id", task.ID), zap.Error(res.Error))
			return
		}
		if res.RowsAffected == 0 {
			return // 已被取消/终态，取消路径已释放计费
		}
		if err := s.settleBilling(ctx, task, result); err != nil {
			logger.L().Warn("音频标注任务结算失败，等待补偿重试", zap.String("task_id", task.ID), zap.Error(err))
		}
	default:
		s.recordPollFailure(ctx, task, fmt.Sprintf("无法识别的上游状态：%s", st.RawStatus))
	}
}

func (s *Service) recordPollFailure(ctx context.Context, task *model.AudioCaptionTask, detail string) {
	failures := task.PollFailures + 1
	if failures >= MaxPollFailures {
		_ = s.failTask(ctx, task, "音频标注任务查询失败，本次不计费", "audio_caption_poll_failed", 502, detail)
		return
	}
	next := time.Now().Add(time.Duration(failures) * 5 * time.Second)
	_ = s.db.WithContext(ctx).Model(&model.AudioCaptionTask{}).
		Where("id = ? AND status IN ?", task.ID, []string{model.AudioCaptionStatusQueued, model.AudioCaptionStatusRunning}).
		Updates(map[string]any{
			"poll_failures": failures, "lease_expires_at": next, "updated_at": time.Now(),
		}).Error
}

// retryPendingSettles 补偿已成功但结算失败的音频标注任务（幂等）。
// 只挑账本仍为 pending 的行：避免已结算任务占满固定 limit 导致后续待补偿任务被饿死。
func (s *Service) retryPendingSettles(ctx context.Context) {
	var tasks []model.AudioCaptionTask
	if err := s.db.WithContext(ctx).
		Where("status = ? AND billing_ref <> '' AND EXISTS (SELECT 1 FROM usages WHERE usages.id::text = audio_caption_tasks.billing_ref AND usages.status = ?)",
			model.AudioCaptionStatusSucceeded, model.UsageStatusPending).
		Order("finished_at ASC").Limit(20).Find(&tasks).Error; err != nil {
		return
	}
	for i := range tasks {
		task := tasks[i]
		_, usage, err := s.loadBillingSession(ctx, task.BillingRef)
		if err != nil || usage.Status != model.UsageStatusPending {
			continue
		}
		var result Result
		if len(task.ResultJSON) > 0 {
			_ = json.Unmarshal(task.ResultJSON, &result)
		}
		if err := s.settleBilling(ctx, &task, &result); err != nil {
			logger.L().Warn("音频标注补偿结算失败", zap.String("task_id", task.ID), zap.Error(err))
		}
	}
}

func downloadCaptionResult(ctx context.Context, rawURL string) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("结果地址不合法")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := relay.UpstreamClient(captionPollHTTPLimit).Do(req)
	if err != nil {
		return nil, fmt.Errorf("下载结果失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下载结果返回 %d（可能已过期）", resp.StatusCode)
	}
	if resp.ContentLength > maxResultBytes {
		return nil, errors.New("结果体超过大小上限")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResultBytes+1))
	if err != nil {
		return nil, fmt.Errorf("读取结果失败：%w", err)
	}
	if len(data) > maxResultBytes {
		return nil, errors.New("结果体超过大小上限")
	}
	if len(data) == 0 {
		return nil, errors.New("结果体为空")
	}
	return data, nil
}
