package canvasapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/canvasmedia"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/ulid"
	"lingdong-api/internal/service/sessionkey"
	"lingdong-api/internal/service/upload"
	"lingdong-api/internal/usermodel"
)

// 顶部 LLM 对话（Web）：会话 JSON + longterm 附件 + HTTP SSE。
//
// 与画布 chat 的边界：同一套 `ChatInputPart`/`buildChatContent`，但会话来源是
// `llm_chat_sessions`，附件来源是 `llm_chat_attachments`；不共享入参。

type userChatAttachmentMeta struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Mime       string `json:"mime"`
	Size       int64  `json:"size"`
	StorageKey string `json:"storageKey"`
	URL        string `json:"url,omitempty"`
}

type userChatMessage struct {
	ID           string                   `json:"id"`
	Role         string                   `json:"role"`
	Content      string                   `json:"content"`
	ThinkingText string                   `json:"thinkingText,omitempty"`
	Status       string                   `json:"status"`
	Error        string                   `json:"error,omitempty"`
	Attachments  []userChatAttachmentMeta `json:"attachments,omitempty"`
	CreatedAt    int64                    `json:"createdAt"`
}

type userChatSession struct {
	SchemaVersion int               `json:"schema_version"`
	SessionID     string            `json:"sessionId"`
	ModelEntryID  string            `json:"modelEntryId"`
	Messages      []userChatMessage `json:"messages"`
	UpdatedAt     int64             `json:"updatedAt"`
}

var (
	userChatCancels sync.Map // key: "uid:sessionId" → context.CancelFunc
	errChatBusy     = errors.New("上一条消息仍在生成")
)

const (
	userChatContextLimit = 20
	userChatStoreLimit   = 500
)

func newUserChatSession() userChatSession {
	return userChatSession{
		SchemaVersion: 1,
		SessionID:     "ucs_" + strings.ToLower(ulid.New()),
		Messages:      []userChatMessage{},
		UpdatedAt:     time.Now().UnixMilli(),
	}
}

func decodeUserChatSession(raw model.JSON) userChatSession {
	var s userChatSession
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &s)
	}
	if s.SessionID == "" {
		s = newUserChatSession()
	}
	if s.SchemaVersion == 0 {
		s.SchemaVersion = 1
	}
	if s.Messages == nil {
		s.Messages = []userChatMessage{}
	}
	return s
}

func encodeUserChatSession(s userChatSession) model.JSON {
	s.UpdatedAt = time.Now().UnixMilli()
	raw, _ := json.Marshal(s)
	return model.JSON(raw)
}

// loadUserChatRow 读取会话；不存在则创建。lock=true 时走行锁。
func loadUserChatRow(ctx context.Context, uid uint64, lock bool) (*model.LlmChatSessionRow, error) {
	var row model.LlmChatSessionRow
	q := db.DB.WithContext(ctx)
	if lock {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	err := q.Where("user_id = ?", uid).First(&row).Error
	if err == nil {
		return &row, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	row = model.LlmChatSessionRow{
		UserID: uid, Session: encodeUserChatSession(newUserChatSession()), UpdatedAt: time.Now(),
	}
	if createErr := db.DB.WithContext(ctx).Create(&row).Error; createErr != nil {
		// 并发首次创建：回读既有行。
		if readErr := db.DB.WithContext(ctx).Where("user_id = ?", uid).First(&row).Error; readErr == nil {
			return &row, nil
		}
		return nil, createErr
	}
	return &row, nil
}

// RegisterUserChat 把顶部对话接口挂到 `/api/chat`（调用方已挂 UserAuth+CSRF+Audit）。
func RegisterUserChat(g *gin.RouterGroup) {
	g.GET("/session", userChatGet)
	g.PUT("/session/model", userChatSetModel)
	g.POST("/session/reset", userChatReset)
	g.POST("/attachments", userChatAttachmentUpload)
	g.POST("/send", userChatSend)
	g.POST("/cancel", userChatCancel)
}

func userChatGet(c *gin.Context) {
	uid := c.GetUint64("user_id")
	row, err := loadUserChatRow(c.Request.Context(), uid, false)
	if err != nil {
		fail(c, err)
		return
	}
	response.OK(c, decodeUserChatSession(row.Session))
}

func userChatSetModel(c *gin.Context) {
	uid := c.GetUint64("user_id")
	var in struct {
		ModelEntryID string `json:"modelEntryId"`
	}
	if !jsonBody(c, &in) {
		return
	}
	row, err := loadUserChatRow(c.Request.Context(), uid, false)
	if err != nil {
		fail(c, err)
		return
	}
	if row.ActiveMessageID != "" {
		response.FailDef(c, errs.CanvasSessionBusy)
		return
	}
	session := decodeUserChatSession(row.Session)
	session.ModelEntryID = strings.TrimSpace(in.ModelEntryID)
	row.Session = encodeUserChatSession(session)
	if err := db.DB.WithContext(c.Request.Context()).Save(row).Error; err != nil {
		fail(c, err)
		return
	}
	response.OK(c, session)
}

func userChatReset(c *gin.Context) {
	uid := c.GetUint64("user_id")
	row, err := loadUserChatRow(c.Request.Context(), uid, false)
	if err != nil {
		fail(c, err)
		return
	}
	if row.ActiveMessageID != "" {
		response.FailDef(c, errs.CanvasSessionBusy)
		return
	}
	old := decodeUserChatSession(row.Session)
	session := newUserChatSession()
	session.ModelEntryID = old.ModelEntryID
	row.Session = encodeUserChatSession(session)
	row.ActiveMessageID = ""
	row.ActiveStartedAt = nil
	if err := db.DB.WithContext(c.Request.Context()).Save(row).Error; err != nil {
		fail(c, err)
		return
	}
	response.OK(c, session)
}

func userChatAttachmentUpload(c *gin.Context) {
	uid := c.GetUint64("user_id")
	file, err := c.FormFile("file")
	if err != nil {
		response.FailDefMsg(c, errs.InvalidParam, "缺少附件")
		return
	}
	if file.Size <= 0 || file.Size > 20<<20 {
		response.FailDefMsg(c, errs.InvalidParam, "附件过大")
		return
	}
	handle, err := file.Open()
	if err != nil {
		response.FailDefMsg(c, errs.InvalidParam, "附件读取失败")
		return
	}
	defer handle.Close()
	data, err := io.ReadAll(io.LimitReader(handle, 20<<20))
	if err != nil {
		response.FailDefMsg(c, errs.InvalidParam, "附件读取失败")
		return
	}
	kind, mime, err := chatAttachmentKindOf(file.Filename)
	if err != nil {
		response.FailDefMsg(c, errs.InvalidParam, err.Error())
		return
	}
	if limit := chatAttachmentLimit(kind); int64(len(data)) > limit {
		response.FailDefMsg(c, errs.InvalidParam, "附件超过该类型上限")
		return
	}
	rec, err := upload.CreateLongTerm(c.Request.Context(), upload.CreateInput{
		UserID: uid, Filename: file.Filename, Size: int64(len(data)), Reader: bytes.NewReader(data),
	})
	if err != nil {
		fail(c, err)
		return
	}
	row := model.LlmChatAttachment{
		ID: "lca_" + strings.ToLower(ulid.New()), UserID: uid,
		Name: file.Filename, Kind: kind, Mime: mime, Size: int64(len(data)),
		LongtermFileID: rec.ID, CreatedAt: time.Now(), ExpiresAt: rec.ExpiresAt,
	}
	if err := db.DB.WithContext(c.Request.Context()).Create(&row).Error; err != nil {
		fail(c, err)
		return
	}
	response.OK(c, userChatAttachmentMeta{
		ID: row.ID, Name: row.Name, Kind: row.Kind, Mime: row.Mime, Size: row.Size,
		StorageKey: row.ID,
	})
}

func chatAttachmentKindOf(name string) (string, string, error) {
	switch strings.ToLower(path.Ext(name)) {
	case ".png":
		return "image", "image/png", nil
	case ".jpg", ".jpeg":
		return "image", "image/jpeg", nil
	case ".webp":
		return "image", "image/webp", nil
	case ".wav":
		return "audio", "audio/wav", nil
	case ".mp3":
		return "audio", "audio/mpeg", nil
	case ".mp4":
		return "video", "video/mp4", nil
	case ".webm":
		return "video", "video/webm", nil
	default:
		return "", "", errors.New("不支持的附件类型")
	}
}

func chatAttachmentLimit(kind string) int64 {
	switch kind {
	case "audio":
		return chatMaxAudioBytes
	case "video":
		return chatMaxVideoBytes
	default:
		return chatMaxImageBytes
	}
}

type userChatSendInput struct {
	Content       string   `json:"content"`
	AttachmentIDs []string `json:"attachmentIds"`
}

func userChatSend(c *gin.Context) {
	uid := c.GetUint64("user_id")
	var in userChatSendInput
	if !jsonBody(c, &in) {
		return
	}
	content := strings.TrimSpace(in.Content)
	if content == "" && len(in.AttachmentIDs) == 0 {
		response.FailDefMsg(c, errs.InvalidParam, "消息不能为空")
		return
	}

	row, err := loadUserChatRow(c.Request.Context(), uid, false)
	if err != nil {
		fail(c, err)
		return
	}
	session := decodeUserChatSession(row.Session)
	if strings.TrimSpace(session.ModelEntryID) == "" {
		response.FailDefMsg(c, errs.InvalidParam, "请先选择模型")
		return
	}
	resolved, err := usermodel.Resolve(c.Request.Context(), uid, session.ModelEntryID)
	if err != nil {
		if usermodel.IsRetiredEntry(c.Request.Context(), uid, session.ModelEntryID) {
			failChatErr(c, errs.CustomModelRetired)
			return
		}
		failChatErr(c, err)
		return
	}
	element := contractModel(resolved.Entry.ModelID)
	if element == nil {
		response.FailDefMsg(c, errs.UserAIProviderError, "模型契约不存在，请稍后重试")
		return
	}
	parts, err := resolveChatAttachmentParts(c.Request.Context(), uid, in.AttachmentIDs, siteBaseOf(c))
	if err != nil {
		response.FailDefMsg(c, errs.InvalidParam, err.Error())
		return
	}
	contentParts, err := buildChatContent(c.Request.Context(), chatInputCaps(element), parts)
	if err != nil {
		response.FailDefMsg(c, errs.InvalidParam, err.Error())
		return
	}
	body, err := buildUserChatBody(resolved.Entry, session.Messages, content, contentParts)
	if err != nil {
		response.FailDefMsg(c, errs.InvalidParam, err.Error())
		return
	}

	now := time.Now()
	assistantID := "ucm_" + strings.ToLower(ulid.New())
	userMsg := userChatMessage{
		ID: "ucm_" + strings.ToLower(ulid.New()), Role: "user", Content: content,
		Status: "done", CreatedAt: now.UnixMilli(),
		Attachments: attachmentMetasOf(c.Request.Context(), uid, in.AttachmentIDs),
	}
	assistantMsg := userChatMessage{ID: assistantID, Role: "assistant", Status: "streaming", CreatedAt: now.UnixMilli()}

	if err := claimUserChatSend(c.Request.Context(), uid, session.SessionID, session.ModelEntryID, userMsg, assistantMsg); err != nil {
		if errors.Is(err, errChatBusy) {
			response.FailDef(c, errs.CanvasSessionBusy)
			return
		}
		fail(c, err)
		return
	}

	ctx, cancel := context.WithCancel(c.Request.Context())
	key := fmt.Sprintf("%d:%s", uid, session.SessionID)
	userChatCancels.Store(key, cancel)
	defer func() {
		userChatCancels.Delete(key)
		cancel()
	}()

	c.Header("Content-Type", "text/event-stream; charset=utf-8")
	c.Header("Cache-Control", "no-store")
	c.Header("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)
	flusher, _ := c.Writer.(http.Flusher)
	writeEvent := func(event string, data any) {
		raw, _ := json.Marshal(data)
		_, _ = fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", event, raw)
		if flusher != nil {
			flusher.Flush()
		}
	}

	var stream *chatStream
	stream = &chatStream{
		userID: uid, modelID: chatLogModelOf(resolved.Entry), startedAt: now,
		onDelta: func(kind, delta string) {
			text, reasoning, _, _, _ := stream.snapshot()
			phase := "responding"
			thinkingDelta := ""
			if kind == "reasoning" {
				phase = "thinking"
				thinkingDelta = delta
			}
			writeEvent("delta", gin.H{
				"scope": "global", "sessionId": session.SessionID, "messageId": assistantID,
				"text": text, "thinkingText": reasoning,
				"delta": delta, "thinkingDelta": thinkingDelta,
				"phase": phase, "status": "streaming",
			})
		},
	}
	runCloudChatStream(ctx, c, uid, uid, "userchat:"+session.SessionID, "", body, stream)

	text, reasoning, frames, done, cancelled := stream.snapshot()
	status := "done"
	message := ""
	switch {
	case cancelled || ctx.Err() != nil:
		status = "cancelled"
	case frames == 0:
		status = "failed"
		message = "模型未返回内容"
	case !done:
		// 上游中断：已收内容照常返回，状态仍是 done（与桌面 truncated 同口径）。
	}
	// 客户端取消后 c.Request.Context() 已取消；终态落库必须用独立 context。
	saveCtx, cancelSave := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelSave()
	if err := finishUserChatSend(saveCtx, uid, assistantID, text, reasoning, status, message); err != nil {
		// 落库失败不能改已生成内容：用事件告知，不静默。
		message = "会话保存失败"
	}
	doneEvent := map[string]any{
		"scope": "global", "sessionId": session.SessionID, "messageId": assistantID,
		"text": text, "thinkingText": reasoning, "status": status,
	}
	if message != "" {
		doneEvent["error"] = message
	}
	writeEvent("done", doneEvent)
}

// claimUserChatSend 在行锁内检查并发并追加 user/assistant 消息。
func claimUserChatSend(ctx context.Context, uid uint64, sessionID, modelEntryID string, userMsg, assistantMsg userChatMessage) error {
	return db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row model.LlmChatSessionRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("user_id = ?", uid).First(&row).Error; err != nil {
			return err
		}
		// 进程崩溃/断线遗留：超过 2 分钟自动释放，避免永久 409。
		if row.ActiveMessageID != "" && row.ActiveStartedAt != nil && time.Since(*row.ActiveStartedAt) > 2*time.Minute {
			row.ActiveMessageID = ""
			row.ActiveStartedAt = nil
		}
		if row.ActiveMessageID != "" {
			return errChatBusy
		}
		session := decodeUserChatSession(row.Session)
		if session.SessionID != sessionID || session.ModelEntryID != modelEntryID {
			return errors.New("会话已切换，请重试")
		}
		session.Messages = append(session.Messages, userMsg, assistantMsg)
		session.Messages = trimUserChatMessages(session.Messages)
		now := time.Now()
		row.Session = encodeUserChatSession(session)
		row.ActiveMessageID = assistantMsg.ID
		row.ActiveStartedAt = &now
		row.UpdatedAt = now
		return tx.Save(&row).Error
	})
}

func finishUserChatSend(ctx context.Context, uid uint64, assistantID, text, reasoning, status, message string) error {
	return db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row model.LlmChatSessionRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("user_id = ?", uid).First(&row).Error; err != nil {
			return err
		}
		session := decodeUserChatSession(row.Session)
		for i := range session.Messages {
			if session.Messages[i].ID != assistantID {
				continue
			}
			session.Messages[i].Content = text
			session.Messages[i].ThinkingText = reasoning
			session.Messages[i].Status = status
			if message != "" {
				session.Messages[i].Error = message
			}
			break
		}
		row.Session = encodeUserChatSession(session)
		row.ActiveMessageID = ""
		row.ActiveStartedAt = nil
		row.UpdatedAt = time.Now()
		return tx.Save(&row).Error
	})
}

func trimUserChatMessages(messages []userChatMessage) []userChatMessage {
	if len(messages) <= userChatStoreLimit {
		return messages
	}
	return messages[len(messages)-userChatStoreLimit:]
}

func userChatCancel(c *gin.Context) {
	uid := c.GetUint64("user_id")
	var in struct {
		SessionID string `json:"sessionId"`
	}
	if !jsonBody(c, &in) {
		return
	}
	if cancel, ok := userChatCancels.Load(fmt.Sprintf("%d:%s", uid, in.SessionID)); ok {
		cancel.(context.CancelFunc)()
	}
	response.OK(c, gin.H{"ok": true})
}

// buildUserChatBody 把历史（仅文本）+ 当前内容块翻译成 OpenAI chat 请求体。
func buildUserChatBody(
	entry usermodel.ModelEntry,
	history []userChatMessage, prompt string, content []any,
) ([]byte, error) {
	messages := make([]map[string]any, 0, userChatContextLimit+1)
	start := 0
	if len(history) > userChatContextLimit {
		start = len(history) - userChatContextLimit
	}
	for _, item := range history[start:] {
		if item.Role != "user" && item.Role != "assistant" {
			continue
		}
		if strings.TrimSpace(item.Content) == "" {
			continue
		}
		messages = append(messages, map[string]any{"role": item.Role, "content": item.Content})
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
	// 自定义模型（BYOK）已清退：云端条目不带用户参数。
	return json.Marshal(body)
}

func resolveChatAttachmentParts(
	ctx context.Context, uid uint64, ids []string, siteBase string,
) ([]ChatInputPart, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var rows []model.LlmChatAttachment
	if err := db.DB.WithContext(ctx).
		Where("user_id = ? AND id IN ?", uid, ids).Find(&rows).Error; err != nil {
		return nil, err
	}
	byID := make(map[string]model.LlmChatAttachment, len(rows))
	for _, row := range rows {
		byID[row.ID] = row
	}
	parts := make([]ChatInputPart, 0, len(ids))
	for _, id := range ids {
		row, ok := byID[id]
		if !ok {
			return nil, errors.New("附件不存在或已过期")
		}
		attachment := row
		part := ChatInputPart{Kind: attachment.Kind}
		part.Read = func(ctx context.Context) ([]byte, string, error) {
			direct, err := upload.OpenLongTermDirect(ctx, attachment.LongtermFileID, 0, 0, false)
			if err != nil {
				return nil, "", err
			}
			defer direct.Body.Close()
			data, err := io.ReadAll(io.LimitReader(direct.Body, chatMaxVideoBytes+1))
			return data, attachment.Mime, err
		}
		if attachment.Kind == "video" {
			part.Publish = func(ctx context.Context, data []byte, mime string) (string, error) {
				key, err := sessionkey.Ensure(ctx, uid)
				if err != nil {
					return "", err
				}
				return canvasmedia.PublishRef(ctx, uid, key.ID, siteBase, attachment.Name, data)
			}
		}
		parts = append(parts, part)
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
				ID: row.ID, Name: row.Name, Kind: row.Kind, Mime: row.Mime, Size: row.Size, StorageKey: row.ID,
			})
		}
	}
	return out
}
