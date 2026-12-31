package audiocaption

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/pgerr"
	"lingdong-api/internal/pkg/ulid"
	"lingdong-api/internal/relay"
	"lingdong-api/internal/service/billing"
	"lingdong-api/internal/service/channellimit"
	"lingdong-api/internal/service/pricing"
	"lingdong-api/internal/service/sessionkey"
)

const (
	// TaskTimeout 是音频标注任务的最长等待时间（含上游排队 + 结果下载）。
	TaskTimeout = 2 * time.Hour
	// PollLease 是 worker 处理单次轮询（查询 90s + 结果下载最长 3min）的租约时长。
	PollLease = 6 * time.Minute
	// MaxPollFailures 是连续轮询失败上限；超过即判失败并释放计费。
	MaxPollFailures = 5
)

// Service 是专用 audio_caption_tasks 任务服务。
type Service struct {
	db *gorm.DB
}

// New 构造音频标注任务服务。
func New(gdb *gorm.DB) *Service {
	if gdb == nil {
		gdb = db.DB
	}
	return &Service{db: gdb}
}

// SubmitInput 是提交音频标注任务的入参（模型与规则由 API 层解析后传入）。
type SubmitInput struct {
	UserID      uint64
	ActorUserID uint64
	PayerUserID uint64
	// KeyID/Group/IP 用于 /v1 API KEY 面；KeyID=0 时走用户会话密钥（画布入口）。
	KeyID        uint64
	Group        string
	IP           string
	ProjectID    string
	RequestID    string
	ModelEntryID string
	ModelID      string
	FileURL      string
	// SourceDurationMs 是服务端可信时长（项目/上传入口从字节探测）；0 时由上游结果 original_duration 归一化。
	SourceDurationMs int64
	// DurationHintMs 是客户端探测的预估时长：仅用于冻结估算与上限校验，不参与结果裁剪/结算。
	DurationHintMs int64
	Options        Options
	Rules          modelcap.AudioCaptionRules
}

// Submit 创建并提交音频标注任务：幂等检查 → 定价 → 冻结 → 落任务 → 调 relay 提交。
func (s *Service) Submit(ctx context.Context, in SubmitInput) (*model.AudioCaptionTask, bool, error) {
	if s == nil || s.db == nil {
		return nil, false, errs.Internal
	}
	if in.UserID == 0 {
		return nil, false, errs.Unauthorized
	}
	modelID := strings.TrimSpace(in.ModelID)
	if modelID == "" {
		return nil, false, errs.CanvasAudioCaptionModelMissing
	}
	fileURL := strings.TrimSpace(in.FileURL)
	if fileURL == "" || (!strings.HasPrefix(fileURL, "http://") && !strings.HasPrefix(fileURL, "https://")) {
		return nil, false, errs.CanvasAudioCaptionURLInvalid
	}
	if in.PayerUserID == 0 {
		in.PayerUserID = in.UserID
	}
	if in.ActorUserID == 0 {
		in.ActorUserID = in.UserID
	}
	requestID := strings.TrimSpace(in.RequestID)
	if requestID == "" {
		requestID = ulid.New()
	}
	if len(requestID) > 64 {
		requestID = requestID[:64]
	}
	// 幂等：同用户同 requestId 直接返回首次任务（不二次冻结/提交）。
	if existing, ok := s.findByRequestID(ctx, in.UserID, requestID); ok {
		return existing, true, nil
	}
	if in.Options.MaxSpeakers > 0 {
		if !in.Rules.AudioSeparation {
			return nil, false, errs.InvalidParam.WithMessage("该模型不支持音轨分离")
		}
		if in.Rules.MaxSpeakers > 0 && in.Options.MaxSpeakers > in.Rules.MaxSpeakers {
			return nil, false, errs.InvalidParam.WithMessage("最大说话人数超过模型允许上限")
		}
	}
	if in.Options.AudioSeparation && !in.Rules.AudioSeparation {
		return nil, false, errs.InvalidParam.WithMessage("该模型不支持音轨分离")
	}
	if in.Options.Alignment {
		if in.Options.AlignmentMaxSeconds < 1 || in.Options.AlignmentMaxSeconds > 300 {
			return nil, false, errs.InvalidParam.WithMessage("句级对齐最长时长需在 1-300 秒之间")
		}
	} else {
		in.Options.AlignmentMaxSeconds = 0
	}
	if len(in.Options.ChannelIDs) > 16 {
		return nil, false, errs.InvalidParam.WithMessage("声道数量过多")
	}
	for _, ch := range in.Options.ChannelIDs {
		if ch < 0 {
			return nil, false, errs.InvalidParam.WithMessage("声道编号不能为负")
		}
		if in.Options.AudioSeparation && ch != 0 {
			return nil, false, errs.InvalidParam.WithMessage("音轨分离仅支持单声道输入（声道编号 0）")
		}
	}
	billingDurationMs := in.SourceDurationMs
	if in.DurationHintMs > billingDurationMs {
		billingDurationMs = in.DurationHintMs
	}
	if in.Rules.MaxAudioSeconds > 0 && billingDurationMs > 0 {
		secs := ceilSecs(billingDurationMs)
		if secs > in.Rules.MaxAudioSeconds {
			return nil, false, errs.InvalidParam.WithMessage(fmt.Sprintf("音频时长超过模型上限 %d 秒", in.Rules.MaxAudioSeconds))
		}
	}

	group := strings.TrimSpace(in.Group)
	if group == "" {
		group = "default"
	}
	snap, quotedSecs, amount, err := quoteAudioCaption(modelID, group, in.Rules, billingDurationMs)
	if err != nil {
		return nil, false, err
	}
	keyID := in.KeyID
	if keyID == 0 {
		key, kerr := sessionkey.Ensure(ctx, in.PayerUserID)
		if kerr != nil {
			return nil, false, errs.Internal.WithMessage("会话密钥暂不可用，请稍后重试")
		}
		keyID = key.ID
	}
	taskID := ulid.New()
	task := &model.AudioCaptionTask{
		ID:                  taskID,
		UserID:              in.UserID,
		ActorUserID:         in.ActorUserID,
		RequestID:           requestID,
		ModelEntryID:        strings.TrimSpace(in.ModelEntryID),
		ModelID:             modelID,
		FileURL:             fileURL,
		SourceDurationMs:    in.SourceDurationMs,
		Status:              model.AudioCaptionStatusQueued,
		Phase:               model.AudioCaptionPhaseCaptioner,
		AlignmentRequested:  in.Options.Alignment,
		AlignmentMaxSeconds: in.Options.AlignmentMaxSeconds,
		AlignmentStatus:     model.AudioCaptionAlignmentNone,
		CreatedAt:           time.Now(),
		UpdatedAt:           time.Now(),
	}
	if strings.TrimSpace(in.ProjectID) != "" {
		pid := strings.TrimSpace(in.ProjectID)
		task.ProjectID = &pid
	}
	deadline := time.Now().Add(TaskTimeout)
	task.DeadlineAt = &deadline

	sess, err := billing.New(s.db).Freeze(ctx, billing.FreezeInput{
		UserID: in.PayerUserID, KeyID: keyID, Model: modelID, Modality: "audioCaption", Group: group, IP: in.IP,
		RequestID: requestID, Snapshot: snap, Amount: amount,
		Estimate:  billing.Usage{AudioDurationSecs: quotedSecs},
		StartedAt: time.Now(), CallKind: billing.CallKindAsync,
		ProjectID: in.ProjectID, ActorUserID: in.ActorUserID, CanvasOperationID: truncRunes("caption:"+requestID, 64),
		IdemKey: "audio_caption:" + taskID, IdemScope: "audio_caption",
	})
	if err != nil {
		switch {
		case errors.Is(err, billing.ErrInsufficientQuota),
			errors.Is(err, billing.ErrKeyLimitBalanceCap),
			errors.Is(err, billing.ErrBalanceLimitExceeded):
			return nil, false, errs.InsufficientBalance
		case errors.Is(err, billing.ErrChargeOverLimit), errors.Is(err, billing.ErrInvalidAmount):
			return nil, false, errs.InvalidParam
		default:
			return nil, false, errs.Internal.WithMessage("任务预扣计费失败")
		}
	}
	task.BillingRef = strconv.FormatUint(sess.UsageID, 10)
	if err := s.db.WithContext(ctx).Create(task).Error; err != nil {
		_ = s.releaseBilling(ctx, task.BillingRef, 500, "任务落库失败", 0, "")
		if pgerr.IsUnique(err) {
			if existing, ok := s.findByRequestID(ctx, in.UserID, requestID); ok {
				return existing, true, nil
			}
		}
		return nil, false, errs.Internal
	}
	// 提交上游：与 model.Task 一样按候选 failover，但不落 model.Task。
	if err := s.submitUpstream(ctx, task, in); err != nil {
		return nil, false, err
	}
	return task, false, nil
}

// EstimateAmount 按当前定价与规则估算音频标注冻结金额（微元），供项目配额前置校验复用同一口径。
func EstimateAmount(modelID, group string, rules modelcap.AudioCaptionRules, durationMs int64) (int64, error) {
	group = strings.TrimSpace(group)
	if group == "" {
		group = "default"
	}
	_, _, amount, err := quoteAudioCaption(strings.TrimSpace(modelID), group, rules, durationMs)
	return amount, err
}

func quoteAudioCaption(modelID, group string, rules modelcap.AudioCaptionRules, sourceDurationMs int64) (billing.Snapshot, int64, int64, error) {
	cat, err := pricing.Get()
	if err != nil {
		return billing.Snapshot{}, 0, 0, errs.Internal
	}
	item := relay.FindModel(cat, modelID)
	if item == nil || !item.Enabled {
		return billing.Snapshot{}, 0, 0, errs.CanvasAudioCaptionModelMissing
	}
	if strings.TrimSpace(item.Modality) != "audioCaption" {
		return billing.Snapshot{}, 0, 0, errs.CanvasAudioCaptionModelUnsupported
	}
	snap := relay.BuildSnapshot(item, relay.GroupDiscountOf(cat, group))
	if snap.SpecPrice.Kind == billing.SpecKindPerSecond && rules.MaxAudioSeconds > 0 {
		max := rules.MaxAudioSeconds
		snap.SpecPrice.MaxSeconds = &max
	}
	secs := ceilSecs(sourceDurationMs)
	if secs <= 0 {
		// 客户端未给时长时按模型上限冻结，成功后再按结果实际时长结算。
		if snap.SpecPrice.MaxSeconds != nil && *snap.SpecPrice.MaxSeconds > 0 {
			secs = *snap.SpecPrice.MaxSeconds
		} else if rules.MaxAudioSeconds > 0 {
			secs = rules.MaxAudioSeconds
		} else {
			secs = 300
		}
	}
	amount, err := billing.Estimate(snap, 0, 0, billing.Usage{AudioDurationSecs: secs})
	if err != nil {
		if errors.Is(err, billing.ErrOverMaxSeconds) || errors.Is(err, billing.ErrInvalidTier) {
			return billing.Snapshot{}, 0, 0, errs.InvalidParam.WithMessage(err.Error())
		}
		if errors.Is(err, billing.ErrPriceMissing) {
			return billing.Snapshot{}, 0, 0, errs.PriceNotConfigured
		}
		return billing.Snapshot{}, 0, 0, errs.Internal
	}
	return snap, secs, amount, nil
}

func (s *Service) submitUpstream(ctx context.Context, task *model.AudioCaptionTask, in SubmitInput) error {
	group := strings.TrimSpace(in.Group)
	if group == "" {
		group = "default"
	}
	candidates, err := relay.SelectCandidates(task.ModelID, group)
	if err != nil {
		_ = s.failTask(context.WithoutCancel(ctx), task, "模型暂不可用", errs.CodeCanvasAudioCaptionFailed, 502, "")
		return errs.CanvasAudioCaptionFailed
	}
	if len(candidates) == 0 {
		_ = s.failTask(context.WithoutCancel(ctx), task, "模型暂不可用", errs.CodeCanvasAudioCaptionFailed, 503, "")
		return errs.ModelUnavailable.WithMessage("音频标注模型暂不可用")
	}
	channelIDs := []any{0}
	if len(in.Options.ChannelIDs) > 0 {
		channelIDs = make([]any, 0, len(in.Options.ChannelIDs))
		for _, ch := range in.Options.ChannelIDs {
			channelIDs = append(channelIDs, ch)
		}
	}
	captionerEnabled := true
	if in.Options.CaptionerEnabled != nil {
		captionerEnabled = *in.Options.CaptionerEnabled
	}
	params := map[string]any{
		"channel_id":        channelIDs,
		"captioner_enabled": captionerEnabled,
	}
	if in.Options.AudioSeparation {
		params["audio_separation_enabled"] = true
		if in.Options.MaxSpeakers > 0 {
			params["audio_separation_max_spk"] = in.Options.MaxSpeakers
		}
	}
	var lastErr error
	alignmentRequested := task.AlignmentRequested
	sawAlignmentCapable := false
	alignmentUnsupported := false
	for _, cand := range candidates {
		if cand.Channel == nil {
			continue
		}
		if !relay.TaskEndpointSupported(cand.AdapterID, "audio/captions") {
			lastErr = fmt.Errorf("渠道适配器不承接音频标注端点：%s", cand.AdapterID)
			continue
		}
		ta, ok := relay.GetTaskAdapter(cand.AdapterID)
		if !ok {
			lastErr = fmt.Errorf("适配器未实现异步任务能力：%s", cand.AdapterID)
			continue
		}
		if alignmentRequested {
			if _, ok := ta.(relay.SentenceAlignmentTaskAdapter); !ok {
				// 对齐是 Captioner 适配器内部配对能力：不支持时必须在提交 Captioner 前失败，避免先产生上游费用。
				lastErr = fmt.Errorf("适配器不支持句级对齐：%s", cand.AdapterID)
				alignmentUnsupported = true
				continue
			}
			sawAlignmentCapable = true
		}
		ref, err := relay.PickKey(cand.Channel, nil)
		if err != nil {
			lastErr = err
			continue
		}
		release, lerr := channellimit.Acquire(ctx, cand.Channel)
		if lerr != nil {
			lastErr = lerr
			continue
		}
		upstreamModel := cand.UpstreamModel
		if strings.TrimSpace(upstreamModel) == "" {
			upstreamModel = task.ModelID
		}
		body, merr := json.Marshal(map[string]any{
			"model":      upstreamModel,
			"input":      map[string]any{"file_url": task.FileURL},
			"parameters": params,
		})
		if merr != nil {
			release()
			lastErr = merr
			continue
		}
		submitReq := &relay.TaskSubmitRequest{
			UpstreamModel: upstreamModel, UpstreamModelExplicit: cand.UpstreamModelExplicit,
			ModelID: task.ModelID, EndpointKey: "audio/captions", Body: body,
		}
		upstreamID, subErr := func() (string, error) {
			defer release()
			return relay.SubmitTaskOf(ctx, cand.AdapterID, ta, relay.ChannelConfigFor(cand.Channel, ref.Key), submitReq)
		}()
		if subErr != nil {
			lastErr = subErr
			var callerErr *relay.CallerParamError
			if errors.As(subErr, &callerErr) {
				_ = s.failTask(context.WithoutCancel(ctx), task, "音频标注请求参数不合法", "invalid_param", 400, "")
				return errs.InvalidParam.WithMessage(callerErr.Msg)
			}
			relay.RecordChannelAttempt(cand.Channel, ref, subErr)
			continue
		}
		if strings.TrimSpace(upstreamID) == "" {
			lastErr = errors.New("适配器未返回上游任务号")
			continue
		}
		now := time.Now()
		updates := map[string]any{
			"status":           model.AudioCaptionStatusRunning,
			"upstream_task_id": upstreamID,
			"upstream_model":   upstreamModel,
			"channel_id":       cand.Channel.ID,
			"adapter_id":       cand.AdapterID,
			"started_at":       now,
			"updated_at":       now,
			"lease_expires_at": nil,
		}
		res := s.db.WithContext(ctx).Model(&model.AudioCaptionTask{}).
			Where("id = ? AND status = ?", task.ID, model.AudioCaptionStatusQueued).Updates(updates)
		if res.Error != nil {
			// 落库失败再试一次；仍失败则标记失败并释放冻结，避免任务永远停在 queued 无 upstream_task_id。
			res = s.db.WithContext(ctx).Model(&model.AudioCaptionTask{}).
				Where("id = ? AND status = ?", task.ID, model.AudioCaptionStatusQueued).Updates(updates)
			if res.Error != nil {
				logger.L().Warn("音频标注任务已提交上游但状态更新失败",
					zap.String("task_id", task.ID), zap.String("upstream_task_id", upstreamID), zap.Error(res.Error))
				_ = s.failTask(context.WithoutCancel(ctx), task, "音频标注任务状态保存失败，本次不计费", errs.CodeCanvasAudioCaptionFailed, 500, res.Error.Error())
				return errs.CanvasAudioCaptionFailed
			}
		}
		if res.RowsAffected == 0 {
			// 提交期间任务已被取消：取消路径已释放计费，这里只补记上游单号留痕。
			_ = s.db.WithContext(ctx).Model(&model.AudioCaptionTask{}).Where("id = ?", task.ID).
				Updates(map[string]any{"upstream_task_id": upstreamID, "channel_id": cand.Channel.ID, "adapter_id": cand.AdapterID}).Error
			if fresh, ok := s.Find(ctx, task.ID); ok {
				*task = fresh
			}
			return nil
		}
		task.Status = model.AudioCaptionStatusRunning
		task.UpstreamTaskID = upstreamID
		task.UpstreamModel = upstreamModel
		task.ChannelID = cand.Channel.ID
		task.AdapterID = cand.AdapterID
		task.StartedAt = &now
		return nil
	}
	logger.L().Warn("音频标注上游提交失败", zap.String("task_id", task.ID), zap.Error(lastErr))
	if alignmentRequested && !sawAlignmentCapable && alignmentUnsupported {
		_ = s.failTask(context.WithoutCancel(ctx), task, "当前音频标注模型不支持句级对齐，本次不计费", "audio_alignment_unsupported", 400, "")
		return errs.CanvasAudioCaptionFailed.WithMessage("当前音频标注模型不支持句级对齐")
	}
	_ = s.failTask(context.WithoutCancel(ctx), task, "音频标注服务暂时不可用", errs.CodeCanvasAudioCaptionFailed, 502, "")
	return errs.CanvasAudioCaptionFailed
}

// Find 按任务 ID 查询任务。
func (s *Service) Find(ctx context.Context, taskID string) (model.AudioCaptionTask, bool) {
	var task model.AudioCaptionTask
	if s == nil || s.db == nil || strings.TrimSpace(taskID) == "" {
		return task, false
	}
	if err := s.db.WithContext(ctx).Where("id = ?", taskID).First(&task).Error; err != nil {
		return task, false
	}
	return task, true
}

func (s *Service) findByRequestID(ctx context.Context, userID uint64, requestID string) (*model.AudioCaptionTask, bool) {
	var task model.AudioCaptionTask
	if err := s.db.WithContext(ctx).
		Where("user_id = ? AND request_id = ?", userID, requestID).
		First(&task).Error; err != nil {
		return nil, false
	}
	return &task, true
}

// View 把任务行转成 API 视图（result_json → Result）。
func View(task model.AudioCaptionTask) *TaskView {
	view := &TaskView{TaskID: task.ID, Status: task.Status, Progress: task.Progress}
	if task.Status == model.AudioCaptionStatusFailed || task.Status == model.AudioCaptionStatusCanceled {
		view.Error = strings.TrimSpace(task.ErrorMessage)
		if view.Error == "" {
			if task.Status == model.AudioCaptionStatusCanceled {
				view.Error = "任务已取消"
			} else {
				view.Error = "音频标注任务失败，本次不计费"
			}
		}
	}
	if task.Status == model.AudioCaptionStatusSucceeded && len(task.ResultJSON) > 0 {
		var result Result
		if err := json.Unmarshal(task.ResultJSON, &result); err == nil {
			view.Caption = &result
		}
	}
	return view
}

// Cancel 取消任务：上游无取消接口，这里只置 canceled + 停止轮询 + 释放计费。
func (s *Service) Cancel(ctx context.Context, userID uint64, taskID string) (*model.AudioCaptionTask, error) {
	task, ok := s.Find(ctx, taskID)
	if !ok {
		return nil, errs.CanvasAudioCaptionTaskNotFound
	}
	if task.UserID != userID {
		return nil, errs.CanvasAudioCaptionTaskNotFound
	}
	if model.IsAudioCaptionTerminal(task.Status) {
		return &task, nil
	}
	now := time.Now()
	msg := "任务已取消，上游任务可能仍在处理，但平台已停止轮询并释放额度"
	res := s.db.WithContext(ctx).Model(&model.AudioCaptionTask{}).
		Where("id = ? AND status IN ?", task.ID, []string{model.AudioCaptionStatusQueued, model.AudioCaptionStatusRunning}).
		Updates(map[string]any{
			"status": model.AudioCaptionStatusCanceled, "error_message": msg,
			"finished_at": now, "updated_at": now, "lease_expires_at": nil,
		})
	if res.Error != nil {
		return nil, errs.Internal
	}
	if res.RowsAffected > 0 {
		_ = s.releaseBilling(context.WithoutCancel(ctx), task.BillingRef, 499, msg, task.ChannelID, task.AdapterID)
	}
	if fresh, ok := s.Find(ctx, task.ID); ok {
		return &fresh, nil
	}
	task.Status = model.AudioCaptionStatusCanceled
	task.ErrorMessage = msg
	return &task, nil
}

// failTask 标记任务失败并释放计费；errorCode 落库，msg 面向用户（L1）。
func (s *Service) failTask(ctx context.Context, task *model.AudioCaptionTask, msg, code string, status int, detail string) error {
	return s.failTaskWith(ctx, task, msg, code, status, detail, nil)
}

// failAlignmentTask 标记对齐阶段失败并记录对齐错误字段（整任务失败、全额释放计费）。
func (s *Service) failAlignmentTask(ctx context.Context, task *model.AudioCaptionTask, msg, code, detail string) error {
	return s.failTaskWith(ctx, task, msg, code, 502, detail, map[string]any{
		"alignment_status":        model.AudioCaptionAlignmentFailed,
		"alignment_error_code":    code,
		"alignment_error_message": msg,
	})
}

func (s *Service) failTaskWith(ctx context.Context, task *model.AudioCaptionTask, msg, code string, _ int, detail string, extra map[string]any) error {
	if task == nil {
		return nil
	}
	now := time.Now()
	updates := map[string]any{
		"status": model.AudioCaptionStatusFailed, "error_code": code, "error_message": msg,
		"finished_at": now, "updated_at": now, "lease_expires_at": nil,
	}
	for k, v := range extra {
		updates[k] = v
	}
	res := s.db.WithContext(ctx).Model(&model.AudioCaptionTask{}).
		Where("id = ? AND status IN ?", task.ID, []string{model.AudioCaptionStatusQueued, model.AudioCaptionStatusRunning}).
		Updates(updates)
	if res.Error != nil {
		logger.L().Warn("音频标注任务失败状态落库失败", zap.String("task_id", task.ID), zap.Error(res.Error))
	}
	if detail != "" {
		logger.L().Warn("音频标注任务失败", zap.String("task_id", task.ID), zap.String("detail", detail))
	}
	if res.RowsAffected > 0 {
		if err := s.releaseBilling(context.WithoutCancel(ctx), task.BillingRef, 502, msg, task.ChannelID, task.AdapterID); err != nil {
			logger.L().Warn("音频标注失败释放计费失败", zap.String("task_id", task.ID), zap.Error(err))
		}
	}
	return nil
}

func (s *Service) loadBillingSession(ctx context.Context, billingRef string) (*billing.Session, *model.Usage, error) {
	usageID, err := strconv.ParseUint(strings.TrimSpace(billingRef), 10, 64)
	if err != nil || usageID == 0 {
		return nil, nil, errors.New("计费引用非法")
	}
	var usage model.Usage
	if err := s.db.WithContext(ctx).First(&usage, usageID).Error; err != nil {
		return nil, nil, err
	}
	sess := &billing.Session{UsageID: usage.ID, UserID: usage.UserID, KeyID: usage.KeyID, Frozen: usage.Frozen}
	return sess, &usage, nil
}

func (s *Service) releaseBilling(ctx context.Context, billingRef string, status int, reason string, channelID uint64, adapterID string) error {
	if strings.TrimSpace(billingRef) == "" {
		return nil
	}
	sess, usage, err := s.loadBillingSession(ctx, billingRef)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	if usage.Status != model.UsageStatusPending {
		return nil
	}
	if err := billing.New(s.db).Release(ctx, sess, billing.SettleInput{
		StatusCode: status, ChannelID: channelID, AdapterID: adapterID,
		ErrorMsg: reason, CallKind: billing.CallKindAsync,
	}); err != nil {
		if errors.Is(err, billing.ErrSessionClosed) || errors.Is(err, billing.ErrAlreadySettled) || errors.Is(err, billing.ErrUsageGone) {
			return nil
		}
		return err
	}
	return nil
}

func (s *Service) settleBilling(ctx context.Context, task *model.AudioCaptionTask, result *Result) error {
	if task == nil || strings.TrimSpace(task.BillingRef) == "" {
		return nil
	}
	sess, usage, err := s.loadBillingSession(ctx, task.BillingRef)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	if usage.Status != model.UsageStatusPending {
		return nil
	}
	in := billing.SettleInput{
		StatusCode: 200, CallKind: billing.CallKindAsync, UsageSource: "upstream",
		ChannelID: task.ChannelID, AdapterID: task.AdapterID, UpstreamRequestID: task.UpstreamTaskID,
	}
	if result != nil && result.SourceDurationMs > 0 {
		in.Usage = billing.Usage{AudioDurationSecs: ceilSecs(result.SourceDurationMs)}
	} else {
		fixed := sess.Frozen
		in.FixedCharge = &fixed
	}
	if _, err := billing.New(s.db).Settle(ctx, sess, in); err != nil {
		if errors.Is(err, billing.ErrSessionClosed) || errors.Is(err, billing.ErrAlreadySettled) || errors.Is(err, billing.ErrUsageGone) {
			return nil
		}
		return err
	}
	return nil
}

func ceilSecs(ms int64) int64 {
	if ms <= 0 {
		return 0
	}
	secs := ms / 1000
	if ms%1000 != 0 {
		secs++
	}
	return secs
}

func truncRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}
