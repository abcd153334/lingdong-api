package canvasapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"lingdong-api/internal/canvasmedia"
	"lingdong-api/internal/canvasreq"
	"lingdong-api/internal/collab/blobs"
	"lingdong-api/internal/collab/events"
	"lingdong-api/internal/collab/tasks"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcontract"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/ulid"
	"lingdong-api/internal/relay"
	"lingdong-api/internal/service/artifactdelivery"
	"lingdong-api/internal/service/billing"
	"lingdong-api/internal/service/sessionkey"
	tasksvc "lingdong-api/internal/service/task"
)

/*
 * 统一任务内核（canvas_tasks）的媒体执行器。
 *
 * 执行语义：
 *   - 计费在创建批次时已「冻结」，执行器**只做无计费的真实调用**，
 *     成功后内核结算（Settle）、失败后内核退款（Refund），执行器自己绝不再扣一次。
 *   - 因此同步图/TTS 走 relay 的 NoBilling 入口，异步视频/音乐直接走 relay 提交，
 *     绕开平台 `task.Submit`（它自带冻结，会与内核重复扣费）。
 *   - 断点续跑靠 `exec_state`：已提交的异步任务只续轮询，不重复提交。
 */

// canvasTaskExec 是落 `canvas_tasks.exec_state` 的执行进度快照。
type canvasTaskExec struct {
	Phase          string `json:"phase,omitempty"` // submitting / submitted
	EndpointKey    string `json:"endpointKey,omitempty"`
	ModelID        string `json:"modelId,omitempty"`
	UpstreamModel  string `json:"upstreamModel,omitempty"`
	UpstreamTaskID string `json:"upstreamTaskId,omitempty"`
	AdapterID      string `json:"adapterId,omitempty"`
	ChannelID      uint64 `json:"channelId,omitempty"`
	KeyID          string `json:"keyId,omitempty"`
	SubKind        string `json:"subKind,omitempty"`
	Progress       int    `json:"progress,omitempty"`
}

const (
	canvasTaskLease         = 2 * time.Minute
	canvasTaskHeartbeatTick = 30 * time.Second
	canvasTaskPollTick      = 5 * time.Second
	canvasTaskExecTimeout   = 90 * time.Minute
	// canvasTaskDefaultConcurrency 是本进程同时执行的画布媒体任务上限。
	canvasTaskDefaultConcurrency = 4
)

func canvasTaskConcurrency() int {
	return canvasTaskDefaultConcurrency
}

// canvasTaskTypeOf 决定任务类型（image/video/tts/music）。
func canvasTaskTypeOf(prep *prepared, in canvasMediaInput) (string, error) {
	switch in.MediaType {
	case "image":
		return "image", nil
	case "video":
		return "video", nil
	case "audio":
		if prep.resolved.IsCloud {
			if prep.element == nil {
				return "", errors.New("模型契约不存在")
			}
			if prep.element.Capabilities.Music != nil && prep.element.Capabilities.TTS == nil {
				return "music", nil
			}
			return "tts", nil
		}
		if prep.resolved.Entry.Capability == "music" {
			return "music", nil
		}
		return "tts", nil
	default:
		return "", errors.New("不支持的媒体类型：" + in.MediaType)
	}
}

var (
	canvasTaskOnce   sync.Once
	canvasTaskSlots  chan struct{}
	canvasTaskWorker = "canvas-task-" + ulid.New()
)

func ensureCanvasTaskDispatcher() {
	canvasTaskOnce.Do(func() {
		canvasTaskSlots = make(chan struct{}, canvasTaskConcurrency())
	})
}

// KickCanvasTasks 在容量允许时认领并执行 media_generation 任务。
//
// 与媒体派发器一样只做「认领 + 起协程」：调用方是 worker 的 1s Job，必须快速返回。
func KickCanvasTasks(_ context.Context) {
	ensureCanvasTaskDispatcher()
	for {
		select {
		case canvasTaskSlots <- struct{}{}:
		default:
			return
		}
		view, err := taskService().Claim(context.Background(), canvasTaskWorker,
			[]string{model.CanvasTaskKindMediaGeneration}, canvasTaskLease)
		if err != nil || view == nil {
			<-canvasTaskSlots
			return
		}
		go func(v *tasks.TaskView) {
			defer func() { <-canvasTaskSlots }()
			// 单条任务的 panic 必须在本协程内吃掉：漏出去就是整个进程退出，
			// 正在执行的其它任务与全部 API 请求一起中断（与 worker 任务轮询同口径）。
			defer func() {
				if r := recover(); r != nil {
					logger.L().Error("画布媒体任务 panic（已隔离）",
						zap.Bool("canvas_task_panic", true), zap.String("task_id", v.ID),
						zap.Any("panic", r), zap.Stack("stack"))
					func() {
						defer func() { _ = recover() }()
						canvasTaskFail(v, "generation_failed", "生成失败，请稍后重试", false)
					}()
				}
			}()
			runCanvasTask(v)
		}(view)
	}
}

// ReapCanvasTasks 由 worker 周期调用：回收过期租约 + 结算补偿 + 清理过期 outbox。
func ReapCanvasTasks(ctx context.Context) {
	svc := taskService()
	_, _ = svc.ReapExpired(ctx, time.Now(), 50)
	_, _ = svc.RetryPendingSettlements(ctx, 20)
	if db.DB != nil {
		if _, err := events.PurgeProcessed(db.DB, time.Now().Add(-7*24*time.Hour)); err != nil {
			logger.L().Warn("协作 outbox 清理失败", zap.Error(err))
		}
		if err := cleanupExpiredRunEvents(ctx); err != nil {
			logger.L().Warn("助手运行事件清理失败", zap.Error(err))
		}
	}
}

func runCanvasTask(v *tasks.TaskView) {
	execCtx, cancel := context.WithTimeout(context.Background(), canvasTaskExecTimeout)
	defer cancel()

	// 心跳：租约被别的执行器抢走后立即取消本地执行，避免双跑。
	stop := make(chan struct{})
	go func() {
		ticker := time.NewTicker(canvasTaskHeartbeatTick)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if _, err := taskService().Heartbeat(context.Background(), v.ID, v.WorkerID, v.FenceToken, canvasTaskLease); err != nil {
					cancel()
					return
				}
			}
		}
	}()
	defer close(stop)

	var in canvasMediaInput
	if err := json.Unmarshal(v.Params, &in); err != nil {
		canvasTaskFail(v, "invalid_param", "任务参数不合法", false)
		return
	}
	if strings.TrimSpace(in.MediaType) == "" {
		in.MediaType = v.MediaType
	}
	if strings.TrimSpace(in.TaskID) == "" {
		in.TaskID = v.ID
	}
	if strings.TrimSpace(in.NodeID) == "" {
		in.NodeID = v.NodeID
	}

	var state canvasTaskExec
	if len(v.ExecState) > 0 {
		_ = json.Unmarshal(v.ExecState, &state)
	}

	// 断点：异步任务已提交 → 只续轮询，绝不重复提交（重复提交=上游多跑一次=白亏）。
	if state.Phase == "submitted" && state.UpstreamTaskID != "" {
		pollCanvasTask(execCtx, v, in, &state)
		return
	}

	prep, err := buildCanvasTaskExecution(execCtx, payerOf(v), in)
	if err != nil {
		canvasTaskFailErr(v, "invalid_param", "任务参数不合法", false, err.Error())
		return
	}
	if !prep.resolved.IsCloud {
		canvasTaskFail(v, "invalid_param", "网页端不支持自定义模型，请使用平台模型", false)
		return
	}

	switch in.MediaType {
	case "image":
		runCanvasTaskImage(execCtx, v, in, prep)
	case "audio":
		jobType, err := canvasTaskTypeOf(prep, in)
		if err != nil {
			canvasTaskFailErr(v, "invalid_param", "任务参数不合法", false, err.Error())
			return
		}
		if jobType == "music" {
			submitCanvasTaskAsync(execCtx, v, in, prep, &state, "audio/music/generations", "music")
		} else {
			runCanvasTaskTTS(execCtx, v, in, prep)
		}
	case "video":
		submitCanvasTaskAsync(execCtx, v, in, prep, &state, "video/generations", "video")
	default:
		canvasTaskFail(v, "invalid_param", "不支持的任务类型", false)
	}
}

// buildCanvasTaskExecution 是 prepareCanvasMedia 的无 gin 版本。
//
// 创建批次时参考素材已发布并回写进参数，执行器不再二次发布，只解析模型与草稿。
func buildCanvasTaskExecution(ctx context.Context, uid uint64, in canvasMediaInput) (*prepared, error) {
	key, err := sessionkey.Ensure(ctx, uid)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.VoiceLibraryID) != "" {
		return nil, errors.New("Web 端暂不支持本机音色库，请上传参考音频或使用契约音色")
	}
	resolved, err := resolveCanvasModelCtx(ctx, uid, in)
	if err != nil {
		return nil, err
	}
	element := contractModel(resolved.Entry.ModelID)
	if element == nil {
		return nil, errors.New("模型契约不存在，请稍后重试")
	}
	if err := checkMediaCapability(element, in.MediaType); err != nil {
		return nil, err
	}
	draft, err := buildCanvasDraft(in)
	if err != nil {
		return nil, err
	}
	return &prepared{key: key, element: element, resolved: resolved, draft: draft}, nil
}

func runCanvasTaskImage(ctx context.Context, v *tasks.TaskView, in canvasMediaInput, prep *prepared) {
	maskURL := ""
	if in.Mask != nil {
		maskURL = strings.TrimSpace(in.Mask.Path)
	}
	values, err := canvasmedia.ImageValues(*prep.element, canvasmedia.ImageRequest{
		Prompt:      in.Prompt,
		Size:        in.Size,
		AspectRatio: in.Ratio,
		MaskURL:     maskURL,
		EditIntent:  in.EditIntent,
		Images:      refURLs(in.Images),
		Params:      prep.draft.ParamOverrides,
	})
	if err != nil {
		canvasTaskFailErr(v, "invalid_param", "任务参数不合法", false, err.Error())
		return
	}
	if issues := canvasreq.Validate(*prep.element, modelcontract.ImageGenerate, values); len(issues) > 0 {
		canvasTaskFail(v, "invalid_param", issues[0].Message, false)
		return
	}
	body, _, err := canvasreq.BuildBody(*prep.element, modelcontract.ImageGenerate, values)
	if err != nil {
		canvasTaskFailErr(v, "invalid_param", "任务参数不合法", false, err.Error())
		return
	}
	raw, _, err := invokeCanvasNoBilling(ctx, payerOf(v), v.ProjectID, v.CreatedBy, v.ID, prep.key, "image", body)
	if err != nil {
		canvasTaskFail(v, canvasTaskErrCode(err), canvasTaskErrMessage(err), false)
		return
	}
	var resp struct {
		Data []struct {
			URL     string `json:"url"`
			B64JSON string `json:"b64_json"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &resp) != nil || len(resp.Data) == 0 {
		canvasTaskFail(v, "generation_empty_result", "图片生成未返回结果，请重新生成", false)
		return
	}
	dir := draftOutputDir(in)
	results := make([]canvasmedia.Result, 0, len(resp.Data))
	for _, item := range resp.Data {
		var res canvasmedia.Result
		var mErr error
		if strings.TrimSpace(item.B64JSON) != "" {
			data, decErr := base64.StdEncoding.DecodeString(item.B64JSON)
			if decErr != nil {
				canvasTaskFail(v, "generation_save_failed", "生成结果数据损坏，请重新生成", false)
				return
			}
			res, mErr = materializeCanvasResultWithRetry(ctx, func() (canvasmedia.Result, error) {
				return canvasmedia.MaterializeTaskBytes(ctx, db.DB, payerOf(v), v.ProjectID, v.ID, dir, len(results), "image/png", data)
			})
		} else {
			res, mErr = materializeCanvasResultWithRetry(ctx, func() (canvasmedia.Result, error) {
				return canvasmedia.MaterializeTaskURLKind(ctx, db.DB, payerOf(v), v.ProjectID, v.ID, dir, len(results), "", item.URL, "image")
			})
		}
		if mErr != nil {
			message := "生成已完成但素材保存失败，请稍后重试"
			if !artifactdelivery.IsRetryable(mErr) {
				message = "生成已完成但素材保存失败，请重新生成"
			}
			canvasTaskFailErr(v, "generation_save_failed", message, false, mErr.Error())
			return
		}
		results = append(results, res)
	}
	canvasTaskComplete(v, results)
}

func runCanvasTaskTTS(ctx context.Context, v *tasks.TaskView, in canvasMediaInput, prep *prepared) {
	values := canvasmedia.TTSValues(*prep.element, canvasmedia.TTSRequest{
		Input:          in.Prompt,
		Voice:          in.Voice,
		Format:         in.Format,
		Speed:          in.Speed,
		ReferenceAudio: prep.draft.ReferenceAudioURL,
		Params:         prep.draft.ParamOverrides,
	})
	if issues := canvasreq.Validate(*prep.element, modelcontract.AudioSpeech, values); len(issues) > 0 {
		canvasTaskFail(v, "invalid_param", issues[0].Message, false)
		return
	}
	body, _, err := canvasreq.BuildBody(*prep.element, modelcontract.AudioSpeech, values)
	if err != nil {
		canvasTaskFailErr(v, "invalid_param", "任务参数不合法", false, err.Error())
		return
	}
	raw, mime, err := invokeCanvasNoBilling(ctx, payerOf(v), v.ProjectID, v.CreatedBy, v.ID, prep.key, "tts", body)
	if err != nil {
		canvasTaskFail(v, canvasTaskErrCode(err), canvasTaskErrMessage(err), false)
		return
	}
	result, err := materializeCanvasResultWithRetry(ctx, func() (canvasmedia.Result, error) {
		return canvasmedia.MaterializeTaskBytes(ctx, db.DB, payerOf(v), v.ProjectID, v.ID, draftOutputDir(in), 0, mime, raw)
	})
	if err != nil {
		message := "生成已完成但素材保存失败，请稍后重试"
		if !artifactdelivery.IsRetryable(err) {
			message = "生成已完成但素材保存失败，请重新生成"
		}
		canvasTaskFailErr(v, "generation_save_failed", message, false, err.Error())
		return
	}
	canvasTaskComplete(v, []canvasmedia.Result{result})
}

// submitCanvasTaskAsync 构建异步请求体，按候选渠道 failover 提交，成功后转轮询。
func submitCanvasTaskAsync(ctx context.Context, v *tasks.TaskView, in canvasMediaInput, prep *prepared, state *canvasTaskExec, endpointKey, modality string) {
	body, err := canvasTaskAsyncBody(prep, in, modality)
	if err != nil {
		canvasTaskFailErr(v, "invalid_param", canvasParamMessage(err), false, err.Error())
		return
	}
	raw, err := json.Marshal(body)
	if err != nil {
		canvasTaskFailErr(v, "invalid_param", "任务参数不合法", false, err.Error())
		return
	}
	var req *tasksvc.SubmitRequest
	if modality == "video" {
		req, err = tasksvc.ParseVideoSubmit(raw)
	} else {
		req, err = tasksvc.ParseSubmit(raw)
	}
	if err != nil {
		canvasTaskFailErr(v, "invalid_param", canvasParamMessage(err), false, err.Error())
		return
	}
	quote, err := tasksvc.QuoteAsync(ctx, tasksvc.QuoteInput{
		Model: req.Model, Body: raw, ExpectModality: modality, EndpointKey: endpointKey, Group: "default",
	})
	if err != nil {
		canvasTaskFailErr(v, "invalid_param", canvasParamMessage(err), false, err.Error())
		return
	}
	allowsAuto := billing.AllowsAutoDuration(quote.Snapshot.SpecPrice)

	state.Phase = "submitting"
	state.ModelID = req.Model
	state.EndpointKey = endpointKey
	if err := taskService().UpdateExecState(ctx, v.ID, v.WorkerID, v.FenceToken, state); err != nil {
		return // fenced/取消：不再提交
	}

	candidates, err := relay.SelectCandidates(req.Model, "default")
	if err != nil || len(candidates) == 0 {
		canvasTaskFail(v, "generation_unavailable", "生成服务暂不可用，请稍后重试", true)
		return
	}
	var lastErr error
	var lastCallerErr error
	for _, cand := range candidates {
		if cand.Channel == nil || !relay.TaskEndpointSupported(cand.AdapterID, endpointKey) {
			continue
		}
		ta, ok := relay.GetTaskAdapter(cand.AdapterID)
		if !ok {
			continue
		}
		ref, pickErr := relay.PickKey(cand.Channel, nil)
		if pickErr != nil {
			lastErr = pickErr
			continue
		}
		submitBody := req.Body
		if len(submitBody) == 0 {
			submitBody = raw
		}
		sreq := &relay.TaskSubmitRequest{
			UpstreamModel:         cand.UpstreamModel,
			UpstreamModelExplicit: cand.UpstreamModelExplicit,
			ModelID:               req.Model,
			// 必须转发 ParseVideoSubmit/ParseSubmit 归一后的请求体：
			// 原始 raw 里还是契约别名（如 reference_images），适配器只认折叠后的 input_reference，
			// 直接传 raw 会让 Muse 等适配器误判「没有参考图」。
			Body:         submitBody,
			Kind:         req.Params.Kind,
			AutoDuration: req.Params.SecondsAuto && allowsAuto,
			OmitDuration: req.Params.SecondsAuto && !allowsAuto,
			Seconds:      req.Params.Seconds,
			EndpointKey:  endpointKey,
		}
		cfg := relay.ChannelConfigFor(cand.Channel, ref.Key)
		upstreamID, subErr := relay.SubmitTaskOf(ctx, cand.AdapterID, ta, cfg, sreq)
		if subErr != nil {
			relay.RecordChannelAttempt(cand.Channel, ref, subErr)
			// 提交结果歧义：换渠道重投纯亏损（上游可能已建单），停止并提示手动重试。
			if relay.IsAmbiguousSubmit(subErr) {
				canvasTaskFail(v, "generation_result_unknown", "提交结果未知，请稍后确认生成结果后再重试", false)
				return
			}
			// 内容审核拒绝：换渠道也不会通过，直接给出可读原因。
			if relay.IsContentError(subErr) {
				canvasTaskFailErr(v, "invalid_param", relay.TaskUserMessage(subErr), false, subErr.Error())
				return
			}
			// 调用方参数错：同一模型若还有候选渠道，先尝试其他渠道（不同渠道能力可能更宽），
			// 全部候选都拒绝后再把具体参数原因返回给用户；单候选保持快速失败。
			if errors.Is(subErr, relay.ErrCallerParam) {
				lastCallerErr = subErr
				lastErr = subErr
				continue
			}
			lastErr = subErr
			continue
		}
		state.Phase = "submitted"
		state.UpstreamTaskID = upstreamID
		state.AdapterID = cand.AdapterID
		state.ChannelID = cand.Channel.ID
		state.KeyID = ref.ID
		state.UpstreamModel = cand.UpstreamModel
		state.SubKind = sreq.SubKind
		if err := taskService().UpdateExecState(ctx, v.ID, v.WorkerID, v.FenceToken, state); err != nil {
			return // fenced：已提交的任务由新执行器按 exec_state 续轮询
		}
		pollCanvasTask(ctx, v, in, state)
		return
	}
	if lastErr != nil {
		logger.L().Warn("画布媒体任务提交失败", zap.String("task_id", v.ID), zap.Error(lastErr))
	}
	switch {
	case relay.IsQuotaError(lastErr) || relay.IsQuotaError(lastCallerErr):
		canvasTaskFail(v, "upstream_quota", "模型服务额度暂时不足，请稍后重试", true)
	case lastCallerErr != nil:
		canvasTaskFail(v, "invalid_param", relay.TaskUserMessage(lastCallerErr), false)
	default:
		canvasTaskFail(v, "generation_unavailable", "生成服务暂不可用，请稍后重试", true)
	}
}

// pollCanvasTask 轮询上游异步任务直到终态，成功则物化产物并结算。
func pollCanvasTask(ctx context.Context, v *tasks.TaskView, in canvasMediaInput, state *canvasTaskExec) {
	var ch model.Channel
	if err := db.DB.WithContext(ctx).First(&ch, state.ChannelID).Error; err != nil {
		canvasTaskFail(v, "generation_unavailable", "生成服务暂不可用，请重新生成", false)
		return
	}
	ta, ok := relay.GetTaskAdapter(state.AdapterID)
	if !ok {
		canvasTaskFail(v, "generation_unavailable", "生成服务暂不可用，请重新生成", false)
		return
	}
	ticker := time.NewTicker(canvasTaskPollTick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return // 租约丢失或超时：交由回收器续跑，不在这里写终态
		case <-ticker.C:
		}
		ref, err := relay.PickKey(&ch, nil)
		if err != nil {
			continue // 暂时取不到可用密钥：继续等下一轮
		}
		cfg := relay.ChannelConfigFor(&ch, ref.Key)
		st, err := relay.PollTaskOf(ctx, ta, cfg, &relay.TaskPollRequest{
			UpstreamTaskID: state.UpstreamTaskID, SubKind: state.SubKind,
		})
		if err != nil {
			continue // 暂时性错误：继续轮询
		}
		switch st.Status {
		case "succeeded":
			materializeCanvasTaskResult(ctx, v, in, st)
			return
		case "failed":
			if strings.TrimSpace(st.Error) != "" {
				logger.L().Warn("画布媒体任务上游失败",
					zap.String("task_id", v.ID), zap.String("reason", st.Error))
			}
			canvasTaskFail(v, "generation_failed", "生成失败，请重新生成", false)
			return
		case "canceled":
			canvasTaskFail(v, "generation_canceled", "生成任务已取消", false)
			return
		}
		if st.Progress > 0 && st.Progress != state.Progress {
			state.Progress = st.Progress
			_ = taskService().UpdateExecState(ctx, v.ID, v.WorkerID, v.FenceToken, state)
		}
	}
}

// materializeCanvasResultWithRetry 对产物入库做短重试；分类统一由 artifactdelivery 决定。
func materializeCanvasResultWithRetry(ctx context.Context, run func() (canvasmedia.Result, error)) (canvasmedia.Result, error) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return canvasmedia.Result{}, ctx.Err()
			case <-time.After(time.Duration(attempt) * time.Second):
			}
		}
		res, err := run()
		if err == nil {
			return res, nil
		}
		lastErr = err
		if !artifactdelivery.IsRetryable(err) {
			return canvasmedia.Result{}, err
		}
	}
	return canvasmedia.Result{}, lastErr
}

func materializeCanvasTaskResult(ctx context.Context, v *tasks.TaskView, in canvasMediaInput, st *relay.TaskStatus) {
	dir := draftOutputDir(in)
	links := st.NormalizedResultURLs()
	results := make([]canvasmedia.Result, 0, len(links)+1)
	for _, link := range links {
		res, err := materializeCanvasResultWithRetry(ctx, func() (canvasmedia.Result, error) {
			return canvasmedia.MaterializeTaskURLKind(ctx, db.DB, payerOf(v), v.ProjectID, v.ID, dir, len(results), "", link, in.MediaType)
		})
		if err != nil {
			canvasTaskFailMaterialize(v, err)
			return
		}
		results = append(results, res)
	}
	if strings.TrimSpace(st.ResultText) != "" {
		res, err := materializeCanvasResultWithRetry(ctx, func() (canvasmedia.Result, error) {
			return canvasmedia.MaterializeTaskBytes(ctx, db.DB, payerOf(v), v.ProjectID, v.ID, dir, len(results), "text/plain", []byte(st.ResultText))
		})
		if err != nil {
			canvasTaskFailMaterialize(v, err)
			return
		}
		results = append(results, res)
	}
	if len(results) == 0 {
		canvasTaskFail(v, "generation_empty_result", "生成任务未返回结果，请重新生成", false)
		return
	}
	canvasTaskComplete(v, results)
}

// canvasTaskAsyncBody 使用同一套「草稿 → 契约值 → 请求体」投影。
func canvasTaskAsyncBody(prep *prepared, in canvasMediaInput, modality string) (map[string]any, error) {
	if modality == "video" {
		values, err := canvasmedia.VideoValues(*prep.element, videoRequestOf(prep.draft))
		if err != nil {
			return nil, err
		}
		if issues := canvasreq.Validate(*prep.element, modelcontract.VideoSubmit, values); len(issues) > 0 {
			return nil, errors.New(issues[0].Message)
		}
		body, _, err := canvasreq.BuildBody(*prep.element, modelcontract.VideoSubmit, values)
		if err != nil {
			return nil, err
		}
		// 视频模式是控制字段：不进契约、不转发上游，平台入口只做形状校验与计费归类。
		if prep.draft.VideoMode != "" {
			body["video_mode"] = prep.draft.VideoMode
		}
		return body, nil
	}
	values := canvasmedia.MusicValues(*prep.element, canvasmedia.MusicRequest{
		Prompt:       prep.draft.Prompt,
		Lyrics:       prep.draft.MusicLyrics,
		Tags:         prep.draft.MusicStyleTags,
		Title:        prep.draft.MusicTitle,
		Instrumental: intToBool(prep.draft.MakeInstrumental),
		CustomMode:   intToBool(prep.draft.CustomMode),
		Params:       prep.draft.ParamOverrides,
	})
	if issues := canvasreq.Validate(*prep.element, modelcontract.MusicGenerate, values); len(issues) > 0 {
		return nil, errors.New(issues[0].Message)
	}
	body, _, err := canvasreq.BuildBody(*prep.element, modelcontract.MusicGenerate, values)
	if err != nil {
		return nil, err
	}
	return body, nil
}

// invokeCanvasNoBilling 走 relay 的无计费同步入口（图片/语音）。
//
// 执行器没有 gin 上下文：用入参重建审计上下文，并显式注入 controller 依赖的记录。
func payerOf(v *tasks.TaskView) uint64 {
	if v != nil && v.PayerUserID != 0 {
		return v.PayerUserID
	}
	if v != nil {
		return v.CreatedBy
	}
	return 0
}

func invokeCanvasNoBilling(ctx context.Context, uid uint64, projectID string, actorID uint64, operationID string, key *model.APIKey, kind string, body map[string]any) ([]byte, string, error) {
	var user model.User
	if err := db.DB.WithContext(ctx).First(&user, uid).Error; err != nil {
		return nil, "", err
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, "", err
	}
	rec := httptest.NewRecorder()
	inner, _ := gin.CreateTestContext(rec)
	inner.Request = &http.Request{
		Method: http.MethodPost,
		Header: http.Header{},
		Body:   io.NopCloser(bytes.NewReader(raw)), ContentLength: int64(len(raw)),
		URL: &url.URL{Path: "/"},
	}
	inner.Request.Header.Set("Content-Type", "application/json")
	inner.Request.Header.Set("X-Request-Id", "canvas-task-"+operationID)
	inner.Set("api_key_record", key)
	inner.Set("user_record", &user)
	inner.Set("user_id", uid)
	inner.Set("key_id", key.ID)
	inner.Set("project_id", projectID)
	inner.Set("actor_user_id", actorID)
	inner.Set("canvas_operation_id", operationID)
	switch kind {
	case "image":
		relay.ExecuteCanvasImageNoBilling(inner)
	case "tts":
		relay.ExecuteCanvasSpeechNoBilling(inner)
	default:
		return nil, "", errs.InvalidParam
	}
	if rec.Code >= http.StatusBadRequest {
		return nil, "", &upstreamError{status: rec.Code, message: upstreamMessage(rec.Body.Bytes())}
	}
	mime := strings.TrimSpace(strings.Split(rec.Header().Get("Content-Type"), ";")[0])
	return rec.Body.Bytes(), mime, nil
}

func canvasTaskComplete(v *tasks.TaskView, results []canvasmedia.Result) {
	// 先写项目路径索引与节点输出投影，再由内核落任务终态并广播。
	// 投影失败不得静默成功结算：任务按保存失败结束（走失败/退款路径），避免已扣费但产物不可用。
	if err := registerCanvasTaskOutputs(v, results); err != nil {
		logger.L().Warn("画布任务产物投影失败",
			zap.String("task_id", v.ID), zap.Error(err))
		canvasTaskFail(v, "generation_save_failed", "生成已完成但素材保存失败，请稍后重试", false)
		return
	}
	raw, err := json.Marshal(results)
	if err != nil {
		canvasTaskFail(v, "generation_save_failed", "生成结果保存失败，请稍后重试", false)
		return
	}
	// 终态写入用独立 context：执行 ctx 可能已因超时/取消失效。
	if _, err := taskService().Complete(context.Background(), v.ID, v.WorkerID, v.FenceToken, raw); err != nil {
		logger.L().Warn("画布任务终态写入失败",
			zap.String("task_id", v.ID), zap.Int64("fence", v.FenceToken), zap.Error(err))
	}
}

// registerCanvasTaskOutputs 把产物写入项目路径索引与节点输出投影（服务端只读真相）。
// 在途任务产物使用 allow-over 配额模式：已准入任务不因配额/未开通丢结果。
func registerCanvasTaskOutputs(v *tasks.TaskView, results []canvasmedia.Result) error {
	ctx := context.Background()
	svc := blobs.NewService(db.DB)
	for _, res := range results {
		if res.BlobID == "" {
			continue
		}
		if _, err := svc.PutPathAllowOverQuota(ctx, v.ProjectID, res.Path, "file", res.BlobID, v.CreatedBy, 0); err != nil {
			return err
		}
		if strings.TrimSpace(v.NodeID) == "" {
			continue
		}
		port := canvasmedia.OutputPortOf(res.MimeType)
		if _, err := svc.UpsertOutputAllowOverQuota(ctx, v.ProjectID, v.NodeID, port, res.Path, res.BlobID, res.MimeType, v.ID); err != nil {
			return err
		}
	}
	return nil
}

func canvasTaskFail(v *tasks.TaskView, code, message string, retryable bool) {
	_, _ = taskService().Fail(context.Background(), v.ID, v.WorkerID, v.FenceToken, code, message, retryable)
}

// canvasTaskFailMaterialize 按交付错误分类结束/重排异步画布任务。
// 瞬时/存储/配置故障保持可重试，不诱导用户重新生成；仅上游源永久失败才终态失败。
func canvasTaskFailMaterialize(v *tasks.TaskView, err error) {
	if artifactdelivery.IsRetryable(err) {
		canvasTaskFailErr(v, "generation_save_retry", "生成已完成，素材保存暂时失败，系统将自动重试", true, err.Error())
		return
	}
	canvasTaskFailErr(v, "generation_save_failed", "生成已完成但素材保存失败，请重新生成", false, err.Error())
}

// canvasTaskFailErr 记录内部原始原因（日志）并以 L1 用户安全文案结束任务。
func canvasTaskFailErr(v *tasks.TaskView, code, message string, retryable bool, detail string) {
	if strings.TrimSpace(detail) != "" {
		logger.L().Warn("画布媒体任务失败",
			zap.String("task_id", v.ID), zap.String("error_code", code), zap.String("detail", detail))
	}
	canvasTaskFail(v, code, message, retryable)
}

// canvasParamMessage 把本地参数问题投影成 L1 安全文案：可读短句直接透出，否则回退通用文案。
func canvasParamMessage(err error) string {
	if err != nil {
		if safe := relay.TaskUserMessage(err); safe != "" {
			return safe
		}
		if relay.IsUserSafeMessage(err.Error()) {
			return strings.TrimSpace(err.Error())
		}
	}
	return "任务参数不合法"
}

// canvasTaskErrCode/Message 把同步入口的上游错误投影成任务失败信息（对用户只回 L1）。
func canvasTaskErrCode(err error) string {
	var ue *upstreamError
	if errors.As(err, &ue) {
		if ue.status == http.StatusTooManyRequests {
			return "rate_limited"
		}
		if ue.status >= http.StatusInternalServerError {
			return "generation_failed"
		}
		return "invalid_param"
	}
	return "generation_failed"
}

func canvasTaskErrMessage(err error) string {
	var ue *upstreamError
	if errors.As(err, &ue) {
		switch {
		case ue.status == http.StatusTooManyRequests:
			return "请求过于频繁，请稍后重试"
		case ue.status == http.StatusBadRequest || ue.status == http.StatusUnprocessableEntity:
			return "请求内容未被接受，请调整后重试"
		case ue.status == http.StatusUnauthorized || ue.status == http.StatusForbidden:
			return "模型服务暂时不可用，请稍后重试"
		default:
			return "模型服务暂时无法处理，请稍后重试"
		}
	}
	return "生成失败，请稍后重试"
}
