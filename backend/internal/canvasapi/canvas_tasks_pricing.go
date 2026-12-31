package canvasapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"lingdong-api/internal/canvasmedia"
	"lingdong-api/internal/canvasreq"
	"lingdong-api/internal/collab/tasks"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcontract"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/relay"
	"lingdong-api/internal/service/task"
)

// canvasTaskPricingResolver 把画布统一任务内核接到既有模型契约与平台定价。
//
// 媒体生成复用 canvasmedia 草稿/取值、canvasreq 契约校验与 BuildBody、task.QuoteAsync
// 及 relay.QuoteSpeech（同一套计费口径）；非媒体任务（本地模型/ffmpeg/agent/previz/kiln）
// 不计费，仅返回 0 金额。
type canvasTaskPricingResolver struct{}

func (canvasTaskPricingResolver) Resolve(ctx context.Context, in tasks.PriceRequest) (tasks.PricedItem, error) {
	if in.Kind != model.CanvasTaskKindMediaGeneration {
		return tasks.PricedItem{AmountMicro: 0, Modality: in.Kind}, nil
	}
	mi, err := decodeCanvasMediaInput(in.Params)
	if err != nil {
		return tasks.PricedItem{}, errs.CanvasTaskInvalid.WithMessage("任务参数不合法")
	}
	if mi.EntryID == "" {
		mi.EntryID = in.ModelEntryID
	}
	if mi.MediaType == "" {
		mi.MediaType = in.MediaType
	}
	uid := in.PayerID
	if uid == 0 {
		uid = in.ActorID
	}
	if uid == 0 {
		uid = in.OwnerID
	}
	resolved, err := resolveCanvasModelForProject(ctx, uid, in.ProjectID, mi)
	if err != nil {
		return tasks.PricedItem{}, wrapCanvasPricingErr(err)
	}
	if resolved == nil || resolved.Entry.ModelID == "" {
		return tasks.PricedItem{}, errs.CanvasTaskInvalid.WithMessage("模型未解析到有效标识")
	}
	modelID := resolved.Entry.ModelID
	element := contractModel(modelID)
	if element == nil {
		return tasks.PricedItem{}, errs.CanvasTaskInvalid.WithMessage(fmt.Sprintf("模型 %s 缺少契约定义", modelID))
	}
	if err := checkMediaCapability(element, mi.MediaType); err != nil {
		return tasks.PricedItem{}, wrapCanvasPricingErr(err)
	}
	if err := filterCanvasOverrides(&mi, element); err != nil {
		return tasks.PricedItem{}, wrapCanvasPricingErr(err)
	}
	draft, err := buildCanvasDraft(mi)
	if err != nil {
		return tasks.PricedItem{}, wrapCanvasPricingErr(err)
	}
	if err := validateCanvasRefs(element, mi, draft); err != nil {
		return tasks.PricedItem{}, wrapCanvasPricingErr(err)
	}

	switch mi.MediaType {
	case "image":
		return quoteCanvasImage(ctx, *element, modelID, mi, draft)
	case "video":
		return quoteCanvasVideo(ctx, *element, modelID, draft)
	case "audio":
		jobType, err := audioJobTypeOf(*element)
		if err != nil {
			return tasks.PricedItem{}, wrapCanvasPricingErr(err)
		}
		if jobType == "music" {
			return quoteCanvasMusic(ctx, *element, modelID, draft)
		}
		return quoteCanvasTTS(modelID, *element, mi, draft, uid)
	default:
		return tasks.PricedItem{}, errs.CanvasTaskInvalid.WithMessage(fmt.Sprintf("不支持的媒体类型：%s", mi.MediaType))
	}
}

func decodeCanvasMediaInput(params map[string]any) (canvasMediaInput, error) {
	var mi canvasMediaInput
	if len(params) == 0 {
		return mi, errors.New("empty params")
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return mi, err
	}
	if err := json.Unmarshal(raw, &mi); err != nil {
		return mi, err
	}
	return mi, nil
}

// audioJobTypeOf 判定音频任务类型：同时具备音乐与 TTS 时按 TTS 走。
func audioJobTypeOf(element modelcontract.ModelElement) (string, error) {
	if element.Capabilities.Music != nil && element.Capabilities.TTS == nil {
		return "music", nil
	}
	if element.Capabilities.TTS != nil {
		return "tts", nil
	}
	if element.Capabilities.Music != nil {
		return "music", nil
	}
	return "", errs.CanvasTaskInvalid.WithMessage("模型不支持音频生成")
}

func quoteCanvasImage(ctx context.Context, element modelcontract.ModelElement, modelID string, mi canvasMediaInput, draft canvasmedia.Draft) (tasks.PricedItem, error) {
	maskURL := ""
	if mi.Mask != nil {
		maskURL = mi.Mask.Path
	}
	values, err := canvasmedia.ImageValues(element, canvasmedia.ImageRequest{
		Prompt:      mi.Prompt,
		Size:        mi.Size,
		AspectRatio: mi.Ratio,
		MaskURL:     maskURL,
		EditIntent:  mi.EditIntent,
		Images:      refURLs(mi.Images),
		Params:      draft.ParamOverrides,
	})
	if err != nil {
		return tasks.PricedItem{}, wrapCanvasPricingErr(err)
	}
	if issues := canvasreq.Validate(element, modelcontract.ImageGenerate, values); len(issues) > 0 {
		return tasks.PricedItem{}, errs.CanvasTaskInvalid.WithMessage(issues[0].Message)
	}
	body, _, err := canvasreq.BuildBody(element, modelcontract.ImageGenerate, values)
	if err != nil {
		return tasks.PricedItem{}, wrapCanvasPricingErr(err)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return tasks.PricedItem{}, errs.CanvasTaskInvalid.WithMessage("请求体序列化失败")
	}
	q, err := task.QuoteAsync(ctx, task.QuoteInput{
		Model: modelID, Body: raw, ExpectModality: "image",
		EndpointKey: "images/generations", Group: "default",
		// 画布图片走同步执行（relay.ExecuteCanvasImageNoBilling），能力预检按同步端点判定。
		Sync: true,
	})
	if err != nil {
		return tasks.PricedItem{}, wrapCanvasPricingErr(err)
	}
	return tasks.PricedItem{AmountMicro: q.AmountMicro, Snapshot: q.Snapshot, Modality: q.Modality}, nil
}

func quoteCanvasVideo(ctx context.Context, element modelcontract.ModelElement, modelID string, draft canvasmedia.Draft) (tasks.PricedItem, error) {
	values, err := canvasmedia.VideoValues(element, videoRequestOf(draft))
	if err != nil {
		return tasks.PricedItem{}, wrapCanvasPricingErr(err)
	}
	if issues := canvasreq.Validate(element, modelcontract.VideoSubmit, values); len(issues) > 0 {
		return tasks.PricedItem{}, errs.CanvasTaskInvalid.WithMessage(issues[0].Message)
	}
	body, _, err := canvasreq.BuildBody(element, modelcontract.VideoSubmit, values)
	if err != nil {
		return tasks.PricedItem{}, wrapCanvasPricingErr(err)
	}
	if draft.VideoMode != "" {
		body["video_mode"] = draft.VideoMode
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return tasks.PricedItem{}, errs.CanvasTaskInvalid.WithMessage("请求体序列化失败")
	}
	q, err := task.QuoteAsync(ctx, task.QuoteInput{
		Model: modelID, Body: raw, ExpectModality: "video",
		EndpointKey: "video/generations", Group: "default",
	})
	if err != nil {
		return tasks.PricedItem{}, wrapCanvasPricingErr(err)
	}
	return tasks.PricedItem{AmountMicro: q.AmountMicro, Snapshot: q.Snapshot, Modality: q.Modality}, nil
}

func quoteCanvasMusic(ctx context.Context, element modelcontract.ModelElement, modelID string, draft canvasmedia.Draft) (tasks.PricedItem, error) {
	values := canvasmedia.MusicValues(element, canvasmedia.MusicRequest{
		Prompt:       draft.Prompt,
		Lyrics:       draft.MusicLyrics,
		Tags:         draft.MusicStyleTags,
		Title:        draft.MusicTitle,
		Instrumental: intToBool(draft.MakeInstrumental),
		CustomMode:   intToBool(draft.CustomMode),
		Params:       draft.ParamOverrides,
	})
	if issues := canvasreq.Validate(element, modelcontract.MusicGenerate, values); len(issues) > 0 {
		return tasks.PricedItem{}, errs.CanvasTaskInvalid.WithMessage(issues[0].Message)
	}
	body, _, err := canvasreq.BuildBody(element, modelcontract.MusicGenerate, values)
	if err != nil {
		return tasks.PricedItem{}, wrapCanvasPricingErr(err)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return tasks.PricedItem{}, errs.CanvasTaskInvalid.WithMessage("请求体序列化失败")
	}
	q, err := task.QuoteAsync(ctx, task.QuoteInput{
		Model: modelID, Body: raw, ExpectModality: "music",
		EndpointKey: "audio/music/generations", Group: "default",
	})
	if err != nil {
		return tasks.PricedItem{}, wrapCanvasPricingErr(err)
	}
	return tasks.PricedItem{AmountMicro: q.AmountMicro, Snapshot: q.Snapshot, Modality: q.Modality}, nil
}

func quoteCanvasTTS(modelID string, element modelcontract.ModelElement, mi canvasMediaInput, draft canvasmedia.Draft, userID uint64) (tasks.PricedItem, error) {
	values := canvasmedia.TTSValues(element, canvasmedia.TTSRequest{
		Input:          mi.Prompt,
		Voice:          mi.Voice,
		Format:         mi.Format,
		Speed:          mi.Speed,
		ReferenceAudio: draft.ReferenceAudioURL,
		Params:         draft.ParamOverrides,
	})
	if issues := canvasreq.Validate(element, modelcontract.AudioSpeech, values); len(issues) > 0 {
		return tasks.PricedItem{}, errs.CanvasTaskInvalid.WithMessage(issues[0].Message)
	}
	body, _, err := canvasreq.BuildBody(element, modelcontract.AudioSpeech, values)
	if err != nil {
		return tasks.PricedItem{}, wrapCanvasPricingErr(err)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return tasks.PricedItem{}, errs.CanvasTaskInvalid.WithMessage("请求体序列化失败")
	}
	q, err := relay.QuoteSpeechForUser(modelID, raw, "default", userID)
	if err != nil {
		return tasks.PricedItem{}, wrapCanvasPricingErr(err)
	}
	return tasks.PricedItem{AmountMicro: q.AmountMicro, Snapshot: q.Snapshot, Modality: q.Modality}, nil
}

func wrapCanvasPricingErr(err error) error {
	if err == nil {
		return nil
	}
	var def errs.Def
	if errors.As(err, &def) {
		return err
	}
	return errs.CanvasTaskInvalid.WithMessage(err.Error())
}
