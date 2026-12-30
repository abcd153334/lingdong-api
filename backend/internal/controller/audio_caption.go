package controller

import (
	"encoding/json"
	"strings"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/db"
	"lingdong-api/internal/gateway"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/relay"
	"lingdong-api/internal/service/audiocaption"
	"lingdong-api/internal/service/taskshell"
)

// AudioCaptionCreate 处理 POST /v1/audio/captions：结构化音频标注异步提交。
//
// 任务落专用 audio_caption_tasks（不复用 model.Task）；结果 JSON 原样写 result_text。
func AudioCaptionCreate(c *gin.Context) {
	k := relay.APIKeyOf(c)
	u := relay.UserOf(c)
	if k == nil || u == nil {
		gateway.FailDef(c, errs.InvalidAPIKey)
		return
	}
	body, ok := readJSONOnlyBody(c, errs.InvalidParam.Code, "音频标注端点只接受 application/json")
	if !ok {
		return
	}
	var payload struct {
		Model                  string `json:"model"`
		FileURL                string `json:"file_url"`
		ChannelID              []int  `json:"channel_id"`
		CaptionerEnabled       *bool  `json:"captioner_enabled"`
		AudioSeparationEnabled bool   `json:"audio_separation_enabled"`
		AudioSeparationMaxSpk  int    `json:"audio_separation_max_spk"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		gateway.FailDef(c, errs.InvalidParam)
		return
	}
	modelID := strings.TrimSpace(payload.Model)
	if modelID == "" {
		gateway.FailDef(c, errs.CanvasAudioCaptionModelMissing)
		return
	}
	fileURL := strings.TrimSpace(payload.FileURL)
	if fileURL == "" || (!strings.HasPrefix(fileURL, "http://") && !strings.HasPrefix(fileURL, "https://")) {
		gateway.FailDef(c, errs.CanvasAudioCaptionURLInvalid)
		return
	}
	rules := relay.LoadModelRules(modelID)
	if rules.AudioCaption == nil {
		gateway.FailDef(c, errs.CanvasAudioCaptionModelUnsupported)
		return
	}
	opts := audiocaption.Options{
		AudioSeparation:  payload.AudioSeparationEnabled,
		MaxSpeakers:      payload.AudioSeparationMaxSpk,
		ChannelIDs:       payload.ChannelID,
		CaptionerEnabled: payload.CaptionerEnabled,
	}
	taskRow, _, err := audiocaption.New(db.DB).Submit(c.Request.Context(), audiocaption.SubmitInput{
		UserID: k.UserID, ActorUserID: k.UserID, PayerUserID: k.UserID,
		KeyID: k.ID, Group: relay.EffectiveGroup(k, u), IP: c.ClientIP(),
		RequestID: strings.TrimSpace(c.GetHeader("Idempotency-Key")),
		ModelID:   modelID, FileURL: fileURL, Options: opts, Rules: *rules.AudioCaption,
	})
	if err != nil {
		if def, ok := errs.AsDef(err); ok {
			gateway.FailDef(c, def)
			return
		}
		gateway.FailDef(c, errs.CanvasAudioCaptionFailed)
		return
	}
	gateway.OK(c, taskshell.FlatOfAudioCaption(taskRow))
}

// audioCaptionTaskForGateway 取当前 API KEY 所属用户的专用音频标注任务。
func audioCaptionTaskForGateway(c *gin.Context, k *model.APIKey) (*model.AudioCaptionTask, bool) {
	if k == nil {
		return nil, false
	}
	ref := strings.TrimSpace(c.Param("id"))
	// 音频标注任务号是专用表的 ULID（26 位），不是普通任务的 task_ 前缀公开号；
	// 归属校验由 row.UserID 承担，这里只挡空值与明显非法长度。
	if len(ref) != 26 {
		return nil, false
	}
	row, ok := audiocaption.New(db.DB).Find(c.Request.Context(), ref)
	if !ok || row.UserID != k.UserID {
		return nil, false
	}
	return &row, true
}

// gatewayAudioCaptionFallback 处理 /v1/tasks/:id 系列对专用音频标注任务的读面。
func gatewayAudioCaptionFallback(c *gin.Context, k *model.APIKey, action string) bool {
	row, ok := audioCaptionTaskForGateway(c, k)
	if !ok {
		return false
	}
	switch action {
	case "get":
		gateway.OK(c, taskshell.FlatOfAudioCaption(row))
	case "artifacts":
		gateway.OK(c, taskshell.ArtifactList{TaskID: row.ID, Artifacts: []taskshell.Artifact{}})
	case "cancel":
		updated, err := audiocaption.New(db.DB).Cancel(c.Request.Context(), k.UserID, row.ID)
		if err != nil {
			if def, ok := errs.AsDef(err); ok {
				gateway.FailDef(c, def)
			} else {
				gateway.FailDef(c, errs.CanvasAudioCaptionFailed)
			}
			return true
		}
		gateway.OK(c, taskshell.FlatOfAudioCaption(updated))
	}
	return true
}
