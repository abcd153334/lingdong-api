package canvasapi

import (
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
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/ulid"
	"lingdong-api/internal/pkg/uploadcfg"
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
	Format     string `json:"format,omitempty"`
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
	userChatContextLimit  = 20
	userChatStoreLimit    = 500
	userChatMaxInputChars = 100_000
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

// RegisterUserChat 把顶部对话接口挂到 `/api/user/chat`（调用方已挂 Audit+SessionTokenAuth+ScopeGuard）。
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
	cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	releaseUserChatAttachments(cleanupCtx, uid, userChatAttachmentIDs(old.Messages))
	cancel()
	response.OK(c, session)
}

func userChatAttachmentIDs(messages []userChatMessage) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0)
	for _, msg := range messages {
		for _, a := range msg.Attachments {
			if strings.TrimSpace(a.ID) == "" {
				continue
			}
			if _, ok := seen[a.ID]; ok {
				continue
			}
			seen[a.ID] = struct{}{}
			out = append(out, a.ID)
		}
	}
	return out
}

// releaseUserChatAttachments 释放不再被会话引用的附件：先真删长期文件，成功后再删附件行。
// 删除失败保留行并登记 `canvas_media_pending_deletes`，由 CanvasMediaPendingDeleteJob 真删。
func releaseUserChatAttachments(ctx context.Context, uid uint64, ids []string) {
	if len(ids) == 0 {
		return
	}
	var rows []model.LlmChatAttachment
	if err := db.DB.WithContext(ctx).Where("user_id = ? AND id IN ?", uid, ids).Find(&rows).Error; err != nil {
		logger.L().Warn("释放聊天附件：查询附件行失败", zap.Uint64("user_id", uid), zap.Error(err))
		return
	}
	for _, att := range rows {
		if err := upload.DeleteLongTermForce(ctx, att.LongtermFileID, upload.Scope{UserID: uid}); err != nil && !errors.Is(err, upload.ErrNotFound) {
			logger.L().Warn("释放在线聊天附件：删除长期文件失败，已登记待清理",
				zap.String("attachment_id", att.ID), zap.String("longterm_file_id", att.LongtermFileID), zap.Error(err))
			if perr := upload.RegisterPendingDelete(db.DB.WithContext(ctx), uid, att.LongtermFileID); perr != nil {
				logger.L().Warn("释放在线聊天附件：登记待清理失败",
					zap.String("attachment_id", att.ID), zap.Error(perr))
			}
			continue
		}
		if err := db.DB.WithContext(ctx).Where("id = ? AND user_id = ?", att.ID, uid).
			Delete(&model.LlmChatAttachment{}).Error; err != nil {
			logger.L().Warn("释放聊天附件：删除附件行失败", zap.String("attachment_id", att.ID), zap.Error(err))
		}
	}
}

func userChatAttachmentUpload(c *gin.Context) {
	uid := c.GetUint64("user_id")
	policy := uploadcfg.LLMPolicy()
	if !policy.Enabled {
		response.FailDefMsg(c, errs.InvalidParam, "上传功能已关闭")
		return
	}
	file, err := c.FormFile("file")
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			response.FailDef(c, errs.FileTooLarge)
			return
		}
		response.FailDefMsg(c, errs.InvalidParam, "缺少附件")
		return
	}
	if file.Size <= 0 {
		response.FailDefMsg(c, errs.InvalidParam, "附件为空")
		return
	}
	kind, mime, format, ok := policy.LLMKindOfFile(file.Filename)
	if !ok {
		response.FailDefMsg(c, errs.InvalidParam, "不支持的附件类型或以附件上传配置禁用了该后缀")
		return
	}
	if limit := policy.LLMMaxBytesOfKind(kind); limit > 0 && file.Size > limit {
		response.FailDefMsg(c, errs.FileTooLarge, fmt.Sprintf("%s附件不能超过 %dMB", llmKindLabel(kind), limit>>20))
		return
	}
	handle, err := file.Open()
	if err != nil {
		response.FailDefMsg(c, errs.InvalidParam, "附件读取失败")
		return
	}
	defer handle.Close()
	// 魔数校验复用上传域唯一实现，不在聊天附件里再写一张表。
	head := make([]byte, 512)
	n, readErr := io.ReadFull(handle, head)
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		response.FailDefMsg(c, errs.InvalidParam, "附件读取失败")
		return
	}
	if !upload.ValidateType(path.Ext(file.Filename), head[:n]) {
		response.FailDefMsg(c, errs.InvalidParam, "附件内容与文件类型不匹配")
		return
	}
	if _, err := handle.Seek(0, io.SeekStart); err != nil {
		response.FailDefMsg(c, errs.InvalidParam, "附件读取失败")
		return
	}
	rec, err := upload.CreateLongTerm(c.Request.Context(), upload.CreateInput{
		UserID: uid, Filename: file.Filename, Size: file.Size, Reader: handle,
		Origin: model.LongTermOriginChatAttachment,
	})
	if err != nil {
		failUploadErrCanvas(c, err)
		return
	}
	name := rec.Filename
	if name == "" {
		name = file.Filename
	}
	actualMime := rec.ContentType
	if actualMime == "" {
		actualMime = mime
	}
	if _, _, f, ok := policy.LLMKindOfFile(name); ok && f != "" {
		format = f
	}
	row := model.LlmChatAttachment{
		ID: "lca_" + strings.ToLower(ulid.New()), UserID: uid,
		Name: name, Kind: kind, Mime: actualMime, Size: int64(rec.SizeBytes),
		LongtermFileID: rec.ID, CreatedAt: time.Now(),
	}
	if err := db.DB.WithContext(c.Request.Context()).Create(&row).Error; err != nil {
		// 行创建失败必须补偿刚写入的长期文件，否则多出一个无人引用的长期对象。
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if derr := upload.DeleteLongTermForce(cleanupCtx, rec.ID, upload.Scope{UserID: uid}); derr != nil && !errors.Is(derr, upload.ErrNotFound) {
			logger.L().Warn("聊天附件行创建失败后的补偿删除失败，已登记待清理",
				zap.String("longterm_file_id", rec.ID), zap.Error(derr))
			if perr := upload.RegisterPendingDelete(db.DB.WithContext(cleanupCtx), uid, rec.ID); perr != nil {
				logger.L().Warn("聊天附件补偿删除登记待清理失败",
					zap.String("longterm_file_id", rec.ID), zap.Error(perr))
			}
		}
		cancel()
		fail(c, err)
		return
	}
	response.OK(c, userChatAttachmentMeta{
		ID: row.ID, Name: row.Name, Kind: row.Kind, Mime: row.Mime, Format: format,
		Size: row.Size, StorageKey: row.ID,
	})
}

func llmKindLabel(kind string) string {
	switch kind {
	case "image":
		return "图片"
	case "audio":
		return "音频"
	case "video":
		return "视频"
	case "document":
		return "文档"
	default:
		return "附件"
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
	if utf8.RuneCountInString(in.Content) > userChatMaxInputChars {
		response.FailDefMsg(c, errs.InvalidParam, "消息内容过长，请控制在 10 万字符以内")
		return
	}
	maxAttachments := uploadcfg.LLMPolicy().MaxAttachments
	if len(in.AttachmentIDs) > maxAttachments {
		response.FailDefMsg(c, errs.InvalidParam, fmt.Sprintf("一次最多添加 %d 个附件", maxAttachments))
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
	caps := chatInputCaps(element)
	contentParts, err := buildChatContent(c.Request.Context(), caps, parts)
	if err != nil {
		response.FailDefMsg(c, errs.InvalidParam, err.Error())
		return
	}
	body, err := buildUserChatBodyWithHistory(c.Request.Context(), uid, siteBaseOf(c), resolved.Entry, caps, session.Messages, content, contentParts)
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
		rc := http.NewResponseController(c.Writer)
		_ = rc.SetWriteDeadline(time.Now().Add(15 * time.Second))
		_, _ = fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", event, raw)
		if flusher != nil {
			flusher.Flush()
		}
		_ = rc.SetWriteDeadline(time.Time{})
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
	case stream.idemReplay:
		status = "failed"
		message = errs.IdempotentReplay.Message
	case frames == 0:
		status = "failed"
		if failure := stream.failureSnapshot(); failure != nil && failure.message != "" {
			message = failure.message
		} else {
			message = "模型未返回内容"
		}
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
