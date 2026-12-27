package canvasapi

import (
	"fmt"
	"strings"

	"lingdong-api/internal/canvasmedia"
	"lingdong-api/internal/modelcontract"
)

// validateCanvasRefs 在**发布素材之前**校验参考数量、模式与媒体类型。
//
// 为什么必须前置：publishRefs 会把素材写进长期存储并生成公网直链；
// 超限/类型不匹配若等到上游才发现，会白占用存储与带宽，错误也不可归因。
// 张数唯一来源是契约能力（`capabilities.referenceImages.max` 等），不在本地另设上限。
//
// draft 是**解析后的草稿**（模式 + 有效首尾帧/参考图）：i2v 允许只有 firstFrame，
// 首尾帧的 `referenceImages.max` 可能为 0，按原始入参列表判定会误杀或误放。
func validateCanvasRefs(element *modelcontract.ModelElement, in canvasMediaInput, draft canvasmedia.Draft) error {
	if element == nil {
		return nil
	}
	caps := element.Capabilities

	switch in.MediaType {
	case "image":
		if err := checkCount("参考图", len(in.Images), refImageMax(caps)); err != nil {
			return err
		}
		if in.Mask != nil {
			// 透明蒙版编辑的唯一能力判据是契约 image.edit（支持图片编辑即支持透明蒙版/坐标协议）。
			if caps.Image == nil || !caps.Image.Edit {
				return fmt.Errorf("当前模型未开启图片编辑能力，请更换模型或调整模型能力配置")
			}
			if len(in.Images) == 0 {
				return fmt.Errorf("透明蒙版编辑需要提供源图")
			}
			mime := strings.ToLower(strings.TrimSpace(in.Mask.MimeType))
			if mime != "" && mime != "image/png" {
				return fmt.Errorf("蒙版仅支持 PNG 图片：收到 %s", in.Mask.MimeType)
			}
		}
	case "video":
		if err := validateCanvasVideoMode(element, in, draft); err != nil {
			return err
		}
		if len(in.Audios) > 0 && !hasContractParam(element, "reference_audios") {
			return fmt.Errorf("当前模型契约未声明参考音频字段，无法提交参考音频")
		}
		if len(in.Videos) > 0 && !hasContractParam(element, "reference_videos") {
			return fmt.Errorf("当前模型契约未声明参考视频字段，无法提交参考视频")
		}
	case "audio":
		if in.ReferenceAudio != nil && !hasContractParam(element, "reference_audio") {
			return fmt.Errorf("当前模型不支持参考音频，请移除后重试")
		}
	}

	for _, ref := range in.Images {
		if err := checkMime(ref, "image/", "参考图"); err != nil {
			return err
		}
	}
	for _, ref := range in.Videos {
		if err := checkMime(ref, "video/", "参考视频"); err != nil {
			return err
		}
	}
	for _, ref := range in.Audios {
		if err := checkMime(ref, "audio/", "参考音频"); err != nil {
			return err
		}
	}
	if in.FirstFrame != nil {
		if err := checkMime(*in.FirstFrame, "image/", "首帧图"); err != nil {
			return err
		}
	}
	if in.LastFrame != nil {
		if err := checkMime(*in.LastFrame, "image/", "尾帧图"); err != nil {
			return err
		}
	}
	if in.ReferenceAudio != nil {
		if err := checkMime(*in.ReferenceAudio, "audio/", "参考音频"); err != nil {
			return err
		}
	}
	return nil
}

func validateCanvasVideoMode(element *modelcontract.ModelElement, in canvasMediaInput, draft canvasmedia.Draft) error {
	caps := element.Capabilities
	policy := videoReferencePolicyOf(element)
	switch draft.VideoMode {
	case "first_last_frame":
		if len(draft.RawRefs) == 0 || draft.LastFrameRawRef == nil || strings.TrimSpace(*draft.LastFrameRawRef) == "" {
			return fmt.Errorf("首尾帧视频需要首帧与尾帧参考图")
		}
		if len(in.Videos) > 0 || len(in.Audios) > 0 {
			return fmt.Errorf("首尾帧模式只能提交首帧与尾帧，不能附带其他参考素材")
		}
		if policy != nil && policy.FirstLastFrame != nil {
			ex := policy.FirstLastFrame
			if ex.ExcludesReferenceImages != nil && *ex.ExcludesReferenceImages && len(in.Images) > 0 {
				return fmt.Errorf("首尾帧模式不能附带参考图")
			}
			if ex.ExcludesReferenceAudios != nil && *ex.ExcludesReferenceAudios && len(in.Audios) > 0 {
				return fmt.Errorf("首尾帧模式不能附带参考音频")
			}
			if ex.ExcludesReferenceVideos != nil && *ex.ExcludesReferenceVideos && len(in.Videos) > 0 {
				return fmt.Errorf("首尾帧模式不能附带参考视频")
			}
		}
		if !hasContractParam(element, "first_frame") || !hasContractParam(element, "last_frame") {
			return fmt.Errorf("当前模型契约未声明首尾帧字段，无法提交首尾帧")
		}
		return nil
	case "image_to_video":
		if len(draft.RawRefs) != 1 {
			return fmt.Errorf("图生视频需要且只能提交一张参考图")
		}
		if len(in.Videos) > 0 || len(in.Audios) > 0 {
			return fmt.Errorf("图生视频模式只能提交一张参考图，附带音频或视频请改用多参考")
		}
		return checkCount("参考图", len(draft.RawRefs), refImageMax(caps))
	case "multi_ref", "library_multi_ref":
		if err := checkCount("参考图", len(draft.RawRefs), refImageMax(caps)); err != nil {
			return err
		}
		if err := checkCount("参考视频", len(in.Videos), refVideoMax(caps)); err != nil {
			return err
		}
		if err := checkCount("参考音频", len(in.Audios), refAudioMax(caps)); err != nil {
			return err
		}
		if policy != nil && len(draft.RawRefs) == 0 {
			if policy.ReferenceAudios != nil && policy.ReferenceAudios.RequiresImages != nil &&
				*policy.ReferenceAudios.RequiresImages && len(in.Audios) > 0 {
				return fmt.Errorf("使用参考音频时至少需要 1 张参考图")
			}
			if policy.ReferenceVideos != nil && policy.ReferenceVideos.RequiresImages != nil &&
				*policy.ReferenceVideos.RequiresImages && len(in.Videos) > 0 {
				return fmt.Errorf("使用参考视频时至少需要 1 张参考图")
			}
		}
		return nil
	case "text_only":
		if len(draft.RawRefs) > 0 || len(in.Videos) > 0 || len(in.Audios) > 0 {
			return fmt.Errorf("文生视频不接受参考素材")
		}
		return nil
	default:
		/* 未声明模式：交给上游裁决。 */
		return nil
	}
}

func videoReferencePolicyOf(element *modelcontract.ModelElement) *modelcontract.ReferencePolicy {
	if element == nil || element.Capabilities.Video == nil {
		return nil
	}
	return element.Capabilities.Video.ReferencePolicy
}

func refImageMax(caps modelcontract.Capabilities) int64 {
	if caps.ReferenceImages == nil {
		return 0
	}
	return caps.ReferenceImages.Max
}

func refVideoMax(caps modelcontract.Capabilities) int64 {
	if caps.ReferenceVideos == nil || caps.ReferenceVideos.Max == nil {
		return 0
	}
	return *caps.ReferenceVideos.Max
}

func refAudioMax(caps modelcontract.Capabilities) int64 {
	if caps.ReferenceAudios == nil || caps.ReferenceAudios.Max == nil {
		return 0
	}
	return *caps.ReferenceAudios.Max
}

func checkCount(label string, actual int, max int64) error {
	if max <= 0 {
		if actual > 0 {
			return fmt.Errorf("当前模型不支持%s，请移除或更换模型", label)
		}
		return nil
	}
	if int64(actual) > max {
		return fmt.Errorf("%s最多 %d 个，当前 %d 个", label, max, actual)
	}
	return nil
}

func checkMime(ref canvasmedia.Ref, prefix, label string) error {
	mime := strings.ToLower(strings.TrimSpace(ref.MimeType))
	if mime == "" {
		return nil // 未带 mime：交给发布/模型层判断，不在此误杀
	}
	if !strings.HasPrefix(mime, prefix) {
		return fmt.Errorf("%s类型不匹配：收到 %s", label, ref.MimeType)
	}
	return nil
}

func hasContractParam(element *modelcontract.ModelElement, key string) bool {
	for _, param := range element.Params {
		if param.Key == key {
			return true
		}
	}
	return false
}
