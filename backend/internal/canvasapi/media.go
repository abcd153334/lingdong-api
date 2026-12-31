package canvasapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"net/http"
	"path"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"lingdong-api/internal/canvasmedia"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcontract"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/service/contract"
	"lingdong-api/internal/service/sessionkey"
	"lingdong-api/internal/usermodel"
)

// canvasMediaInput 是 `NodeMediaGenerateInput` 的服务端投影。
type canvasMediaInput struct {
	MediaType       string            `json:"mediaType"`
	TaskID          string            `json:"taskId"`
	Slot            string            `json:"slot"`
	EntryID         string            `json:"entryId"`
	ProviderID      string            `json:"providerId"`
	ModelID         string            `json:"modelId"`
	Prompt          string            `json:"prompt"`
	OutputDirectory string            `json:"outputDirectory"`
	CanvasPath      string            `json:"canvasPath"`
	NodeID          string            `json:"nodeId"`
	NodeLabel       string            `json:"nodeLabel"`
	BatchID         string            `json:"batchId"`
	Ratio           string            `json:"ratio"`
	Size            string            `json:"size"`
	Duration        *int              `json:"duration"`
	Resolution      string            `json:"resolution"`
	GenerateAudio   *bool             `json:"generateAudio"`
	Mode            any               `json:"mode"`
	Images          []canvasmedia.Ref `json:"images"`
	Mask            *canvasmedia.Ref  `json:"mask"`
	EditIntent      bool              `json:"editIntent"`
	Videos          []canvasmedia.Ref `json:"videos"`
	Audios          []canvasmedia.Ref `json:"audios"`
	FirstFrame      *canvasmedia.Ref  `json:"firstFrame"`
	LastFrame       *canvasmedia.Ref  `json:"lastFrame"`
	Voice           string            `json:"voice"`
	Speed           *float64          `json:"speed"`
	Format          string            `json:"format"`
	VoiceLibraryID  string            `json:"voiceLibraryId"`
	ReferenceAudio  *canvasmedia.Ref  `json:"referenceAudio"`
	ParamOverrides  map[string]any    `json:"paramOverrides"`
	Other           map[string]any    `json:"other"`
}

// prepared 是一次生成请求的公共前置（密钥/契约/草稿）。
type prepared struct {
	key *model.APIKey
	// element 是云端契约元素（自定义模型已清退，恒非空）。
	element  *modelcontract.ModelElement
	resolved *usermodel.Resolved
	draft    canvasmedia.Draft
}

// prepareCanvasMedia 完成「解析模型 → 取契约/校验能力/张数 → 发布参考素材 → 生成草稿」。
//
// 入队阶段一次完成：Request 快照里存的是**已发布 URL**，执行器不再二次发布。
// 排队 TTL（30 分钟）小于上传保留期（24 小时），保证派发时引用仍有效。
func prepareCanvasMedia(c *gin.Context, uid uint64, p *model.CanvasProject, in *canvasMediaInput) (*prepared, error) {
	key, err := sessionkey.Ensure(c.Request.Context(), uid)
	if err != nil {
		return nil, err
	}
	// 本机音色库是桌面专属（IndexTTS 本地运行），Web 不伪造入口。
	if strings.TrimSpace(in.VoiceLibraryID) != "" {
		return nil, errors.New("Web 端暂不支持本机音色库，请上传参考音频或使用契约音色")
	}

	resolved, err := resolveCanvasModelForProject(c.Request.Context(), uid, p.ID, *in)
	if err != nil {
		return nil, err
	}
	in.EntryID = resolved.Entry.ID
	element := contractModel(resolved.Entry.ModelID)
	if element == nil {
		return nil, errors.New("模型契约不存在，请稍后重试")
	}
	if err := checkMediaCapability(element, in.MediaType); err != nil {
		return nil, err
	}
	// 先解析草稿（模式 + 有效素材）再校验，最后发布：超限或模型不支持时不白传素材。
	// 校验对象必须是**解析后的草稿**：i2v 允许只有 firstFrame、首尾帧的
	// referenceImages.max 可能为 0，按原始入参列表判定会误杀/误放。
	preview, err := buildCanvasDraft(*in)
	if err != nil {
		return nil, err
	}
	if err := validateCanvasRefs(element, *in, preview); err != nil {
		return nil, err
	}
	if err := validateMaskGeometry(c.Request.Context(), uid, p.ID, *in); err != nil {
		return nil, err
	}
	if err := filterCanvasOverrides(in, element); err != nil {
		return nil, err
	}

	published, err := publishRefs(c, uid, p.ID, key.ID, *in)
	if err != nil {
		return nil, err
	}
	in.Images, in.FirstFrame, in.LastFrame = published.Images, published.First, published.Last
	in.Mask = published.Mask
	in.Videos, in.Audios = published.Videos, published.Audios
	in.ReferenceAudio = published.ReferenceAudio

	draft, err := buildCanvasDraft(*in)
	if err != nil {
		return nil, err
	}
	return &prepared{key: key, element: element, resolved: resolved, draft: draft}, nil
}

// filterCanvasOverrides 按模型声明拒绝未声明的自定义参数。
//
// 桌面 `CanvasMediaService.filterOverrides` 会直接报错；Web 若只告警并静默丢弃，
// 用户会以为参数已生效。属于入队前校验，失败不建队列行（与桌面同口径）。
func filterCanvasOverrides(in *canvasMediaInput, element *modelcontract.ModelElement) error {
	raw := in.ParamOverrides
	if raw == nil {
		raw = in.Other
	}
	if len(raw) == 0 {
		return nil
	}
	allowed := make(map[string]struct{})
	if element != nil {
		for _, param := range element.Params {
			allowed[param.Key] = struct{}{}
		}
	}
	invalid := make([]string, 0, len(raw))
	for key := range raw {
		if _, ok := allowed[key]; !ok {
			invalid = append(invalid, key)
		}
	}
	if len(invalid) == 0 {
		return nil
	}
	sort.Strings(invalid)
	return fmt.Errorf("当前模型不支持自定义参数：%s；请先查询该模型的 rules", strings.Join(invalid, "、"))
}

// buildCanvasDraft 是入队与执行共用的草稿构建入口。
func buildCanvasDraft(in canvasMediaInput) (canvasmedia.Draft, error) {
	return canvasmedia.BuildDraft(canvasmedia.GenerateInput{
		MediaType: in.MediaType, Prompt: in.Prompt, NodeID: in.NodeID,
		OutputDirectory: in.OutputDirectory, Ratio: in.Ratio, Duration: in.Duration,
		Resolution: in.Resolution, GenerateAudio: in.GenerateAudio, Mode: in.Mode,
		Images: in.Images, Mask: in.Mask, Videos: in.Videos, Audios: in.Audios,
		FirstFrame: in.FirstFrame, LastFrame: in.LastFrame,
		ReferenceAudio: in.ReferenceAudio,
		ParamOverrides: in.ParamOverrides, Other: in.Other,
	})
}

// videoRequestOf 把草稿转成 wire 输入：Image 是首图，FirstFrame/LastFrame 只在首尾帧模式出现。
// 最终字段落位由 `canvasmedia.ResolveVideoWire` 按模式决定（i2v/多参考走 image）。
func videoRequestOf(draft canvasmedia.Draft) canvasmedia.VideoRequest {
	refs := draft.RawRefs
	req := canvasmedia.VideoRequest{
		Prompt:        draft.Prompt,
		Seconds:       draft.DurationSec,
		Resolution:    draft.VideoResolution,
		AspectRatio:   draft.AspectRatio,
		VideoMode:     draft.VideoMode,
		GenerateAudio: draft.GenerateAudioOverride,
		Params:        draft.ParamOverrides,
	}
	if len(refs) > 0 {
		req.Image = refs[0]
	}
	if draft.VideoMode == "first_last_frame" {
		if len(refs) > 0 {
			req.FirstFrame = refs[0]
		}
		if draft.LastFrameRawRef != nil {
			req.LastFrame = *draft.LastFrameRawRef
		}
	}
	if len(refs) > 1 {
		req.ReferenceImages = refs[1:]
	}
	for _, item := range draft.ReferenceVideoSources {
		if item.URL != "" {
			req.ReferenceVideos = append(req.ReferenceVideos, item.URL)
		}
	}
	for _, item := range draft.ReferenceAudioSources {
		if item.URL != "" {
			req.ReferenceAudios = append(req.ReferenceAudios, item.URL)
		}
	}
	return req
}

// upstreamError 是平台媒体入口返回的非 2xx：保留状态码与上游文案，供调用方给可读错误。
type upstreamError struct {
	status  int
	message string
}

func (e *upstreamError) Error() string {
	if e.message == "" {
		return fmt.Sprintf("模型服务返回 HTTP %d", e.status)
	}
	return fmt.Sprintf("模型服务返回 HTTP %d：%s", e.status, e.message)
}

// upstreamMessage 从标准信封 `{code,message,error_code,data}` 取可读文案（截断），
// 不把上游完整响应体写进日志/响应。
func upstreamMessage(raw []byte) string {
	var envelope struct {
		Message string `json:"message"`
		Error   struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return ""
	}
	text := strings.TrimSpace(envelope.Message)
	if text == "" {
		text = strings.TrimSpace(envelope.Error.Message)
	}
	runes := []rune(text)
	if len(runes) > 512 {
		return string(runes[:512]) + "…"
	}
	return text
}

// failMediaErr 媒体上游失败统一 502 + L1 用户安全文案；原始 status/detail 只写日志。
func failMediaErr(c *gin.Context, err error) {
	var upstream *upstreamError
	if errors.As(err, &upstream) {
		logger.L().Warn("画布媒体生成失败",
			zap.String("request_id", strings.TrimSpace(c.GetHeader("X-Request-Id"))),
			zap.Int("status", upstream.status),
			zap.String("detail", upstream.message))
		response.FailDefMsg(c, errs.UserAIProviderError, upstreamStatusMessage(upstream.status))
		return
	}
	failErr(c, err)
}

func upstreamStatusMessage(status int) string {
	switch {
	case status == http.StatusTooManyRequests:
		return "请求过于频繁，请稍后重试"
	case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity:
		return "请求内容未被接受，请调整后重试"
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return "模型服务暂时不可用，请稍后重试"
	default:
		return "模型服务暂时无法处理，请稍后重试"
	}
}

func draftOutputDir(in canvasMediaInput) string {
	return canvasmedia.OutputDirectory(canvasmedia.GenerateInput{OutputDirectory: in.OutputDirectory, NodeID: in.NodeID})
}

// refURLs 把参考素材引用投影成上游可抓取的 URL 列表。
func refURLs(refs []canvasmedia.Ref) []string {
	if len(refs) == 0 {
		return nil
	}
	out := make([]string, 0, len(refs))
	for _, item := range refs {
		if strings.TrimSpace(item.Path) != "" {
			out = append(out, item.Path)
		}
	}
	return out
}

func intToBool(v *int) *bool {
	if v == nil {
		return nil
	}
	b := *v != 0
	return &b
}

func mustJSON(v any) []byte {
	raw, _ := json.Marshal(v)
	return raw
}

// jsonRawMessage 把已序列化 JSON 原样嵌入响应信封。
func jsonRawMessage(raw []byte) json.RawMessage {
	return json.RawMessage(raw)
}

// contractModel 从平台契约里取一条模型（画布构体只认契约，不认客户端）。
func contractModel(modelID string) *modelcontract.ModelElement {
	snap, err := contract.Public(db.DB)
	if err != nil || snap == nil {
		return nil
	}
	for i := range snap.Contract.Models {
		if snap.Contract.Models[i].Model == modelID {
			return &snap.Contract.Models[i]
		}
	}
	return nil
}

type publishedRefs struct {
	Images         []canvasmedia.Ref
	Mask           *canvasmedia.Ref
	Videos         []canvasmedia.Ref
	Audios         []canvasmedia.Ref
	First          *canvasmedia.Ref
	Last           *canvasmedia.Ref
	ReferenceAudio *canvasmedia.Ref
}

// validateMaskGeometry 校验蒙版源图存在且尺寸与源图一致（透明蒙版必须与原图形状对齐）。
func validateMaskGeometry(ctx context.Context, uid uint64, pid string, in canvasMediaInput) error {
	if in.Mask == nil {
		return nil
	}
	if len(in.Images) == 0 {
		return errors.New("透明蒙版编辑需要提供源图")
	}
	src, _, err := canvasmedia.ReadWorkspaceRef(ctx, db.DB, uid, pid, in.Images[0].Path, canvasmedia.MaxArtifactBytes)
	if err != nil {
		return fmt.Errorf("读取蒙版源图失败：%w", err)
	}
	mask, _, err := canvasmedia.ReadWorkspaceRef(ctx, db.DB, uid, pid, in.Mask.Path, canvasmedia.MaxArtifactBytes)
	if err != nil {
		return fmt.Errorf("读取蒙版图片失败：%w", err)
	}
	srcCfg, _, err := image.DecodeConfig(bytes.NewReader(src))
	if err != nil {
		return errors.New("蒙版源图格式无法识别，请重新上传")
	}
	maskCfg, _, err := image.DecodeConfig(bytes.NewReader(mask))
	if err != nil {
		return errors.New("蒙版图片格式无法识别，请重新导出 PNG 蒙版")
	}
	if srcCfg.Width != maskCfg.Width || srcCfg.Height != maskCfg.Height {
		return fmt.Errorf("蒙版尺寸必须与源图一致（源图 %dx%d，蒙版 %dx%d）",
			srcCfg.Width, srcCfg.Height, maskCfg.Width, maskCfg.Height)
	}
	return nil
}

// publishRefs 把工作区素材发布成公网 URL（与桌面 publishBuffer 同通道）。
func publishRefs(c *gin.Context, uid uint64, pid string, keyID uint64, in canvasMediaInput) (publishedRefs, error) {
	var out publishedRefs
	base := siteBaseOf(c)
	publish := func(ref canvasmedia.Ref) (canvasmedia.Ref, error) {
		raw, mime, err := canvasmedia.ReadWorkspaceRef(c.Request.Context(), db.DB, uid, pid, ref.Path, canvasmedia.MaxArtifactBytes)
		if err != nil {
			return canvasmedia.Ref{}, err
		}
		url, err := canvasmedia.PublishRef(c.Request.Context(), uid, keyID, base, path.Base(ref.Path), raw)
		if err != nil {
			return canvasmedia.Ref{}, err
		}
		return canvasmedia.Ref{Path: url, MimeType: mime}, nil
	}
	collect := func(items []canvasmedia.Ref) ([]canvasmedia.Ref, error) {
		if len(items) == 0 {
			return nil, nil
		}
		list := make([]canvasmedia.Ref, 0, len(items))
		for _, item := range items {
			next, err := publish(item)
			if err != nil {
				return nil, err
			}
			list = append(list, next)
		}
		return list, nil
	}
	var err error
	if out.Images, err = collect(in.Images); err != nil {
		return out, err
	}
	if in.Mask != nil {
		next, err := publish(*in.Mask)
		if err != nil {
			return out, err
		}
		out.Mask = &next
	}
	if out.Videos, err = collect(in.Videos); err != nil {
		return out, err
	}
	if out.Audios, err = collect(in.Audios); err != nil {
		return out, err
	}
	if in.FirstFrame != nil {
		next, err := publish(*in.FirstFrame)
		if err != nil {
			return out, err
		}
		out.First = &next
	}
	if in.LastFrame != nil {
		next, err := publish(*in.LastFrame)
		if err != nil {
			return out, err
		}
		out.Last = &next
	}
	if in.ReferenceAudio != nil {
		next, err := publish(*in.ReferenceAudio)
		if err != nil {
			return out, err
		}
		out.ReferenceAudio = &next
	}
	return out, nil
}

// siteBaseOf 推导对外基址（反代终止 TLS 时用 X-Forwarded-Proto）。
func siteBaseOf(c *gin.Context) string {
	scheme := "https"
	if proto := c.GetHeader("X-Forwarded-Proto"); proto != "" {
		scheme = strings.TrimSpace(strings.Split(proto, ",")[0])
	} else if c.Request.TLS == nil && strings.HasPrefix(c.Request.Host, "127.0.0.1") {
		scheme = "http"
	}
	return scheme + "://" + c.Request.Host
}

// resolveCanvasModel 解析画布模型条目。
//
// 三级回落（顺序不可换）：
//  1. `entryId`（契约优先字段，唯一无歧义）；
//  2. `providerId + modelId`（自有渠道的常规形态）；
//  3. 只按 `modelId` 找云端条目 —— 画布下发的 `providerId` 是契约厂商标识
//     （如 `kling`），不是 `cloud`，第 2 步对云端模型必然落空。
func resolveCanvasModel(c *gin.Context, uid uint64, in canvasMediaInput) (*usermodel.Resolved, error) {
	return resolveCanvasModelForProject(c.Request.Context(), uid, "", in)
}

// resolveCanvasModelCtx 是执行器（无 gin 上下文）使用的同一条解析链。
//
// **自定义模型（BYOK）已整体清退**：这里只解析平台云端条目。
// `entryId` / `providerId` 仍可能指向已下线的自有渠道模型，忽略它们 —
// 否则会把旧客户端传来的 entryId 解析成 BYOK，再进入已下线的执行路径。
func resolveCanvasModelCtx(ctx context.Context, uid uint64, in canvasMediaInput) (*usermodel.Resolved, error) {
	return resolveCanvasModelForProject(ctx, uid, "", in)
}

// checkMediaCapability 校验「节点类型 ↔ 模型能力」。
//
// 为什么不让契约校验兜底：用错模型时（图片节点选了视频模型）契约会报
// 「缺少必填参数 size」这类与真实原因无关的错误，用户看不出是选错模型。
func checkMediaCapability(element *modelcontract.ModelElement, mediaType string) error {
	caps := element.Capabilities
	switch mediaType {
	case "image":
		if caps.Image == nil {
			return errors.New("该模型不支持图片生成，请更换模型")
		}
	case "video":
		// 视频能力由 shape `video.submit` 表达（`Capabilities` 里没有 video 字段）。
		if !hasShape(element, modelcontract.VideoSubmit) {
			return errors.New("该模型不支持视频生成，请更换模型")
		}
	case "audio":
		if caps.TTS == nil && caps.Music == nil {
			return errors.New("该模型不支持语音或音乐生成，请更换模型")
		}
	}
	return nil
}

// hasShape 判断模型契约是否声明了某个操作（能力字段缺失时的唯一可靠依据）。
func hasShape(element *modelcontract.ModelElement, shape modelcontract.ShapeID) bool {
	for _, op := range element.Operations {
		if op.Shape == shape {
			return true
		}
	}
	return false
}
