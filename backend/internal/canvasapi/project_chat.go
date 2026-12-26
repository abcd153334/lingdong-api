package canvasapi

import (
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/collab/acl"
	"lingdong-api/internal/collab/chatview"
	"lingdong-api/internal/collab/events"
	"lingdong-api/internal/collab/protocol"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/ulid"
	"lingdong-api/internal/service/storageusage"
)

// projectOwnerIDTx 读取项目 owner（project_members 为唯一真相）；无 owner 返回 0。
func projectOwnerIDTx(tx *gorm.DB, projectID string) (uint64, error) {
	var ids []uint64
	if err := tx.Raw(`SELECT user_id FROM project_members
		WHERE project_id = ? AND role = 'owner' LIMIT 1`, projectID).Scan(&ids).Error; err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	return ids[0], nil
}

// attachmentsPresent 判断消息附件 JSON 是否非空（空数组/空对象/空白均视为无附件）。
func attachmentsPresent(raw model.JSON) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed != "" && trimmed != "[]" && trimmed != "null" && trimmed != "{}"
}

// notifyUsageChanged 在事务内入队项目 owner 的用量失效事件（无 owner / 出错静默跳过）。
func notifyUsageChanged(tx *gorm.DB, projectID string) error {
	ownerID, err := projectOwnerIDTx(tx, projectID)
	if err != nil || ownerID == 0 {
		return err
	}
	return storageusage.EnqueueUsageChanged(tx, ownerID)
}

const (
	projectChatMaxBodyRunes   = 4000
	projectChatMaxAttachments = 10
	// 聊天附件单文件上限：必须与桌面端 `MAX_CHAT_ATTACHMENT_BYTES`（apps/desktop/src/lib/collab-api.ts）一致。
	projectChatMaxAttachmentBytes = 50 * 1024 * 1024
)

// lockChatSeq 用事务级 advisory lock 串行化单项目聊天 seq 分配。
func lockChatSeq(tx *gorm.DB, projectID string) error {
	return tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?))", "canvas_chat:"+projectID).Error
}

func nextChatSeqTx(tx *gorm.DB, projectID string) (int64, error) {
	if err := lockChatSeq(tx, projectID); err != nil {
		return 0, err
	}
	var maxSeq int64
	if err := tx.Table("project_chat_messages").
		Where("project_id = ?", projectID).
		Select("COALESCE(MAX(seq), 0)").Scan(&maxSeq).Error; err != nil {
		return 0, err
	}
	return maxSeq + 1, nil
}

func chatMessageView(m *model.ProjectChatMessage, username, avatar string) protocol.ChatMessageView {
	return chatview.Build(m, username, avatar)
}

func loadChatMessageView(tx *gorm.DB, m *model.ProjectChatMessage) protocol.ChatMessageView {
	username, avatar := userSummaryTx(tx, m.SenderID)
	return chatMessageView(m, username, avatar)
}

func validateChatAttachments(tx *gorm.DB, projectID string, attachments []protocol.ChatAttachment) error {
	if len(attachments) > projectChatMaxAttachments {
		return errs.InvalidParam.WithMessage("附件数量超过上限")
	}
	if len(attachments) == 0 {
		return nil
	}
	// 与项目删除（FOR UPDATE）互斥；锁序固定为 项目行 → blob 行。
	var projectIDs []string
	if err := tx.Raw(`SELECT id FROM canvas_projects WHERE id = ? FOR KEY SHARE`, projectID).
		Scan(&projectIDs).Error; err != nil {
		return err
	}
	if len(projectIDs) == 0 {
		return errs.CanvasProjectNotFound
	}
	// 锁序：项目行（已锁）→ 用户配额 advisory → blob 行，与路径写入保持一致。
	if ownerID, oerr := projectOwnerIDTx(tx, projectID); oerr != nil {
		return oerr
	} else if ownerID > 0 {
		if err := storageusage.AdvisoryLockTx(tx, ownerID); err != nil {
			return err
		}
	}
	ids := make([]string, 0, len(attachments))
	seen := map[string]struct{}{}
	for _, a := range attachments {
		if len(a.BlobID) != 64 {
			return errs.InvalidParam.WithMessage("附件引用不合法")
		}
		for i := 0; i < len(a.BlobID); i++ {
			c := a.BlobID[i]
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
				return errs.InvalidParam.WithMessage("附件引用不合法")
			}
		}
		if utf8.RuneCountInString(a.Name) > 255 {
			return errs.InvalidParam.WithMessage("附件名称过长")
		}
		if len(a.Mime) > 128 {
			return errs.InvalidParam.WithMessage("附件类型不合法")
		}
		if a.Size <= 0 || a.Size > projectChatMaxAttachmentBytes {
			return errs.InvalidParam.WithMessage("附件大小不合法")
		}
		if _, dup := seen[a.BlobID]; !dup {
			seen[a.BlobID] = struct{}{}
			ids = append(ids, a.BlobID)
		}
	}
	type blobMeta struct {
		Sha256 string
		Size   int64
		Mime   string
	}
	var rows []blobMeta
	if err := tx.Table("blobs").Clauses(clause.Locking{Strength: "SHARE"}).
		Select("sha256", "size", "mime").
		Where("sha256 IN ? AND deleting_at IS NULL", ids).
		Order("sha256 ASC").Find(&rows).Error; err != nil {
		return err
	}
	blobByID := make(map[string]blobMeta, len(rows))
	for _, r := range rows {
		blobByID[r.Sha256] = r
	}
	var linked []string
	if err := tx.Table("project_blobs").Where("project_id = ? AND blob_id IN ?", projectID, ids).
		Pluck("blob_id", &linked).Error; err != nil {
		return err
	}
	linkedSet := make(map[string]struct{}, len(linked))
	for _, id := range linked {
		linkedSet[id] = struct{}{}
	}
	for _, a := range attachments {
		meta, exists := blobByID[a.BlobID]
		if !exists {
			return errs.InvalidParam.WithMessage("附件尚未上传")
		}
		if _, owned := linkedSet[a.BlobID]; !owned {
			return errs.InvalidParam.WithMessage("附件不属于当前项目")
		}
		if meta.Size != a.Size {
			return errs.InvalidParam.WithMessage("附件大小不匹配")
		}
	}
	return nil
}

func validateMentions(tx *gorm.DB, projectID string, mentions []uint64, actorID uint64) ([]uint64, error) {
	if len(mentions) == 0 {
		return nil, nil
	}
	seen := map[uint64]struct{}{}
	uniq := make([]uint64, 0, len(mentions))
	for _, id := range mentions {
		if id == 0 {
			return nil, errs.InvalidParam.WithMessage("提及对象不合法")
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		if id == actorID {
			continue
		}
		uniq = append(uniq, id)
	}
	if len(uniq) == 0 {
		return nil, nil
	}
	var memberIDs []uint64
	if err := tx.Model(&model.ProjectMember{}).
		Where("project_id = ? AND user_id IN ?", projectID, uniq).
		Pluck("user_id", &memberIDs).Error; err != nil {
		return nil, err
	}
	memberSet := make(map[uint64]struct{}, len(memberIDs))
	for _, id := range memberIDs {
		memberSet[id] = struct{}{}
	}
	out := make([]uint64, 0, len(uniq))
	for _, id := range uniq {
		if _, ok := memberSet[id]; !ok {
			return nil, errs.InvalidParam.WithMessage("提及了非项目成员")
		}
		out = append(out, id)
	}
	return out, nil
}

// appendSystemMessageTx 在项目聊天中写入一条系统消息（加入/转让等事件）。
func appendSystemMessageTx(tx *gorm.DB, projectID, text string) (*model.ProjectChatMessage, error) {
	seq, err := nextChatSeqTx(tx, projectID)
	if err != nil {
		return nil, err
	}
	body, err := model.NewJSON(protocol.ChatMessageBody{Text: text})
	if err != nil {
		return nil, err
	}
	msg := &model.ProjectChatMessage{
		ID:        ulid.New(),
		ProjectID: projectID,
		Seq:       seq,
		SenderID:  0,
		Kind:      "system",
		Body:      body,
		CreatedAt: time.Now(),
	}
	if err := tx.Create(msg).Error; err != nil {
		return nil, err
	}
	view := chatMessageView(msg, "", "")
	if _, err := events.Enqueue(tx, projectID, "", events.EventChatMessage, map[string]any{
		"message": view,
	}); err != nil {
		return nil, err
	}
	return msg, nil
}

// listChatMessages GET /api/canvas/projects/:pid/project-chat/messages
func listChatMessages(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapRead)
	if !ok {
		return
	}
	pid := acc.Project.ID
	limit := 50
	if raw := strings.TrimSpace(c.Query("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 100 {
			limit = n
		}
	}
	q := db.DB.Where("project_id = ?", pid)
	beforeRaw := strings.TrimSpace(c.Query("beforeSeq"))
	if beforeRaw != "" {
		if n, err := strconv.ParseInt(beforeRaw, 10, 64); err == nil && n > 0 {
			q = q.Where("seq < ?", n)
		}
	}
	var rows []model.ProjectChatMessage
	if err := q.Order("seq DESC").Limit(limit).Find(&rows).Error; err != nil {
		failErr(c, err)
		return
	}
	// 输出按时间正序。
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	userCache := map[uint64][2]string{}
	items := make([]protocol.ChatMessageView, 0, len(rows))
	for i := range rows {
		m := &rows[i]
		var name, avatar string
		if m.SenderID != 0 {
			if v, ok := userCache[m.SenderID]; ok {
				name, avatar = v[0], v[1]
			} else {
				name, avatar = userSummary(m.SenderID)
				userCache[m.SenderID] = [2]string{name, avatar}
			}
		}
		items = append(items, chatMessageView(m, name, avatar))
	}
	var latestSeq int64
	if beforeRaw == "" && len(rows) > 0 {
		// 最新一页的最后一条即全项目最新 seq，省一次 MAX 查询。
		latestSeq = rows[len(rows)-1].Seq
	} else {
		_ = db.DB.Table("project_chat_messages").Where("project_id = ?", pid).
			Select("COALESCE(MAX(seq), 0)").Scan(&latestSeq).Error
	}
	var read model.ProjectChatRead
	lastRead := int64(0)
	if err := db.DB.Where("project_id = ? AND user_id = ?", pid, acc.Member.UserID).First(&read).Error; err == nil {
		lastRead = read.LastReadSeq
	}
	var nextCursor *int64
	if len(rows) > 0 && len(rows) == limit {
		oldest := rows[0].Seq
		nextCursor = &oldest
	}
	response.OK(c, protocol.ChatHistoryResponse{
		Messages:    items,
		NextCursor:  nextCursor,
		LastReadSeq: lastRead,
		LatestSeq:   latestSeq,
	})
}

// sendChatMessage POST /api/canvas/projects/:pid/project-chat/messages
func sendChatMessage(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapChatSend)
	if !ok {
		return
	}
	pid := acc.Project.ID
	uid := acc.Member.UserID
	var req protocol.SendChatMessageRequest
	if !jsonBody(c, &req) {
		return
	}
	clientMsgID := strings.TrimSpace(req.ClientMessageID)
	if clientMsgID == "" || len(clientMsgID) > 64 {
		response.FailDef(c, errs.InvalidParam.WithMessage("缺少消息幂等标识"))
		return
	}
	text := req.Text
	if strings.TrimSpace(text) == "" && len(req.Attachments) == 0 {
		response.FailDef(c, errs.InvalidParam.WithMessage("消息内容不能为空"))
		return
	}
	if utf8.RuneCountInString(text) > projectChatMaxBodyRunes {
		response.FailDef(c, errs.InvalidParam.WithMessage("消息内容过长"))
		return
	}
	var rawBody model.JSON
	if b, err := model.NewJSON(protocol.ChatMessageBody{Text: text}); err == nil {
		rawBody = b
	} else {
		response.FailDef(c, errs.Internal)
		return
	}
	attachmentsRaw := model.JSON([]byte("[]"))
	if len(req.Attachments) > 0 {
		j, err := model.NewJSON(req.Attachments)
		if err != nil {
			response.FailDef(c, errs.Internal)
			return
		}
		attachmentsRaw = j
	}
	now := time.Now()
	var view protocol.ChatMessageView
	err := db.DB.Transaction(func(tx *gorm.DB) error {
		seq, err := nextChatSeqTx(tx, pid)
		if err != nil {
			return err
		}
		// 幂等重放：同发送者同 clientMessageId 已存在则直接返回。
		var existing model.ProjectChatMessage
		if err := tx.Where("project_id = ? AND sender_id = ? AND client_message_id = ?", pid, uid, clientMsgID).
			First(&existing).Error; err == nil {
			view = loadChatMessageView(tx, &existing)
			return nil
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		mentions, err := validateMentions(tx, pid, req.Mentions, uid)
		if err != nil {
			return err
		}
		if err := validateChatAttachments(tx, pid, req.Attachments); err != nil {
			return err
		}
		var replyTo *string
		if r := strings.TrimSpace(req.ReplyTo); r != "" {
			var target model.ProjectChatMessage
			if err := tx.Where("id = ? AND project_id = ?", r, pid).First(&target).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return errs.CanvasChatMessageNotFound
				}
				return err
			}
			if target.DeletedAt != nil {
				return errs.CanvasChatMessageNotFound
			}
			replyTo = &r
		}
		mentionsJSON, _ := model.NewJSON(mentions)
		if len(mentions) == 0 {
			mentionsJSON = model.JSON([]byte("[]"))
		}
		msg := &model.ProjectChatMessage{
			ID: ulid.New(), ProjectID: pid, Seq: seq,
			ClientMessageID: clientMsgID, SenderID: uid, Kind: "text",
			Body: rawBody, ReplyTo: replyTo, Mentions: mentionsJSON, Attachments: attachmentsRaw,
			CreatedAt: now,
		}
		if err := tx.Create(msg).Error; err != nil {
			return err
		}
		// 新增 live ref（聊天附件）：写后权威校验并刷新 blob 最近使用时间。
		if len(req.Attachments) > 0 {
			blobIDs := make([]string, 0, len(req.Attachments))
			for _, a := range req.Attachments {
				blobIDs = append(blobIDs, a.BlobID)
			}
			if err := tx.Exec(`UPDATE blobs SET last_used_at = now() WHERE sha256 IN ? AND deleting_at IS NULL`, blobIDs).Error; err != nil {
				return err
			}
			// 聊天附件落库即从待绑定上传转为 live ref，避免 pending 与 live 重复计量。
			if err := storageusage.ClearUploadPendingTx(tx, pid, blobIDs); err != nil {
				return err
			}
			ownerID, oerr := projectOwnerIDTx(tx, pid)
			if oerr != nil {
				return oerr
			}
			if ownerID > 0 {
				if qerr := storageusage.EnsureWithinQuotaTx(tx, ownerID); qerr != nil {
					return qerr
				}
				if err := storageusage.EnqueueUsageChanged(tx, ownerID); err != nil {
					return err
				}
			}
		}
		view = loadChatMessageView(tx, msg)
		if _, err := events.Enqueue(tx, pid, "", events.EventChatMessage, map[string]any{
			"message": view,
		}); err != nil {
			return err
		}
		// @提及通知（排除发送者；在事务内写持久化通知 + outbox）。
		for _, mentioned := range mentions {
			if _, err := events.CreateNotification(tx, pid, mentioned, "chat_mention", map[string]any{
				"projectId": pid, "projectName": acc.Project.Name,
				"messageId": msg.ID, "seq": msg.Seq, "senderId": uid, "senderName": view.SenderName,
				"preview": truncateRunes(text, 80),
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, gin.H{"message": view})
}

func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max])
}

type chatReadReq struct {
	LastReadSeq int64 `json:"lastReadSeq"`
}

// markChatRead POST /api/canvas/projects/:pid/project-chat/read
func markChatRead(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapRead)
	if !ok {
		return
	}
	pid := acc.Project.ID
	uid := acc.Member.UserID
	var req chatReadReq
	if !jsonBody(c, &req) {
		return
	}
	if req.LastReadSeq < 0 {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	var latest int64
	_ = db.DB.Table("project_chat_messages").Where("project_id = ?", pid).
		Select("COALESCE(MAX(seq), 0)").Scan(&latest).Error
	if req.LastReadSeq > latest {
		req.LastReadSeq = latest
	}
	stored := req.LastReadSeq
	advanced := false
	err := db.DB.Transaction(func(tx *gorm.DB) error {
		for attempt := 0; attempt < 2; attempt++ {
			var existing model.ProjectChatRead
			findErr := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("project_id = ? AND user_id = ?", pid, uid).First(&existing).Error
			if findErr == nil {
				if existing.LastReadSeq >= req.LastReadSeq {
					stored = existing.LastReadSeq
					return nil
				}
				if err := tx.Model(&model.ProjectChatRead{}).
					Where("project_id = ? AND user_id = ?", pid, uid).
					Updates(map[string]any{"last_read_seq": req.LastReadSeq, "updated_at": time.Now()}).Error; err != nil {
					return err
				}
				stored = req.LastReadSeq
				advanced = true
				break
			} else if !errors.Is(findErr, gorm.ErrRecordNotFound) {
				return findErr
			}
			row := model.ProjectChatRead{
				ProjectID: pid, UserID: uid, LastReadSeq: req.LastReadSeq, UpdatedAt: time.Now(),
			}
			res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				// 并发首次插入：重读当前值后重新判定。
				continue
			}
			stored = req.LastReadSeq
			advanced = true
			break
		}
		if !advanced {
			return nil
		}
		// 已读水位与事件必须同事务：业务回滚时事件不得外泄，业务提交时事件不得丢失。
		_, err := events.Enqueue(tx, pid, "", events.EventChatRead, map[string]any{
			"projectId": pid, "userId": uid, "lastReadSeq": stored,
		})
		return err
	})
	if err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, gin.H{"lastReadSeq": stored})
}

// deleteChatMessage DELETE /api/canvas/projects/:pid/project-chat/messages/:id
func deleteChatMessage(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapRead)
	if !ok {
		return
	}
	pid := acc.Project.ID
	uid := acc.Member.UserID
	msgID := strings.TrimSpace(c.Param("id"))
	var view protocol.ChatMessageView
	err := db.DB.Transaction(func(tx *gorm.DB) error {
		var msg model.ProjectChatMessage
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND project_id = ?", msgID, pid).First(&msg).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errs.CanvasChatMessageNotFound
			}
			return err
		}
		if msg.SenderID != uid && !acl.CanManageMembers(acc.Role) {
			return errs.Forbidden
		}
		if msg.DeletedAt == nil {
			now := time.Now()
			emptyBody := model.JSON([]byte("{}"))
			emptyArr := model.JSON([]byte("[]"))
			hadAttachments := attachmentsPresent(msg.Attachments)
			if err := tx.Model(&model.ProjectChatMessage{}).
				Where("id = ? AND project_id = ?", msgID, pid).
				Updates(map[string]any{
					"deleted_at":  now,
					"body":        emptyBody,
					"attachments": emptyArr,
					"mentions":    emptyArr,
					"reply_to":    nil,
				}).Error; err != nil {
				return err
			}
			msg.DeletedAt = &now
			msg.Body = emptyBody
			msg.Attachments = emptyArr
			msg.Mentions = emptyArr
			msg.ReplyTo = nil
			view = loadChatMessageView(tx, &msg)
			if _, err := events.Enqueue(tx, pid, "", events.EventChatMessageUpdated, map[string]any{
				"message": view,
			}); err != nil {
				return err
			}
			if hadAttachments {
				if err := notifyUsageChanged(tx, pid); err != nil {
					return err
				}
			}
		} else {
			view = loadChatMessageView(tx, &msg)
		}
		return nil
	})
	if err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, gin.H{"message": view})
}

// recallChatMessage POST /api/canvas/projects/:pid/project-chat/messages/:id/recall
func recallChatMessage(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapRead)
	if !ok {
		return
	}
	pid := acc.Project.ID
	uid := acc.Member.UserID
	msgID := strings.TrimSpace(c.Param("id"))
	var view protocol.ChatMessageView
	err := db.DB.Transaction(func(tx *gorm.DB) error {
		var msg model.ProjectChatMessage
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND project_id = ?", msgID, pid).First(&msg).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errs.CanvasChatMessageNotFound
			}
			return err
		}
		if msg.Kind != "text" || msg.SenderID != uid {
			return errs.Forbidden.WithMessage("只能撤回自己的消息")
		}
		if msg.DeletedAt != nil {
			return errs.InvalidParam.WithMessage("消息已删除，无法撤回")
		}
		if msg.RecalledAt != nil {
			view = loadChatMessageView(tx, &msg)
			return nil
		}
		now := time.Now()
		emptyBody := model.JSON([]byte("{}"))
		emptyArr := model.JSON([]byte("[]"))
		hadAttachments := attachmentsPresent(msg.Attachments)
		if err := tx.Model(&model.ProjectChatMessage{}).
			Where("id = ? AND project_id = ?", msgID, pid).
			Updates(map[string]any{
				"recalled_at": now,
				"body":        emptyBody,
				"attachments": emptyArr,
				"mentions":    emptyArr,
				"reply_to":    nil,
			}).Error; err != nil {
			return err
		}
		msg.RecalledAt = &now
		msg.Body = emptyBody
		msg.Attachments = emptyArr
		msg.Mentions = emptyArr
		msg.ReplyTo = nil
		view = loadChatMessageView(tx, &msg)
		if _, err := events.Enqueue(tx, pid, "", events.EventChatMessageUpdated, map[string]any{
			"message": view,
		}); err != nil {
			return err
		}
		if hadAttachments {
			return notifyUsageChanged(tx, pid)
		}
		return nil
	})
	if err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, gin.H{"message": view})
}
