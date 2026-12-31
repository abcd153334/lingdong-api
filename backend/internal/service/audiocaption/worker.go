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
	"lingdong-api/internal/service/channellimit"
)

const (
	maxResultBytes       = 64 << 20
	captionPollBatch     = 8
	captionPollHTTPLimit = 3 * time.Minute
	captionPollTimeout   = 90 * time.Second
)

// PollOnce 领取并轮询一批进行中的音频标注任务（供 worker 定时调用）。
//
// 顺序两阶段：phase=captioner（Captioner）→ 需要时 phase=alignment（Filetrans 句级对齐）。
// 上游成功后在后台用长超时下载结果 → 校验 → 归一化 → 存结果 → 结算；
// 上游无取消接口，取消只停轮询并释放计费（见 Cancel）。
func (s *Service) PollOnce(ctx context.Context) (int, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	now := time.Now()
	// 提交上游前进程崩溃/落库失败会留下 phase=captioner 且 queued 无 upstream_task_id 的孤儿任务；
	// 超时后标记失败并释放冻结，避免永久占额。
	var stale []model.AudioCaptionTask
	if err := s.db.WithContext(ctx).
		Where("phase = ? AND status = ? AND upstream_task_id = '' AND created_at < ?",
			model.AudioCaptionPhaseCaptioner, model.AudioCaptionStatusQueued, now.Add(-5*time.Minute)).
		Limit(captionPollBatch).Find(&stale).Error; err == nil {
		for i := range stale {
			_ = s.failTask(context.WithoutCancel(ctx), &stale[i], "音频标注任务提交超时，本次不计费", "audio_caption_submit_timeout", 504, "")
		}
	}
	// 阶段切换后进程崩溃/提交落库失败：phase=alignment 且尚无 alignment_upstream_task_id 的孤儿。
	var staleAlignment []model.AudioCaptionTask
	if err := s.db.WithContext(ctx).
		Where("phase = ? AND status IN ? AND alignment_upstream_task_id = '' AND updated_at < ?",
			model.AudioCaptionPhaseAlignment, []string{model.AudioCaptionStatusQueued, model.AudioCaptionStatusRunning}, now.Add(-5*time.Minute)).
		Limit(captionPollBatch).Find(&staleAlignment).Error; err == nil {
		for i := range staleAlignment {
			_ = s.failAlignmentTask(context.WithoutCancel(ctx), &staleAlignment[i], "音频对齐任务提交超时，本次不计费", "audio_alignment_failed", "")
		}
	}
	var tasks []model.AudioCaptionTask
	if err := s.db.WithContext(ctx).
		Where("status IN ? AND ((phase = ? AND upstream_task_id <> '') OR (phase = ? AND alignment_upstream_task_id <> '')) AND (lease_expires_at IS NULL OR lease_expires_at < ?)",
			[]string{model.AudioCaptionStatusQueued, model.AudioCaptionStatusRunning},
			model.AudioCaptionPhaseCaptioner, model.AudioCaptionPhaseAlignment, now).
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
		if task.Phase == model.AudioCaptionPhaseAlignment {
			_ = s.failAlignmentTask(ctx, task, "音频对齐任务超时，本次不计费", "audio_alignment_failed", "")
		} else {
			_ = s.failTask(ctx, task, "音频标注任务超时，本次不计费", "audio_caption_timeout", 504, "")
		}
		return
	}
	if task.Phase == model.AudioCaptionPhaseAlignment {
		s.pollAlignmentTask(ctx, task)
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
		captionEncoded, merr := json.Marshal(result)
		if merr != nil {
			_ = s.failTask(ctx, task, "音频标注结果保存失败，本次不计费", "audio_caption_result_invalid", 500, merr.Error())
			return
		}
		if task.AlignmentRequested && NeedsAlignment(result, task.AlignmentMaxSeconds) {
			s.startAlignmentPhase(ctx, task, captionEncoded)
			return
		}
		if task.AlignmentRequested {
			result.AlignmentStatus = model.AudioCaptionAlignmentSkipped
		}
		finalEncoded, merr := json.Marshal(result)
		if merr != nil {
			_ = s.failTask(ctx, task, "音频标注结果保存失败，本次不计费", "audio_caption_result_invalid", 500, merr.Error())
			return
		}
		progress := 100
		finishedAt := time.Now()
		updates := map[string]any{
			"status": model.AudioCaptionStatusSucceeded, "progress": progress,
			"result_json": model.JSON(finalEncoded), "caption_result_json": model.JSON(captionEncoded),
			"poll_failures":      0,
			"source_duration_ms": result.SourceDurationMs,
			"finished_at":        finishedAt, "lease_expires_at": nil, "updated_at": finishedAt,
		}
		if task.AlignmentRequested {
			updates["alignment_status"] = model.AudioCaptionAlignmentSkipped
		}
		res := s.db.WithContext(ctx).Model(&model.AudioCaptionTask{}).
			Where("id = ? AND phase = ? AND status IN ?", task.ID, model.AudioCaptionPhaseCaptioner,
				[]string{model.AudioCaptionStatusQueued, model.AudioCaptionStatusRunning}).
			Updates(updates)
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

// startAlignmentPhase 原子切换 captioner → alignment 后提交对齐上游；RowsAffected=0（已取消/终态）则停止。
func (s *Service) startAlignmentPhase(ctx context.Context, task *model.AudioCaptionTask, captionJSON []byte) {
	now := time.Now()
	res := s.db.WithContext(ctx).Model(&model.AudioCaptionTask{}).
		Where("id = ? AND phase = ? AND status IN ?", task.ID, model.AudioCaptionPhaseCaptioner,
			[]string{model.AudioCaptionStatusQueued, model.AudioCaptionStatusRunning}).
		Updates(map[string]any{
			"phase":                      model.AudioCaptionPhaseAlignment,
			"alignment_status":           model.AudioCaptionAlignmentQueued,
			"caption_result_json":        model.JSON(captionJSON),
			"alignment_upstream_task_id": "",
			"alignment_poll_failures":    0,
			"poll_failures":              0,
			"lease_expires_at":           nil,
			"updated_at":                 now,
		})
	if res.Error != nil {
		// 留在 captioner 阶段，下一轮轮询会重新拉取 Captioner 结果后再切阶段。
		logger.L().Warn("音频对齐阶段切换落库失败", zap.String("task_id", task.ID), zap.Error(res.Error))
		return
	}
	if res.RowsAffected == 0 {
		return
	}
	task.Phase = model.AudioCaptionPhaseAlignment
	task.AlignmentStatus = model.AudioCaptionAlignmentQueued
	task.CaptionResultJSON = model.JSON(captionJSON)
	task.AlignmentUpstreamTaskID = ""
	task.AlignmentPollFailures = 0
	task.PollFailures = 0
	s.submitAlignment(ctx, task)
}

// submitAlignment 使用与 Captioner 相同的渠道/适配器/密钥提交 Filetrans 对齐上游。
func (s *Service) submitAlignment(ctx context.Context, task *model.AudioCaptionTask) {
	var ch model.Channel
	if err := s.db.WithContext(ctx).First(&ch, task.ChannelID).Error; err != nil {
		_ = s.failAlignmentTask(ctx, task, "音频对齐渠道不可用，本次不计费", "audio_alignment_failed", err.Error())
		return
	}
	ref, err := relay.PickKey(&ch, nil)
	if err != nil {
		_ = s.failAlignmentTask(ctx, task, "音频对齐渠道密钥不可用，本次不计费", "audio_alignment_failed", err.Error())
		return
	}
	adapterID := strings.TrimSpace(task.AdapterID)
	if adapterID == "" {
		adapterID = model.EffectiveAdapterID("", ch.AdapterID)
	}
	ta, ok := relay.GetTaskAdapter(adapterID)
	if !ok {
		_ = s.failAlignmentTask(ctx, task, "音频对齐适配器不可用，本次不计费", "audio_alignment_failed", "adapter="+adapterID)
		return
	}
	sa, ok := ta.(relay.SentenceAlignmentTaskAdapter)
	if !ok {
		_ = s.failAlignmentTask(ctx, task, "音频对齐适配器不支持句级对齐，本次不计费", "audio_alignment_failed", "adapter="+adapterID)
		return
	}
	body, merr := json.Marshal(map[string]any{"file_url": task.FileURL})
	if merr != nil {
		_ = s.failAlignmentTask(ctx, task, "音频对齐请求构造失败，本次不计费", "audio_alignment_failed", merr.Error())
		return
	}
	release, lerr := channellimit.Acquire(ctx, &ch)
	if lerr != nil {
		_ = s.failAlignmentTask(ctx, task, "音频对齐提交被限流，本次不计费", "audio_alignment_failed", lerr.Error())
		return
	}
	upstreamID, subErr := func() (string, error) {
		defer release()
		return sa.SubmitAlignmentTask(ctx, relay.ChannelConfigFor(&ch, ref.Key), &relay.TaskSubmitRequest{
			UpstreamModel: alignmentUpstreamModel,
			ModelID:       task.ModelID,
			EndpointKey:   "audio/captions",
			Body:          body,
		})
	}()
	if subErr != nil {
		_ = s.failAlignmentTask(ctx, task, "音频对齐任务提交失败，本次不计费", "audio_alignment_failed", subErr.Error())
		return
	}
	if strings.TrimSpace(upstreamID) == "" {
		_ = s.failAlignmentTask(ctx, task, "音频对齐任务提交失败，本次不计费", "audio_alignment_failed", "适配器未返回上游任务号")
		return
	}
	now := time.Now()
	updates := map[string]any{
		"alignment_upstream_task_id": upstreamID,
		"status":                     model.AudioCaptionStatusRunning,
		"alignment_status":           model.AudioCaptionAlignmentRunning,
		"lease_expires_at":           nil,
		"updated_at":                 now,
	}
	res := s.db.WithContext(ctx).Model(&model.AudioCaptionTask{}).
		Where("id = ? AND phase = ? AND status IN ? AND alignment_upstream_task_id = ''",
			task.ID, model.AudioCaptionPhaseAlignment,
			[]string{model.AudioCaptionStatusQueued, model.AudioCaptionStatusRunning}).
		Updates(updates)
	if res.Error != nil {
		res = s.db.WithContext(ctx).Model(&model.AudioCaptionTask{}).
			Where("id = ? AND phase = ? AND status IN ? AND alignment_upstream_task_id = ''",
				task.ID, model.AudioCaptionPhaseAlignment,
				[]string{model.AudioCaptionStatusQueued, model.AudioCaptionStatusRunning}).
			Updates(updates)
		if res.Error != nil {
			logger.L().Warn("音频对齐任务已提交上游但状态更新失败",
				zap.String("task_id", task.ID), zap.String("upstream_task_id", upstreamID), zap.Error(res.Error))
			_ = s.failAlignmentTask(ctx, task, "音频对齐任务状态保存失败，本次不计费", "audio_alignment_failed", res.Error.Error())
			return
		}
	}
	if res.RowsAffected == 0 {
		// 提交期间任务已取消/终态：取消路径已释放计费，这里只补记上游单号留痕。
		_ = s.db.WithContext(ctx).Model(&model.AudioCaptionTask{}).Where("id = ?", task.ID).
			Updates(map[string]any{"alignment_upstream_task_id": upstreamID}).Error
		return
	}
	task.AlignmentUpstreamTaskID = upstreamID
	task.Status = model.AudioCaptionStatusRunning
	task.AlignmentStatus = model.AudioCaptionAlignmentRunning
}

// pollAlignmentTask 轮询对齐阶段任务，成功后下载并归一化句级/词级时间轴，合并写入最终结果。
func (s *Service) pollAlignmentTask(ctx context.Context, task *model.AudioCaptionTask) {
	var ch model.Channel
	if err := s.db.WithContext(ctx).First(&ch, task.ChannelID).Error; err != nil {
		_ = s.failAlignmentTask(ctx, task, "音频对齐渠道不可用，本次不计费", "audio_alignment_failed", err.Error())
		return
	}
	ref, err := relay.PickKey(&ch, nil)
	if err != nil {
		s.recordAlignmentPollFailure(ctx, task, "取渠道密钥失败："+err.Error())
		return
	}
	adapterID := strings.TrimSpace(task.AdapterID)
	if adapterID == "" {
		adapterID = model.EffectiveAdapterID("", ch.AdapterID)
	}
	ta, ok := relay.GetTaskAdapter(adapterID)
	if !ok {
		_ = s.failAlignmentTask(ctx, task, "音频对齐适配器不可用，本次不计费", "audio_alignment_failed", "adapter="+adapterID)
		return
	}
	sa, ok := ta.(relay.SentenceAlignmentTaskAdapter)
	if !ok {
		_ = s.failAlignmentTask(ctx, task, "音频对齐适配器不支持句级对齐，本次不计费", "audio_alignment_failed", "adapter="+adapterID)
		return
	}
	pollCtx, cancel := context.WithTimeout(ctx, captionPollTimeout)
	st, err := sa.PollAlignmentTask(pollCtx, relay.ChannelConfigFor(&ch, ref.Key), task.AlignmentUpstreamTaskID)
	cancel()
	if err != nil {
		s.recordAlignmentPollFailure(ctx, task, err.Error())
		return
	}
	if st == nil {
		s.recordAlignmentPollFailure(ctx, task, "空状态响应")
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
			Where("id = ? AND phase = ? AND status IN ?", task.ID, model.AudioCaptionPhaseAlignment,
				[]string{model.AudioCaptionStatusQueued, model.AudioCaptionStatusRunning}).
			Updates(map[string]any{
				"status": status, "progress": progress,
				"alignment_status":        model.AudioCaptionAlignmentRunning,
				"alignment_poll_failures": 0,
				"lease_expires_at":        nil, "updated_at": time.Now(),
			}).Error
	case taskstate.Failed, taskstate.Canceled, taskstate.Expired:
		_ = s.failAlignmentTask(ctx, task, "音频对齐任务失败，本次不计费", "audio_alignment_failed", st.Error)
	case taskstate.Succeeded:
		urls := st.NormalizedResultURLs()
		if len(urls) == 0 || strings.TrimSpace(urls[0]) == "" {
			_ = s.failAlignmentTask(ctx, task, "音频对齐任务未返回结果地址，本次不计费", "audio_alignment_missing", "")
			return
		}
		var caption Result
		if len(task.CaptionResultJSON) == 0 {
			_ = s.failAlignmentTask(ctx, task, "音频标注结果缺失，本次不计费", "audio_alignment_failed", "caption_result_json 为空")
			return
		}
		if uerr := json.Unmarshal(task.CaptionResultJSON, &caption); uerr != nil {
			_ = s.failAlignmentTask(ctx, task, "音频标注结果缺失，本次不计费", "audio_alignment_failed", uerr.Error())
			return
		}
		raw, derr := downloadCaptionResult(ctx, strings.TrimSpace(urls[0]))
		if derr != nil {
			s.recordAlignmentPollFailure(ctx, task, "下载音频对齐结果失败："+derr.Error())
			return
		}
		sourceMs := task.SourceDurationMs
		if sourceMs <= 0 {
			sourceMs = caption.SourceDurationMs
		}
		alignment, nerr := NormalizeAlignment(raw, sourceMs, alignmentUpstreamModel)
		if nerr != nil {
			_ = s.failAlignmentTask(ctx, task, "音频对齐结果格式无法识别，本次不计费", "audio_alignment_missing", nerr.Error())
			return
		}
		if alignment == nil || len(alignment.Sentences) == 0 {
			_ = s.failAlignmentTask(ctx, task, "音频对齐未返回有效句子，本次不计费", "audio_alignment_missing", "")
			return
		}
		caption.Alignment = alignment
		caption.AlignmentStatus = model.AudioCaptionAlignmentSucceeded
		encoded, merr := json.Marshal(caption)
		if merr != nil {
			_ = s.failAlignmentTask(ctx, task, "音频对齐结果保存失败，本次不计费", "audio_alignment_failed", merr.Error())
			return
		}
		alignmentEncoded, aerr := json.Marshal(alignment)
		if aerr != nil {
			_ = s.failAlignmentTask(ctx, task, "音频对齐结果保存失败，本次不计费", "audio_alignment_failed", aerr.Error())
			return
		}
		finishedAt := time.Now()
		res := s.db.WithContext(ctx).Model(&model.AudioCaptionTask{}).
			Where("id = ? AND phase = ? AND status IN ?", task.ID, model.AudioCaptionPhaseAlignment,
				[]string{model.AudioCaptionStatusQueued, model.AudioCaptionStatusRunning}).
			Updates(map[string]any{
				"status": model.AudioCaptionStatusSucceeded, "progress": 100,
				"result_json": model.JSON(encoded), "alignment_result_json": model.JSON(alignmentEncoded),
				"alignment_status": model.AudioCaptionAlignmentSucceeded, "alignment_poll_failures": 0,
				"alignment_error_code": "", "alignment_error_message": "",
				"finished_at": finishedAt, "lease_expires_at": nil, "updated_at": finishedAt,
			})
		if res.Error != nil {
			logger.L().Warn("音频对齐结果落库失败", zap.String("task_id", task.ID), zap.Error(res.Error))
			return
		}
		if res.RowsAffected == 0 {
			return // 已被取消/终态，取消路径已释放计费
		}
		if err := s.settleBilling(ctx, task, &caption); err != nil {
			logger.L().Warn("音频标注任务结算失败，等待补偿重试", zap.String("task_id", task.ID), zap.Error(err))
		}
	default:
		s.recordAlignmentPollFailure(ctx, task, fmt.Sprintf("无法识别的上游状态：%s", st.RawStatus))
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

func (s *Service) recordAlignmentPollFailure(ctx context.Context, task *model.AudioCaptionTask, detail string) {
	failures := task.AlignmentPollFailures + 1
	if failures >= MaxPollFailures {
		_ = s.failAlignmentTask(ctx, task, "音频对齐任务查询失败，本次不计费", "audio_alignment_failed", detail)
		return
	}
	next := time.Now().Add(time.Duration(failures) * 5 * time.Second)
	_ = s.db.WithContext(ctx).Model(&model.AudioCaptionTask{}).
		Where("id = ? AND phase = ? AND status IN ?", task.ID, model.AudioCaptionPhaseAlignment,
			[]string{model.AudioCaptionStatusQueued, model.AudioCaptionStatusRunning}).
		Updates(map[string]any{
			"alignment_poll_failures": failures, "lease_expires_at": next, "updated_at": time.Now(),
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
