package canvasapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	"lingdong-api/internal/canvasmedia"
	"lingdong-api/internal/db"
	"lingdong-api/internal/docparse"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/uploadcfg"
	"lingdong-api/internal/service/sessionkey"
	"lingdong-api/internal/service/upload"
	"lingdong-api/internal/usermodel"
)

// openChatAttachmentBytes 按记录自身大小读取；大小上限已在唯一上传入口校验，不在这里再写常量。
func openChatAttachmentBytes(ctx context.Context, attachment model.LlmChatAttachment) ([]byte, error) {
	direct, err := upload.OpenLongTermDirect(ctx, attachment.LongtermFileID, 0, 0, false)
	if err != nil {
		return nil, err
	}
	defer direct.Body.Close()
	limit := attachment.Size + 1
	if limit <= 0 {
		limit = 1
	}
	return io.ReadAll(io.LimitReader(direct.Body, limit))
}

func chatPartOfAttachment(attachment model.LlmChatAttachment, uid uint64, siteBase string) ChatInputPart {
	if attachment.Kind == "document" {
		part := ChatInputPart{Kind: "file"}
		part.Read = func(ctx context.Context) ([]byte, string, error) {
			data, err := openChatAttachmentBytes(ctx, attachment)
			if err != nil {
				return nil, "", err
			}
			maxChars := uploadcfg.LLMPolicy().DocumentMaxChars
			text, _, err := docparse.Extract(path.Base(attachment.Name), data, maxChars)
			if err != nil {
				return nil, "", err
			}
			return []byte(text), "text/plain", nil
		}
		return part
	}
	part := ChatInputPart{Kind: attachment.Kind, Format: uploadFormatOf(attachment.Name)}
	part.Read = func(ctx context.Context) ([]byte, string, error) {
		data, err := openChatAttachmentBytes(ctx, attachment)
		return data, attachment.Mime, err
	}
	if attachment.Kind == "video" {
		part.Publish = func(ctx context.Context, data []byte, mimeType string) (string, error) {
			key, err := sessionkey.Ensure(ctx, uid)
			if err != nil {
				return "", err
			}
			return canvasmedia.PublishRef(ctx, uid, key.ID, siteBase, attachment.Name, data)
		}
	}
	return part
}

func uploadFormatOf(name string) string {
	_, _, format, _ := uploadcfg.LLMPolicy().LLMKindOfFile(name)
	return format
}

func chatCapsAllowKind(caps ChatInputCaps, kind string) bool {
	switch kind {
	case "image":
		return caps.Image
	case "audio":
		return caps.Audio
	case "video":
		return caps.Video
	case "document":
		return true
	default:
		return false
	}
}

// chatAttachmentWithExpiry 是附件行 + longterm_files 的到期时间（唯一真相）。
type chatAttachmentWithExpiry struct {
	model.LlmChatAttachment
	LongTermExpiresAt time.Time `gorm:"column:longterm_expires_at"`
}

// loadChatAttachmentsWithExpiry 按 (user_id, id) 取附件并连带 longterm_files.expires_at。
// 长期文件缺失的附件不返回（与「附件不存在或已过期」同义）；过期判定只看 longterm_files。
func loadChatAttachmentsWithExpiry(
	ctx context.Context, uid uint64, ids []string,
) (map[string]chatAttachmentWithExpiry, error) {
	out := make(map[string]chatAttachmentWithExpiry, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var rows []chatAttachmentWithExpiry
	err := db.DB.WithContext(ctx).
		Table("llm_chat_attachments AS a").
		Select("a.*, f.expires_at AS longterm_expires_at").
		Joins("JOIN longterm_files f ON f.id = a.longterm_file_id").
		Where("a.user_id = ? AND a.id IN ?", uid, ids).
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.ID] = row
	}
	return out, nil
}

// resolveChatAttachmentParts 解析当前轮附件；数量上限来自服务端 LLM 策略，不再自造总字节预算。
func resolveChatAttachmentParts(
	ctx context.Context, uid uint64, ids []string, siteBase string,
) ([]ChatInputPart, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	policy := uploadcfg.LLMPolicy()
	if len(ids) > policy.MaxAttachments {
		return nil, fmt.Errorf("一次最多添加 %d 个附件", policy.MaxAttachments)
	}
	byID, err := loadChatAttachmentsWithExpiry(ctx, uid, ids)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	parts := make([]ChatInputPart, 0, len(ids))
	for _, id := range ids {
		row, ok := byID[id]
		if !ok {
			return nil, errors.New("附件不存在或已过期")
		}
		if row.LongTermExpiresAt.Before(now) {
			return nil, errors.New("附件已过期，请重新上传")
		}
		parts = append(parts, chatPartOfAttachment(row.LlmChatAttachment, uid, siteBase))
	}
	return parts, nil
}

func attachmentMetasOf(ctx context.Context, uid uint64, ids []string) []userChatAttachmentMeta {
	if len(ids) == 0 {
		return nil
	}
	var rows []model.LlmChatAttachment
	if err := db.DB.WithContext(ctx).
		Where("user_id = ? AND id IN ?", uid, ids).Find(&rows).Error; err != nil {
		return nil
	}
	byID := make(map[string]model.LlmChatAttachment, len(rows))
	for _, row := range rows {
		byID[row.ID] = row
	}
	out := make([]userChatAttachmentMeta, 0, len(ids))
	for _, id := range ids {
		if row, ok := byID[id]; ok {
			out = append(out, userChatAttachmentMeta{
				ID: row.ID, Name: row.Name, Kind: row.Kind, Mime: row.Mime,
				Format: uploadFormatOf(row.Name), Size: row.Size, StorageKey: row.ID,
			})
		}
	}
	return out
}

// buildUserChatBodyWithHistory 构建含多模态历史的请求体：
// 按当前模型配置过滤可回放附件；过期、缺失、不支持或读取失败的历史附件静默跳过，不注入占位文本。
func buildUserChatBodyWithHistory(
	ctx context.Context, uid uint64, siteBase string,
	entry usermodel.ModelEntry, caps ChatInputCaps,
	history []userChatMessage, prompt string, content []any,
) ([]byte, error) {
	messages := make([]map[string]any, 0, userChatContextLimit+1)
	start := 0
	if len(history) > userChatContextLimit {
		start = len(history) - userChatContextLimit
	}
	window := history[start:]

	ids := make([]string, 0, 8)
	for _, item := range window {
		if item.Role != "user" || len(item.Attachments) == 0 {
			continue
		}
		for _, meta := range item.Attachments {
			if meta.ID != "" {
				ids = append(ids, meta.ID)
			}
		}
	}
	rowsByID := map[string]chatAttachmentWithExpiry{}
	if len(ids) > 0 {
		loaded, err := loadChatAttachmentsWithExpiry(ctx, uid, ids)
		if err != nil {
			return nil, err
		}
		rowsByID = loaded
	}

	historyBlocks := map[int][]any{}
	now := time.Now()
	for idx := range window {
		item := window[idx]
		if item.Role != "user" || len(item.Attachments) == 0 {
			continue
		}
		var parts []ChatInputPart
		for _, meta := range item.Attachments {
			row, ok := rowsByID[meta.ID]
			if !ok || row.LongTermExpiresAt.Before(now) || !chatCapsAllowKind(caps, row.Kind) {
				continue
			}
			parts = append(parts, chatPartOfAttachment(row.LlmChatAttachment, uid, siteBase))
		}
		if len(parts) == 0 {
			continue
		}
		blocks, err := buildChatContent(ctx, caps, parts)
		if err != nil {
			continue
		}
		historyBlocks[idx] = blocks
	}

	for idx, item := range window {
		if item.Role != "user" && item.Role != "assistant" {
			continue
		}
		text := strings.TrimSpace(item.Content)
		if item.Role == "assistant" {
			if text == "" {
				continue
			}
			messages = append(messages, map[string]any{"role": "assistant", "content": text})
			continue
		}
		blocks := historyBlocks[idx]
		if len(blocks) == 0 {
			if text == "" {
				continue
			}
			messages = append(messages, map[string]any{"role": "user", "content": text})
			continue
		}
		userContent := make([]any, 0, len(blocks)+1)
		if text != "" {
			userContent = append(userContent, map[string]any{"type": "text", "text": text})
		}
		userContent = append(userContent, blocks...)
		messages = append(messages, map[string]any{"role": "user", "content": userContent})
	}

	var userContent any
	if len(content) == 0 {
		userContent = prompt
	} else {
		blocks := make([]any, 0, len(content)+1)
		if strings.TrimSpace(prompt) != "" {
			blocks = append(blocks, map[string]any{"type": "text", "text": prompt})
		}
		blocks = append(blocks, content...)
		userContent = blocks
	}
	messages = append(messages, map[string]any{"role": "user", "content": userContent})
	body := map[string]any{
		"model":    upstreamModelOf(entry),
		"messages": messages,
		"stream":   true,
	}
	return json.Marshal(body)
}

// chatAttachmentKindForMime 兼容旧调用：MIME 只由当前策略推导。
func chatAttachmentKindForMime(mime string) string {
	m := strings.ToLower(strings.TrimSpace(strings.Split(mime, ";")[0]))
	switch {
	case strings.HasPrefix(m, "image/"):
		return "image"
	case strings.HasPrefix(m, "audio/"):
		return "audio"
	case strings.HasPrefix(m, "video/"):
		return "video"
	default:
		return "document"
	}
}
