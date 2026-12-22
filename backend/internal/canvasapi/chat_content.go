package canvasapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/png"
	"io"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/disintegration/imaging"
	_ "golang.org/x/image/webp"

	"lingdong-api/internal/canvasmedia"
	"lingdong-api/internal/db"
	"lingdong-api/internal/docparse"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcontract"
	"lingdong-api/internal/pkg/uploadcfg"
	"lingdong-api/internal/service/sessionkey"
)

const (
	chatImageMaxEdge = 2048
	chatImageTarget  = 1 << 20
)

// ChatInputPart 是「来源中立」的待构体引用：来源解析只负责给字节/文本，
// 限制、能力闸、图片归一与协议形状全部由 buildChatContent 统一处理。
type ChatInputPart struct {
	Kind string // text/image/audio/video/file
	Text string
	// Format 是服务端上传校验后确定的 wire format（wav/mp3/mp4/webm）；空则回退 MIME 推导。
	Format string
	Read   func(context.Context) ([]byte, string, error)
	// URL 仅用于云端视频（已发布公网地址）；为空时按 data URL 处理。
	URL string
	// Publish 由来源解析器注入（云端视频）；返回公网 URL。
	Publish func(context.Context, []byte, string) (string, error)
}

// ChatInputCaps 是模型多模态能力的统一投影。
type ChatInputCaps struct{ Image, Audio, Video bool }

// chatInputCaps 从云端契约读取模型的多模态输入能力。
func chatInputCaps(element *modelcontract.ModelElement) ChatInputCaps {
	caps := ChatInputCaps{}
	if element != nil && element.Capabilities.Llm != nil && element.Capabilities.Llm.Inputs != nil {
		inputs := element.Capabilities.Llm.Inputs
		caps.Image = ptrBool(inputs.Image)
		caps.Audio = ptrBool(inputs.Audio)
		caps.Video = ptrBool(inputs.Video)
	}
	return caps
}

func ptrBool(v *bool) bool { return v != nil && *v }

// buildChatContent 是内容块的唯一构建入口。
func buildChatContent(ctx context.Context, caps ChatInputCaps, parts []ChatInputPart) ([]any, error) {
	policy := uploadcfg.LLMPolicy()
	out := make([]any, 0, len(parts)+1)
	nonText := 0
	for _, part := range parts {
		switch part.Kind {
		case "text":
			if part.Text != "" {
				out = append(out, map[string]any{"type": "text", "text": part.Text})
			}
			continue
		case "file":
			// 契约：来源解析器已把文档转成文本（text/plain）；这里只做空校验与字符上限兜底。
			data, _, err := readPart(ctx, part)
			if err != nil {
				return nil, err
			}
			text := strings.TrimSpace(string(data))
			if text == "" {
				return nil, errors.New("文件引用没有可读文本")
			}
			if runes := []rune(text); len(runes) > policy.DocumentMaxChars {
				text = string(runes[:policy.DocumentMaxChars]) + docparse.TruncatedSuffix
			}
			out = append(out, map[string]any{"type": "text", "text": text})
			continue
		case "image", "audio", "video":
			nonText++
			if nonText > policy.MaxAttachments {
				return nil, fmt.Errorf("一次最多 %d 个非文本附件", policy.MaxAttachments)
			}
			if part.Kind == "image" && !caps.Image {
				return nil, errors.New("该模型不支持图片输入")
			}
			if part.Kind == "audio" && !caps.Audio {
				return nil, errors.New("该模型不支持音频输入")
			}
			if part.Kind == "video" && !caps.Video {
				return nil, errors.New("该模型不支持视频输入")
			}
			data, mime, err := readPart(ctx, part)
			if err != nil {
				return nil, err
			}
			if limit := policy.LLMMaxBytesOfKind(part.Kind); limit > 0 && int64(len(data)) > limit {
				return nil, fmt.Errorf("%s不能超过 %dMB", llmKindLabel(part.Kind), limit>>20)
			}
			switch part.Kind {
			case "image":
				data, mime = prepareChatImage(data, mime)
				out = append(out, map[string]any{
					"type": "image_url",
					"image_url": map[string]any{
						"url": "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data),
					},
				})
			case "audio":
				format := strings.ToLower(strings.TrimSpace(part.Format))
				if format == "" {
					format = audioFormatOf(mime)
				}
				if format != "wav" && format != "mp3" {
					return nil, errors.New("音频附件仅支持 wav / mp3")
				}
				out = append(out, map[string]any{
					"type":        "input_audio",
					"input_audio": map[string]any{"data": base64.StdEncoding.EncodeToString(data), "format": format},
				})
			case "video":
				url := strings.TrimSpace(part.URL)
				if url == "" && part.Publish != nil {
					published, pubErr := part.Publish(ctx, data, mime)
					if pubErr != nil {
						return nil, fmt.Errorf("视频附件发布失败：%w", pubErr)
					}
					url = published
				}
				if url == "" {
					url = "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
				}
				out = append(out, map[string]any{"type": "video_url", "video_url": map[string]any{"url": url}})
			}
		default:
			return nil, fmt.Errorf("不支持的引用类型：%s", part.Kind)
		}
	}
	return out, nil
}

func readPart(ctx context.Context, part ChatInputPart) ([]byte, string, error) {
	if part.Read == nil {
		return nil, "", errors.New("引用内容不可读")
	}
	data, mime, err := part.Read(ctx)
	if err != nil {
		return nil, "", err
	}
	if len(data) == 0 {
		return nil, "", errors.New("引用内容为空")
	}
	if strings.TrimSpace(mime) == "" {
		mime = "application/octet-stream"
	}
	return data, mime, nil
}

// prepareChatImage 与桌面 `prepareLlmImage` 同口径：最长边 2048、目标 ≤1MiB、JPEG q85。
func prepareChatImage(data []byte, mime string) ([]byte, string) {
	if !strings.HasPrefix(strings.ToLower(mime), "image/") {
		return data, mime
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return data, mime
	}
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	longest := w
	if h > longest {
		longest = h
	}
	if longest <= chatImageMaxEdge && len(data) <= chatImageTarget {
		return data, mime
	}
	if longest > chatImageMaxEdge {
		scale := float64(chatImageMaxEdge) / float64(longest)
		w = maxInt(1, int(float64(w)*scale))
		h = maxInt(1, int(float64(h)*scale))
		img = imaging.Resize(img, w, h, imaging.Lanczos)
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil || buf.Len() == 0 {
		return data, mime
	}
	return buf.Bytes(), "image/jpeg"
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func audioFormatOf(mime string) string {
	m := strings.ToLower(strings.TrimSpace(strings.Split(mime, ";")[0]))
	switch m {
	case "audio/wav", "audio/x-wav", "audio/wave":
		return "wav"
	case "audio/mpeg", "audio/mp3":
		return "mp3"
	default:
		return ""
	}
}

// resolveCanvasRefs 把画布引用解析成来源中立的 parts；只负责取字节。
func resolveCanvasRefs(
	ctx context.Context, uid uint64, pid, siteBase string, refs []canvasChatReference,
) ([]ChatInputPart, error) {
	parts := make([]ChatInputPart, 0, len(refs))
	for _, ref := range refs {
		kind := strings.ToLower(strings.TrimSpace(ref.DataType))
		switch kind {
		case "string":
			text, err := ref.text()
			if err != nil {
				return nil, err
			}
			parts = append(parts, ChatInputPart{Kind: "text", Text: text})
		case "image", "audio", "video", "file":
			rel, mime, err := ref.fileRef()
			if err != nil {
				return nil, err
			}
			rel = strings.Trim(strings.ReplaceAll(rel, "\\", "/"), "/")
			if rel == "" {
				return nil, errors.New("引用路径为空")
			}
			part := ChatInputPart{Kind: kind}
			if kind == "file" {
				part.Read = func(ctx context.Context) ([]byte, string, error) {
					text, readErr := readCanvasDocumentText(pid, rel, mime)
					return []byte(text), "text/plain", readErr
				}
			} else {
				part.Read = func(ctx context.Context) ([]byte, string, error) {
					return canvasmedia.ReadWorkspaceRef(ctx, db.DB, uid, pid, rel, canvasmedia.MaxArtifactBytes)
				}
			}
			if kind == "video" {
				part.Publish = func(ctx context.Context, data []byte, mimeType string) (string, error) {
					key, err := sessionkey.Ensure(ctx, uid)
					if err != nil {
						return "", err
					}
					return canvasmedia.PublishRef(ctx, uid, key.ID, siteBase, path.Base(rel), data)
				}
			}
			parts = append(parts, part)
		default:
			return nil, fmt.Errorf("不支持的引用类型：%s", ref.DataType)
		}
	}
	return parts, nil
}

// readCanvasDocumentText 读取项目工作区文档并统一交由 docparse 转文本。
func readCanvasDocumentText(pid, rel, mime string) (string, error) {
	policy := uploadcfg.LLMPolicy()
	data, err := readWorkspaceBytesStrict(pid, rel, policy.LLMMaxBytesOfKind("document"))
	if err != nil {
		return "", err
	}
	if len(data) == 0 {
		return "", errors.New("文档内容为空")
	}
	text, _, err := docparse.Extract(path.Base(rel), data, policy.DocumentMaxChars)
	return text, err
}

// readWorkspaceBytesStrict 读取路径索引里的文件内容（DOCX 等）。
func readWorkspaceBytesStrict(projectID, rel string, maxBytes int64) ([]byte, error) {
	var row model.WorkspacePath
	if err := db.DB.Where("project_id = ? AND path = ?", projectID, rel).First(&row).Error; err != nil {
		return nil, err
	}
	if row.Kind == "directory" {
		return nil, errors.New("引用不是文件")
	}
	if row.BlobID == "" {
		return []byte{}, nil
	}
	blob, rc, size, err := blobService().Open(context.Background(), row.BlobID)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	_ = blob
	if maxBytes > 0 && size > maxBytes {
		return nil, errors.New("文件过大")
	}
	return io.ReadAll(io.LimitReader(rc, maxBytes))
}

// readWorkspaceTextStrict 是文本读取的严格版本（带错误、UTF-8 校验）。
func readWorkspaceTextStrict(projectID, rel string, maxBytes int) (string, error) {
	raw, err := readWorkspaceBytesStrict(projectID, rel, int64(maxBytes))
	if err != nil {
		return "", err
	}
	if !utf8.Valid(raw) {
		return "", errors.New("文件不是可读文本")
	}
	return string(raw), nil
}
