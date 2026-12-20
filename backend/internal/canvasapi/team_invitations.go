package canvasapi

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/collab/acl"
	"lingdong-api/internal/collab/events"
	"lingdong-api/internal/collab/protocol"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/ulid"
)

const (
	inviteLinkDefaultTTLSeconds = 7 * 24 * 3600
	inviteLinkMinTTLSeconds     = 3600
	inviteLinkMaxTTLSeconds     = 30 * 24 * 3600
	inviteLinkDefaultMaxUses    = 10
	inviteLinkMaxUsesLimit      = 100000
)

func timePtrString(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

func invitationToView(inv *model.ProjectInvitation, inviterName string) protocol.ProjectInvitationView {
	return protocol.ProjectInvitationView{
		ID:           inv.ID,
		ProjectID:    inv.ProjectID,
		Kind:         inv.Kind,
		Role:         inv.Role,
		InviterID:    inv.InviterID,
		InviterName:  inviterName,
		TargetUserID: inv.TargetUserID,
		TokenPrefix:  inv.TokenPrefix,
		ExpiresAt:    timePtrString(inv.ExpiresAt),
		MaxUses:      inv.MaxUses,
		UsedCount:    inv.UsedCount,
		RevokedAt:    timePtrString(inv.RevokedAt),
		CreatedAt:    inv.CreatedAt.UTC().Format(time.RFC3339),
		LastUsedAt:   timePtrString(inv.LastUsedAt),
	}
}

// validateLinkInvitation 校验链接邀请当前是否可用；按 revoked → expired → exhausted 顺序返回明确错误。
func validateLinkInvitation(inv *model.ProjectInvitation, now time.Time) error {
	if inv.Kind != model.InvitationKindLink || len(inv.TokenHash) == 0 {
		return errs.CanvasInvitationInvalid
	}
	if inv.RevokedAt != nil {
		return errs.CanvasInvitationRevoked
	}
	if inv.ExpiresAt != nil && !now.Before(*inv.ExpiresAt) {
		return errs.CanvasInvitationExpired
	}
	if inv.MaxUses != nil && inv.UsedCount >= *inv.MaxUses {
		return errs.CanvasInvitationExhausted
	}
	return nil
}

func loadInvitationByToken(tx *gorm.DB, token string, lock bool) (*model.ProjectInvitation, error) {
	token = strings.TrimSpace(token)
	if len(token) < 16 || len(token) > 200 {
		return nil, errs.CanvasInvitationInvalid
	}
	hash := hashInviteToken(token)
	q := tx.Where("token_hash = ? AND kind = ?", hash, model.InvitationKindLink)
	if lock {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	var inv model.ProjectInvitation
	if err := q.First(&inv).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errs.CanvasInvitationInvalid
		}
		return nil, err
	}
	return &inv, nil
}

// directInvite POST /api/canvas/projects/:pid/team/invitations/direct
//
// 直接邀请（用户 ID / 用户名 / 手机 / 邮箱精确匹配）：默认即时加入项目。
func directInvite(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapManageTeam)
	if !ok {
		return
	}
	var req protocol.CreateDirectInvitationRequest
	if !jsonBody(c, &req) {
		return
	}
	identifierType := strings.TrimSpace(req.IdentifierType)
	role := strings.TrimSpace(req.Role)
	if !acl.ValidInviteRole(role) {
		response.FailDef(c, errs.InvalidParam.WithMessage("无效的邀请角色"))
		return
	}
	if !acl.CanGrantRole(acc.Role, role) {
		response.FailDef(c, errs.CanvasInvitationRoleForbidden)
		return
	}
	if strings.TrimSpace(req.Identifier) == "" {
		response.FailDef(c, errs.InvalidParam.WithMessage("请输入要邀请的用户标识"))
		return
	}
	target, err := findUserByIdentifier(db.DB, identifierType, req.Identifier)
	if err != nil {
		failErr(c, err)
		return
	}
	if target.ID == acc.Member.UserID {
		response.FailDef(c, errs.InvalidParam.WithMessage("不能邀请自己"))
		return
	}
	if target.Status != 1 {
		response.FailDef(c, errs.Forbidden.WithMessage("该账号已停用，无法邀请加入项目"))
		return
	}
	pid := acc.Project.ID
	actorID := acc.Member.UserID
	actorName := targetOwnerName(pid, actorID)
	var resp protocol.DirectInvitationResponse
	err = db.DB.Transaction(func(tx *gorm.DB) error {
		var existing model.ProjectMember
		findErr := tx.Where("project_id = ? AND user_id = ?", pid, target.ID).First(&existing).Error
		var member model.ProjectMember
		created := false
		now := time.Now()
		switch {
		case findErr == nil:
			member = existing
			resp.AlreadyMember = true
		case errors.Is(findErr, gorm.ErrRecordNotFound):
			cand := model.ProjectMember{
				ProjectID: pid, UserID: target.ID, Role: role,
				InvitedBy: &actorID, JoinedAt: now, UpdatedAt: now,
			}
			res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&cand)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				if err := tx.Where("project_id = ? AND user_id = ?", pid, target.ID).First(&member).Error; err != nil {
					return err
				}
				resp.AlreadyMember = true
			} else {
				member = cand
				created = true
			}
		default:
			return findErr
		}
		if created {
			// 团队项目默认开启成员生成（仅首次成为团队且从未配置过策略时生效）。
			if err := maybeEnableTeamMemberGenerationTx(tx, pid); err != nil {
				return err
			}
			inv := model.ProjectInvitation{
				ID: ulid.New(), ProjectID: pid, InviterID: actorID,
				Kind: model.InvitationKindDirect, TargetUserID: &target.ID, Role: role,
				UsedCount: 1, CreatedAt: now, LastUsedAt: &now, UpdatedAt: now,
			}
			if err := tx.Create(&inv).Error; err != nil {
				return err
			}
			resp.InvitationID = inv.ID
			if _, err := events.CreateActivity(tx, pid, actorID, "member.invited", strconv.FormatUint(target.ID, 10), map[string]any{
				"userId": target.ID, "role": role, "identifierType": identifierType, "invitationId": inv.ID,
			}); err != nil {
				return err
			}
			if _, err := events.CreateNotification(tx, pid, target.ID, "project_invited", map[string]any{
				"projectId": pid, "projectName": acc.Project.Name, "role": role,
				"inviterId": actorID, "inviterName": actorName, "invitationId": inv.ID,
			}); err != nil {
				return err
			}
			if _, err := events.Enqueue(tx, pid, "", events.EventMemberChanged, map[string]any{
				"projectId": pid, "userId": target.ID, "role": role, "action": "added",
			}); err != nil {
				return err
			}
			if _, err := appendSystemMessageTx(tx, pid, actorName+" 邀请 "+target.Username+" 加入项目"); err != nil {
				return err
			}
		}
		resp.Member = memberViewFromUser(&member, target)
		return nil
	})
	if err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, resp)
}

func targetOwnerName(projectID string, userID uint64) string {
	_ = projectID
	name, _ := userSummary(userID)
	return name
}

type createLinkInvitationReq struct {
	Role             string `json:"role"`
	ExpiresInSeconds *int64 `json:"expiresInSeconds"`
	MaxUses          *int   `json:"maxUses"`
}

// createLinkInvitation POST /api/canvas/projects/:pid/team/invitations/link
func createLinkInvitation(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapManageTeam)
	if !ok {
		return
	}
	var req createLinkInvitationReq
	if !jsonBody(c, &req) {
		return
	}
	role := strings.TrimSpace(req.Role)
	if !acl.ValidInviteRole(role) {
		response.FailDef(c, errs.InvalidParam.WithMessage("无效的邀请角色"))
		return
	}
	if !acl.CanGrantRole(acc.Role, role) {
		response.FailDef(c, errs.CanvasInvitationRoleForbidden)
		return
	}
	ttl := int64(inviteLinkDefaultTTLSeconds)
	if req.ExpiresInSeconds != nil {
		ttl = *req.ExpiresInSeconds
	}
	if ttl < inviteLinkMinTTLSeconds || ttl > inviteLinkMaxTTLSeconds {
		response.FailDef(c, errs.InvalidParam.WithMessage("有效期需在 1 小时到 30 天之间"))
		return
	}
	// maxUses 语义：未传 → 默认 10 次；传 0 → 不限次数；>0 → 上限。
	var maxUses *int
	if req.MaxUses == nil {
		v := inviteLinkDefaultMaxUses
		maxUses = &v
	} else if *req.MaxUses > 0 {
		if *req.MaxUses > inviteLinkMaxUsesLimit {
			response.FailDef(c, errs.InvalidParam.WithMessage("使用次数上限过大"))
			return
		}
		v := *req.MaxUses
		maxUses = &v
	} else if *req.MaxUses < 0 {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	token, hash, prefix, err := generateInviteToken()
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	now := time.Now()
	expiresAt := now.Add(time.Duration(ttl) * time.Second)
	pid := acc.Project.ID
	actorID := acc.Member.UserID
	inv := model.ProjectInvitation{
		ID: ulid.New(), ProjectID: pid, InviterID: actorID,
		Kind: model.InvitationKindLink, Role: role,
		TokenHash: hash, TokenPrefix: prefix,
		ExpiresAt: &expiresAt, MaxUses: maxUses,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := db.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&inv).Error; err != nil {
			return err
		}
		if _, err := events.CreateActivity(tx, pid, actorID, "invitation.link_created", inv.ID, map[string]any{
			"invitationId": inv.ID, "role": role, "expiresAt": expiresAt.UTC().Format(time.RFC3339), "maxUses": maxUses,
		}); err != nil {
			return err
		}
		_, err := events.Enqueue(tx, pid, "", events.EventInvitationChanged, map[string]any{
			"projectId": pid, "action": "link_created", "invitationId": inv.ID,
		})
		return err
	}); err != nil {
		failErr(c, err)
		return
	}
	actorName, _ := userSummary(actorID)
	response.OK(c, protocol.CreateLinkInvitationResponse{
		Invitation: invitationToView(&inv, actorName),
		Token:      token,
		URL:        inviteURL(c, token),
	})
}

// listInvitations GET /api/canvas/projects/:pid/team/invitations
func listInvitations(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapManageTeam)
	if !ok {
		return
	}
	type row struct {
		model.ProjectInvitation
		InviterName string
	}
	var rows []row
	if err := db.DB.Table("project_invitations AS i").
		Select("i.*, COALESCE(u.username, '') AS inviter_name").
		Joins("LEFT JOIN users u ON u.id = i.inviter_id").
		Where("i.project_id = ?", acc.Project.ID).
		Order("i.created_at DESC").Limit(200).Scan(&rows).Error; err != nil {
		failErr(c, err)
		return
	}
	items := make([]protocol.ProjectInvitationView, 0, len(rows))
	for i := range rows {
		items = append(items, invitationToView(&rows[i].ProjectInvitation, rows[i].InviterName))
	}
	response.OK(c, gin.H{"invitations": items})
}

type updateInvitationReq struct {
	Role             *string `json:"role"`
	ExpiresInSeconds *int64  `json:"expiresInSeconds"`
	MaxUses          *int    `json:"maxUses"`
}

// updateInvitation PATCH /api/canvas/projects/:pid/team/invitations/:id
func updateInvitation(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapManageTeam)
	if !ok {
		return
	}
	var req updateInvitationReq
	if !jsonBody(c, &req) {
		return
	}
	pid := acc.Project.ID
	invID := strings.TrimSpace(c.Param("id"))
	var updated model.ProjectInvitation
	err := db.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND project_id = ?", invID, pid).First(&updated).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errs.CanvasInvitationInvalid
			}
			return err
		}
		if updated.Kind != model.InvitationKindLink || updated.RevokedAt != nil {
			return errs.CanvasInvitationInvalid
		}
		updates := map[string]any{"updated_at": time.Now()}
		if req.Role != nil {
			role := strings.TrimSpace(*req.Role)
			if !acl.ValidInviteRole(role) || !acl.CanGrantRole(acc.Role, role) {
				return errs.CanvasInvitationRoleForbidden
			}
			updates["role"] = role
			updated.Role = role
		}
		if req.ExpiresInSeconds != nil {
			ttl := *req.ExpiresInSeconds
			if ttl < inviteLinkMinTTLSeconds || ttl > inviteLinkMaxTTLSeconds {
				return errs.InvalidParam.WithMessage("有效期需在 1 小时到 30 天之间")
			}
			exp := time.Now().Add(time.Duration(ttl) * time.Second)
			updates["expires_at"] = exp
			updated.ExpiresAt = &exp
		}
		if req.MaxUses != nil {
			if *req.MaxUses < 0 || *req.MaxUses > inviteLinkMaxUsesLimit {
				return errs.InvalidParam.WithMessage("使用次数上限不合法")
			}
			if *req.MaxUses == 0 {
				updates["max_uses"] = nil
				updated.MaxUses = nil
			} else {
				v := *req.MaxUses
				updates["max_uses"] = v
				updated.MaxUses = &v
			}
		}
		if err := tx.Model(&model.ProjectInvitation{}).
			Where("id = ? AND project_id = ?", invID, pid).Updates(updates).Error; err != nil {
			return err
		}
		if _, err := events.CreateActivity(tx, pid, acc.Member.UserID, "invitation.updated", invID, map[string]any{
			"invitationId": invID, "role": updated.Role,
		}); err != nil {
			return err
		}
		_, err := events.Enqueue(tx, pid, "", events.EventInvitationChanged, map[string]any{
			"projectId": pid, "action": "link_updated", "invitationId": invID,
		})
		return err
	})
	if err != nil {
		failErr(c, err)
		return
	}
	inviterName, _ := userSummary(updated.InviterID)
	response.OK(c, gin.H{"invitation": invitationToView(&updated, inviterName)})
}

// revokeInvitation POST /api/canvas/projects/:pid/team/invitations/:id/revoke
func revokeInvitation(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapManageTeam)
	if !ok {
		return
	}
	pid := acc.Project.ID
	invID := strings.TrimSpace(c.Param("id"))
	var updated model.ProjectInvitation
	err := db.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND project_id = ?", invID, pid).First(&updated).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errs.CanvasInvitationInvalid
			}
			return err
		}
		if updated.RevokedAt == nil {
			now := time.Now()
			if err := tx.Model(&model.ProjectInvitation{}).
				Where("id = ? AND project_id = ?", invID, pid).
				Updates(map[string]any{"revoked_at": now, "updated_at": now}).Error; err != nil {
				return err
			}
			updated.RevokedAt = &now
			if _, err := events.CreateActivity(tx, pid, acc.Member.UserID, "invitation.link_revoked", invID, map[string]any{
				"invitationId": invID,
			}); err != nil {
				return err
			}
		}
		_, err := events.Enqueue(tx, pid, "", events.EventInvitationChanged, map[string]any{
			"projectId": pid, "action": "link_revoked", "invitationId": invID,
		})
		return err
	})
	if err != nil {
		failErr(c, err)
		return
	}
	inviterName, _ := userSummary(updated.InviterID)
	response.OK(c, gin.H{"invitation": invitationToView(&updated, inviterName)})
}

// regenerateInvitation POST /api/canvas/projects/:pid/team/invitations/:id/regenerate
//
// 重新生成：撤销旧链接并创建同参数新链接（仅本次返回新 token）。
func regenerateInvitation(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapManageTeam)
	if !ok {
		return
	}
	pid := acc.Project.ID
	invID := strings.TrimSpace(c.Param("id"))
	now := time.Now()
	var old model.ProjectInvitation
	token, hash, prefix, err := generateInviteToken()
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	var next model.ProjectInvitation
	err = db.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND project_id = ?", invID, pid).First(&old).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errs.CanvasInvitationInvalid
			}
			return err
		}
		if old.Kind != model.InvitationKindLink {
			return errs.CanvasInvitationInvalid
		}
		if !acl.CanGrantRole(acc.Role, old.Role) {
			return errs.CanvasInvitationRoleForbidden
		}
		if old.RevokedAt == nil {
			if err := tx.Model(&model.ProjectInvitation{}).
				Where("id = ? AND project_id = ?", invID, pid).
				Updates(map[string]any{"revoked_at": now, "updated_at": now}).Error; err != nil {
				return err
			}
		}
		ttl := time.Duration(inviteLinkDefaultTTLSeconds) * time.Second
		if old.ExpiresAt != nil && old.ExpiresAt.After(old.CreatedAt) {
			ttl = old.ExpiresAt.Sub(old.CreatedAt)
		}
		if ttl < time.Duration(inviteLinkMinTTLSeconds)*time.Second {
			ttl = time.Duration(inviteLinkDefaultTTLSeconds) * time.Second
		}
		if ttl > time.Duration(inviteLinkMaxTTLSeconds)*time.Second {
			ttl = time.Duration(inviteLinkMaxTTLSeconds) * time.Second
		}
		exp := now.Add(ttl)
		next = model.ProjectInvitation{
			ID: ulid.New(), ProjectID: pid, InviterID: acc.Member.UserID,
			Kind: model.InvitationKindLink, Role: old.Role,
			TokenHash: hash, TokenPrefix: prefix,
			ExpiresAt: &exp, MaxUses: old.MaxUses,
			CreatedAt: now, UpdatedAt: now,
		}
		if err := tx.Create(&next).Error; err != nil {
			return err
		}
		if _, err := events.CreateActivity(tx, pid, acc.Member.UserID, "invitation.link_regenerated", next.ID, map[string]any{
			"oldInvitationId": invID, "invitationId": next.ID, "role": next.Role,
		}); err != nil {
			return err
		}
		_, err := events.Enqueue(tx, pid, "", events.EventInvitationChanged, map[string]any{
			"projectId": pid, "action": "link_regenerated", "invitationId": next.ID, "oldInvitationId": invID,
		})
		return err
	})
	if err != nil {
		failErr(c, err)
		return
	}
	actorName, _ := userSummary(next.InviterID)
	response.OK(c, protocol.CreateLinkInvitationResponse{
		Invitation: invitationToView(&next, actorName),
		Token:      token,
		URL:        inviteURL(c, token),
	})
}

// previewInvitation POST /api/canvas/invitations/:token/preview
func previewInvitation(c *gin.Context) {
	uid := c.GetUint64("user_id")
	token := c.Param("token")
	inv, err := loadInvitationByToken(db.DB, token, false)
	if err != nil {
		failErr(c, err)
		return
	}
	// 已是成员：链接次数用尽/撤销后再次打开也应看到「已加入」，不能报链接失效。
	var existing model.ProjectMember
	isMember := db.DB.Where("project_id = ? AND user_id = ?", inv.ProjectID, uid).First(&existing).Error == nil
	if !isMember {
		if err := validateLinkInvitation(inv, time.Now()); err != nil {
			failErr(c, err)
			return
		}
	}
	var project model.CanvasProject
	if err := db.DB.Select("id", "name", "status").Where("id = ?", inv.ProjectID).First(&project).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			failErr(c, errs.CanvasInvitationInvalid)
			return
		}
		failErr(c, err)
		return
	}
	if project.Status == model.CanvasProjectStatusDisabled {
		failErr(c, errs.CanvasProjectDisabled)
		return
	}
	ownerID, err := acl.OwnerUserID(db.DB, project.ID)
	if err != nil {
		failErr(c, err)
		return
	}
	owner, err := loadUserPublicCard(db.DB, ownerID)
	if err != nil {
		failErr(c, err)
		return
	}
	out := protocol.InvitationPreview{
		ProjectID:   project.ID,
		ProjectName: project.Name,
		Owner:       owner,
		Role:        inv.Role,
		ExpiresAt:   timePtrString(inv.ExpiresAt),
	}
	if isMember {
		out.AlreadyMember = true
		out.MemberRole = existing.Role
	}
	response.OK(c, out)
}

// acceptInvitation POST /api/canvas/invitations/:token/accept
func acceptInvitation(c *gin.Context) {
	uid := c.GetUint64("user_id")
	token := c.Param("token")
	var current model.User
	if err := db.DB.Select("id", "username", "status").Where("id = ?", uid).First(&current).Error; err != nil {
		failErr(c, err)
		return
	}
	if current.Status != 1 {
		response.FailDef(c, errs.Forbidden.WithMessage("账号已停用，无法接受邀请"))
		return
	}
	now := time.Now()
	var projectID, role string
	var already bool
	err := db.DB.Transaction(func(tx *gorm.DB) error {
		inv, err := loadInvitationByToken(tx, token, true)
		if err != nil {
			return err
		}
		// 已是成员：幂等返回，不重复占用链接次数（链接次数用尽/撤销后重复接受也必须成功）。
		var existing model.ProjectMember
		memberErr := tx.Where("project_id = ? AND user_id = ?", inv.ProjectID, uid).First(&existing).Error
		if memberErr != nil && !errors.Is(memberErr, gorm.ErrRecordNotFound) {
			return memberErr
		}
		if memberErr != nil {
			if err := validateLinkInvitation(inv, now); err != nil {
				return err
			}
		}
		var project model.CanvasProject
		if err := tx.Select("id", "name", "status").Where("id = ?", inv.ProjectID).First(&project).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errs.CanvasInvitationInvalid
			}
			return err
		}
		if project.Status == model.CanvasProjectStatusDisabled {
			return errs.CanvasProjectDisabled
		}
		projectID = project.ID
		if memberErr == nil {
			role = existing.Role
			already = true
			return nil
		}
		inviterID := inv.InviterID
		member := model.ProjectMember{
			ProjectID: project.ID, UserID: uid, Role: inv.Role,
			InvitedBy: &inviterID, JoinedAt: now, UpdatedAt: now,
		}
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&member)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			if err := tx.Where("project_id = ? AND user_id = ?", project.ID, uid).First(&existing).Error; err != nil {
				return err
			}
			role = existing.Role
			already = true
			return nil
		}
		// 团队项目默认开启成员生成（仅首次成为团队且从未配置过策略时生效）。
		if err := maybeEnableTeamMemberGenerationTx(tx, project.ID); err != nil {
			return err
		}
		// 条件自增：同一链接并发接受不会超发。
		res = tx.Model(&model.ProjectInvitation{}).
			Where("id = ? AND (max_uses IS NULL OR used_count < max_uses)", inv.ID).
			Updates(map[string]any{"used_count": gorm.Expr("used_count + 1"), "last_used_at": now, "updated_at": now})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errs.CanvasInvitationExhausted
		}
		role = inv.Role
		if _, err := events.CreateActivity(tx, project.ID, uid, "member.joined", strconv.FormatUint(uid, 10), map[string]any{
			"userId": uid, "role": inv.Role, "invitationId": inv.ID,
		}); err != nil {
			return err
		}
		// 通知邀请者与所有者（去重）。
		notified := map[uint64]struct{}{}
		recipients := []uint64{inviterID}
		if ownerID, err := acl.OwnerUserID(tx, project.ID); err == nil {
			recipients = append(recipients, ownerID)
		}
		for _, rid := range recipients {
			if rid == 0 || rid == uid {
				continue
			}
			if _, dup := notified[rid]; dup {
				continue
			}
			notified[rid] = struct{}{}
			if _, err := events.CreateNotification(tx, project.ID, rid, "project_member_joined", map[string]any{
				"projectId": project.ID, "projectName": project.Name,
				"userId": uid, "username": current.Username, "role": inv.Role,
			}); err != nil {
				return err
			}
		}
		if _, err := appendSystemMessageTx(tx, project.ID, current.Username+" 通过邀请链接加入了项目"); err != nil {
			return err
		}
		if _, err := events.Enqueue(tx, project.ID, "", events.EventMemberChanged, map[string]any{
			"projectId": project.ID, "userId": uid, "role": inv.Role, "action": "joined",
		}); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, protocol.AcceptInvitationResponse{
		ProjectID:     projectID,
		Role:          role,
		AlreadyMember: already,
	})
}
