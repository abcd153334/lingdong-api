package canvasmedia

import (
	"fmt"
	"strings"

	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/modelcontract"
)

// ImageRequest 是云端图片生成的语义入参（对应 `CloudImageRequest`）。
type ImageRequest struct {
	Prompt      string
	Size        string
	AspectRatio string
	Quality     string
	Background  string
	MaskURL     string
	// EditIntent 是编辑意图（蒙版或修改类显式标记）：不回填契约默认尺寸/比例；参考图生成为普通生成。
	EditIntent     bool
	N              *int
	Images         []string
	ResponseFormat string
	Params         map[string]any
}

// VideoRequest 是云端视频生成的语义入参（对应 `CloudVideoRequest`）。
type VideoRequest struct {
	Prompt          string
	Seconds         *int
	Resolution      string
	AspectRatio     string
	VideoMode       string
	GenerateAudio   *bool
	Image           string
	FirstFrame      string
	LastFrame       string
	ReferenceImages []string
	ReferenceAudios []string
	ReferenceVideos []string
	Params          map[string]any
}

// TTSRequest / MusicRequest 对应 `CloudTtsRequest` / `CloudMusicRequest`。
type TTSRequest struct {
	Input          string
	Voice          string
	Format         string
	ResponseFormat string
	Speed          *float64
	Emotion        string
	// ReferenceAudio 是已发布的公网参考音频 URL；仅当契约声明 `reference_audio` 时下发。
	ReferenceAudio string
	Params         map[string]any
}

type MusicRequest struct {
	Prompt       string
	Lyrics       string
	Tags         string
	Title        string
	Instrumental *bool
	CustomMode   *bool
	Params       map[string]any
}

// ImageValues 逐字对应桌面 `imageValues`（含档位×画幅→像素翻译）。
func ImageValues(model modelcontract.ModelElement, req ImageRequest) (map[string]any, error) {
	size, err := imageSizeOf(model, req)
	if err != nil {
		return nil, err
	}
	maskField := modelcap.DefaultImageMaskField
	if model.Capabilities.Image != nil {
		maskField = modelcap.NormalizeImageMaskField(model.Capabilities.Image.MaskField)
	}
	out := withDefaults(model, map[string]any{
		"prompt": req.Prompt, "size": size, "aspect_ratio": req.AspectRatio,
		"quality": req.Quality, "background": req.Background, maskField: req.MaskURL,
		"n": req.N, "image": req.Images, "response_format": req.ResponseFormat,
	}, req.Params)
	/* 与桌面 imageValues 一致：仅编辑意图（蒙版或显式 editIntent）不回填契约默认尺寸/比例；参考图生成与文生图同口径。 */
	if req.EditIntent || req.MaskURL != "" {
		if strings.TrimSpace(req.Size) == "" {
			delete(out, "size")
		}
		if strings.TrimSpace(req.AspectRatio) == "" {
			delete(out, "aspect_ratio")
		}
	}
	return out, nil
}

// VideoValues 逐字对应桌面 `videoValues`：落位只看**提交模式**。
func VideoValues(model modelcontract.ModelElement, req VideoRequest) (map[string]any, error) {
	wire, err := ResolveVideoWire(req.VideoMode, req, model.Params)
	if err != nil {
		return nil, err
	}
	values := map[string]any{
		"prompt": req.Prompt, "seconds": req.Seconds, "resolution": req.Resolution,
		"aspect_ratio": req.AspectRatio, "generate_audio": req.GenerateAudio,
		"first_frame": wire.FirstFrame, "last_frame": wire.LastFrame,
		"reference_images": wire.ReferenceImages,
		"reference_audios": req.ReferenceAudios, "reference_videos": req.ReferenceVideos,
	}
	if wire.Image != "" {
		values["image"] = wire.Image
	} else if len(wire.Images) > 0 {
		values["image"] = wire.Images
	}
	return withDefaults(model, values, req.Params), nil
}

// TTSValues 逐字对应桌面 `ttsValues`：格式同时写 `format` 与 `response_format`，
// 构体只会下发契约声明过的那个。
func TTSValues(model modelcontract.ModelElement, req TTSRequest) map[string]any {
	format := req.ResponseFormat
	if format == "" {
		format = req.Format
	}
	values := map[string]any{
		"input": req.Input, "voice": req.Voice,
		"speed": req.Speed, "emotion": req.Emotion,
	}
	// 只写契约声明的格式键，避免未声明别名触发“契约未声明参数”告警。
	if HasParam(model, "format") {
		values["format"] = format
	} else if HasParam(model, "response_format") {
		values["response_format"] = format
	}
	// 参考音频只在契约声明 `reference_audio` 时写入：否则构体会把它当未声明参数丢弃并告警。
	if HasParam(model, "reference_audio") {
		values["reference_audio"] = req.ReferenceAudio
	}
	return withDefaults(model, values, req.Params)
}

// MusicValues 逐字对应桌面 `musicValues`。
func MusicValues(model modelcontract.ModelElement, req MusicRequest) map[string]any {
	return withDefaults(model, map[string]any{
		"prompt": req.Prompt, "lyrics": req.Lyrics, "tags": req.Tags,
		"title": req.Title, "instrumental": req.Instrumental, "custom_mode": req.CustomMode,
	}, req.Params)
}

// VideoWire 是落位结果（只看提交模式，不看契约参数是否存在）。
type VideoWire struct {
	Image           string
	Images          []string
	FirstFrame      string
	LastFrame       string
	ReferenceImages []string
}

// ResolveVideoWire 与 `packages/shared/src/cloud/video-placement.ts#resolveVideoWire`
// 逐条对应：`image_to_video`/`multi_ref` 走 `image`，`first_last_frame` 才写首尾帧。
func ResolveVideoWire(mode string, req VideoRequest, params []modelcontract.ParamElement) (VideoWire, error) {
	declared := make(map[string]modelcontract.ParamElement, len(params))
	for _, param := range params {
		declared[param.Key] = param
	}
	switch mode {
	case "":
		/* 无素材的文生视频允许缺省（历史任务重放）；带素材必须声明模式。 */
		if len(videoImages(req)) == 0 && strings.TrimSpace(req.FirstFrame) == "" && strings.TrimSpace(req.LastFrame) == "" {
			return VideoWire{}, nil
		}
		return VideoWire{}, fmt.Errorf("视频提交缺少生成模式，无法组装请求体")
	case "text_only":
		return VideoWire{}, nil
	case "first_last_frame":
		first := strings.TrimSpace(req.FirstFrame)
		if first == "" {
			first = strings.TrimSpace(req.Image)
		}
		last := strings.TrimSpace(req.LastFrame)
		if first == "" || last == "" {
			return VideoWire{}, fmt.Errorf("首尾帧视频需要首帧与尾帧参考图")
		}
		if len(videoRefList(req.ReferenceImages)) > 0 {
			return VideoWire{}, fmt.Errorf("首尾帧模式只能提交首帧与尾帧，不能附带其他参考图")
		}
		if _, ok := declared["first_frame"]; !ok {
			return VideoWire{}, fmt.Errorf("当前模型契约未声明首尾帧字段，无法提交首尾帧")
		}
		if _, ok := declared["last_frame"]; !ok {
			return VideoWire{}, fmt.Errorf("当前模型契约未声明首尾帧字段，无法提交首尾帧")
		}
		return VideoWire{FirstFrame: first, LastFrame: last}, nil
	case "image_to_video":
		images := videoImages(req)
		if len(images) == 0 {
			return VideoWire{}, fmt.Errorf("图生视频需要一张参考图")
		}
		if len(images) > 1 {
			return VideoWire{}, fmt.Errorf("图生视频只支持一张参考图，多图请改用多参考")
		}
		return imageWire(declared, images)
	case "multi_ref", "library_multi_ref":
		images := videoImages(req)
		if len(images) == 0 {
			/* 允许纯音频/视频参考：图片字段留空，由参考音频/视频承载。 */
			return VideoWire{}, nil
		}
		return imageWire(declared, images)
	default:
		return VideoWire{}, fmt.Errorf("未知的视频生成模式：%s", mode)
	}
}

func videoImages(req VideoRequest) []string {
	images := make([]string, 0, len(req.ReferenceImages)+1)
	if primary := strings.TrimSpace(req.Image); primary != "" {
		images = append(images, primary)
	}
	return append(images, videoRefList(req.ReferenceImages)...)
}

func videoRefList(items []string) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func imageWire(declared map[string]modelcontract.ParamElement, images []string) (VideoWire, error) {
	if param, ok := declared["image"]; ok {
		if param.Type == modelcontract.Array {
			return VideoWire{Images: images}, nil
		}
		if len(images) != 1 {
			return VideoWire{}, fmt.Errorf("当前模型契约 image 只支持单图，多图请改用多参考或更换模型")
		}
		return VideoWire{Image: images[0]}, nil
	}
	if _, ok := declared["reference_images"]; ok {
		return VideoWire{ReferenceImages: images}, nil
	}
	return VideoWire{}, fmt.Errorf("当前模型契约未声明参考图字段，无法提交该模式")
}

/* --------------------------------------------------------------- 内部 */

func withDefaults(model modelcontract.ModelElement, values map[string]any, extra map[string]any) map[string]any {
	out := make(map[string]any, len(model.Params)+len(values)+1)
	for _, param := range model.Params {
		if param.Default != nil {
			out[param.Key] = param.Default
		}
	}
	out["model"] = model.Model
	for key, value := range values {
		// 与桌面 JS `undefined` 同口径：builder 未设置的键不写入（见 isUnset）。
		if isUnset(value) {
			continue
		}
		out[key] = normalizeValue(value)
	}
	for key, value := range extra {
		if isUnset(value) {
			continue
		}
		out[key] = value
	}
	return out
}

// normalizeValue 解引用 builder 产出的可选值指针。
//
// 桌面 `videoValues/ttsValues/musicValues` 写入的是普通 JS 值；Go 用 `*int/*float64/*bool`
// 表达「未设置」，若原样塞进 `map[string]any`，契约校验会把它当成不透明指针（错误文案打印
// 内存地址），数值范围与枚举比对全部失效。解引用只允许在这一处做。
func normalizeValue(value any) any {
	switch v := value.(type) {
	case *int:
		if v != nil {
			return *v
		}
	case *float64:
		if v != nil {
			return *v
		}
	case *bool:
		if v != nil {
			return *v
		}
	default:
		return value
	}
	return nil
}

// isUnset 判断 builder 产出的值是否「未设置」。
//
// Go 的 `""`、nil 切片、nil 指针装进 `any` 后都不是 nil 接口，直接写入会把
// 「未设置」变成「空值」下发给上游（桌面 JS 的 `undefined` 会被 JSON 省略）。
func isUnset(value any) bool {
	switch v := value.(type) {
	case nil:
		return true
	case string:
		return v == ""
	case []string:
		return len(v) == 0
	case *int:
		return v == nil
	case *float64:
		return v == nil
	case *bool:
		return v == nil
	default:
		return false
	}
}

// imageSizeOf 把「档位 × 画幅」翻译成像素；已是像素则原样返回。
func imageSizeOf(model modelcontract.ModelElement, req ImageRequest) (string, error) {
	raw := req.Size
	if raw == "" {
		return "", nil
	}
	image := model.Capabilities.Image
	if image == nil {
		return raw, nil
	}
	row, ok := image.Pixels[raw]
	if !ok {
		return raw, nil
	}
	if req.AspectRatio == "" {
		return "", fmt.Errorf("缺少画幅：该模型需要明确档位 × 画幅才能确定像素")
	}
	if cell, ok := row[req.AspectRatio]; ok {
		return cell, nil
	}
	return "", fmt.Errorf("模型 %s 不支持 %s × %s，请换档位或画幅", model.Model, raw, req.AspectRatio)
}
