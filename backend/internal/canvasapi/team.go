package canvasapi

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/collab/acl"
	"lingdong-api/internal/collab/events"
	"lingdong-api/internal/collab/policy"
	"lingdong-api/internal/collab/protocol"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
)

// teamOverviewResponse 是团队页签概览。
type teamOverviewResponse struct {
	ProjectID               string                        `json:"projectId"`
	ProjectName             string                        `json:"projectName"`
	Owner                   protocol.PublicUserCard       `json:"owner"`
	Members                 []protocol.ProjectMemberView  `json:"members"`
	CurrentUserRole         string                        `json:"currentUserRole"`
	MemberGenerationEnabled bool                          `json:"memberGenerationEnabled"`
	MemberGenerationPolicy  policy.MemberGenerationPolicy `json:"memberGenerationPolicy"`
}

// MemberGenerationPolicy 是成员生成策略（唯一结构在 collab/policy）。
type MemberGenerationPolicy = policy.MemberGenerationPolicy

// ParseMemberGenerationPolicy 解析并校验成员生成策略（供团队 API 与测试复用）。
func ParseMemberGenerationPolicy(raw []byte) (MemberGenerationPolicy, error) {
	return policy.Parse(raw)
}

func buildTeamOverview(acc *acl.Access) (*teamOverviewResponse, error) {
	members, err := loadMemberViews(db.DB, acc.Project.ID)
	if err != nil {
		return nil, err
	}
	ownerID, _ := acl.OwnerUserID(db.DB, acc.Project.ID)
	owner, err := loadUserPublicCard(db.DB, ownerID)
	if err != nil {
		return nil, err
	}
	pol := normalizedMemberPolicy(acc.Project.MemberGenerationPolicy)
	return &teamOverviewResponse{
		ProjectID:               acc.Project.ID,
		ProjectName:             acc.Project.Name,
		Owner:                   owner,
		Members:                 members,
		CurrentUserRole:         acc.Role,
		MemberGenerationEnabled: acc.Project.MemberGenerationEnabled,
		MemberGenerationPolicy:  pol,
	}, nil
}

// getTeamOverview GET /api/canvas/projects/:pid/team
func getTeamOverview(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapRead)
	if !ok {
		return
	}
	out, err := buildTeamOverview(acc)
	if err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, out)
}

// listTeamMembers GET /api/canvas/projects/:pid/team/members
func listTeamMembers(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapRead)
	if !ok {
		return
	}
	members, err := loadMemberViews(db.DB, acc.Project.ID)
	if err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, gin.H{"members": members})
}

type updateMemberRoleReq struct {
	Role string `json:"role"`
}

// updateTeamMember PATCH /api/canvas/projects/:pid/team/members/:uid
func updateTeamMember(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapManageTeam)
	if !ok {
		return
	}
	targetUID, ok := parseUintParam(c.Param("uid"))
	if !ok {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	var req updateMemberRoleReq
	if !jsonBody(c, &req) {
		return
	}
	newRole := strings.TrimSpace(req.Role)
	if !acl.ValidInviteRole(newRole) {
		response.FailDef(c, errs.InvalidParam.WithMessage("无效的成员角色"))
		return
	}
	if targetUID == acc.Member.UserID {
		response.FailDef(c, errs.InvalidParam.WithMessage("不能修改自己的角色，请使用转让所有权或退出项目"))
		return
	}
	pid := acc.Project.ID
	var updated protocol.ProjectMemberView
	err := db.DB.Transaction(func(tx *gorm.DB) error {
		var target model.ProjectMember
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("project_id = ? AND user_id = ?", pid, targetUID).First(&target).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errs.CanvasMemberNotFound
			}
			return err
		}
		if target.Role == model.ProjectRoleOwner {
			return errs.CanvasOwnerProtected
		}
		if !acl.CanManageMember(acc.Role, target.Role) || !acl.CanGrantRole(acc.Role, newRole) {
			return errs.Forbidden
		}
		if target.Role != newRole {
			now := time.Now()
			if err := tx.Model(&model.ProjectMember{}).
				Where("project_id = ? AND user_id = ?", pid, targetUID).
				Updates(map[string]any{"role": newRole, "updated_at": now}).Error; err != nil {
				return err
			}
			if _, err := events.CreateActivity(tx, pid, acc.Member.UserID, "member.role_changed", strconv.FormatUint(targetUID, 10), map[string]any{
				"userId": targetUID, "fromRole": target.Role, "toRole": newRole,
			}); err != nil {
				return err
			}
			actorName, _ := userSummaryTx(tx, acc.Member.UserID)
			if _, err := events.CreateNotification(tx, pid, targetUID, "project_role_changed", map[string]any{
				"projectId": pid, "projectName": acc.Project.Name, "role": newRole,
				"fromRole": target.Role, "actorId": acc.Member.UserID, "actorName": actorName,
			}); err != nil {
				return err
			}
			if _, err := events.Enqueue(tx, pid, "", events.EventMemberChanged, map[string]any{
				"projectId": pid, "userId": targetUID, "role": newRole, "action": "role_changed",
			}); err != nil {
				return err
			}
			targetName, _ := userSummaryTx(tx, targetUID)
			if _, err := appendSystemMessageTx(tx, pid, actorName+" 将 "+targetName+" 的角色调整为"+projectRoleLabel(newRole)); err != nil {
				return err
			}
		}
		v, err := loadMemberView(tx, pid, targetUID)
		if err != nil {
			return err
		}
		updated = *v
		return nil
	})
	if err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, gin.H{"member": updated})
}

// removeTeamMember DELETE /api/canvas/projects/:pid/team/members/:uid
func removeTeamMember(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapManageTeam)
	if !ok {
		return
	}
	targetUID, ok := parseUintParam(c.Param("uid"))
	if !ok {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if targetUID == acc.Member.UserID {
		response.FailDef(c, errs.InvalidParam.WithMessage("不能移除自己，请使用退出项目"))
		return
	}
	pid := acc.Project.ID
	removed := false
	err := db.DB.Transaction(func(tx *gorm.DB) error {
		var target model.ProjectMember
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("project_id = ? AND user_id = ?", pid, targetUID).First(&target).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return err
		}
		if target.Role == model.ProjectRoleOwner {
			return errs.CanvasOwnerProtected
		}
		if !acl.CanManageMember(acc.Role, target.Role) {
			return errs.Forbidden
		}
		if err := tx.Where("project_id = ? AND user_id = ?", pid, targetUID).
			Delete(&model.ProjectMember{}).Error; err != nil {
			return err
		}
		removed = true
		if _, err := events.CreateActivity(tx, pid, acc.Member.UserID, "member.removed", strconv.FormatUint(targetUID, 10), map[string]any{
			"userId": targetUID, "role": target.Role,
		}); err != nil {
			return err
		}
		actorName, _ := userSummaryTx(tx, acc.Member.UserID)
		if _, err := events.CreateNotification(tx, pid, targetUID, "project_removed", map[string]any{
			"projectId": pid, "projectName": acc.Project.Name,
			"actorId": acc.Member.UserID, "actorName": actorName,
		}); err != nil {
			return err
		}
		if _, err := events.Enqueue(tx, pid, "", events.EventMemberChanged, map[string]any{
			"projectId": pid, "userId": targetUID, "action": "removed",
		}); err != nil {
			return err
		}
		targetName, _ := userSummaryTx(tx, targetUID)
		if _, err := appendSystemMessageTx(tx, pid, actorName+" 将 "+targetName+" 移出了项目"); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, gin.H{"ok": true, "removed": removed})
}

// leaveTeam POST /api/canvas/projects/:pid/team/leave
func leaveTeam(c *gin.Context) {
	pid := strings.TrimSpace(c.Param("pid"))
	acc, err := acl.Resolve(db.DB, c.GetUint64("user_id"), pid)
	if err != nil {
		failErr(c, err)
		return
	}
	if acc.IsOwner() {
		response.FailDef(c, errs.CanvasOwnerProtected.WithMessage("所有者需先转让所有权或删除项目"))
		return
	}
	err = db.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("project_id = ? AND user_id = ?", pid, acc.Member.UserID).
			Delete(&model.ProjectMember{}).Error; err != nil {
			return err
		}
		if _, err := events.CreateActivity(tx, pid, acc.Member.UserID, "member.left", strconv.FormatUint(acc.Member.UserID, 10), map[string]any{
			"userId": acc.Member.UserID, "role": acc.Role,
		}); err != nil {
			return err
		}
		username, _ := userSummaryTx(tx, acc.Member.UserID)
		if ownerID, err := acl.OwnerUserID(tx, pid); err == nil && ownerID != acc.Member.UserID {
			if _, err := events.CreateNotification(tx, pid, ownerID, "project_member_left", map[string]any{
				"projectId": pid, "projectName": acc.Project.Name,
				"userId": acc.Member.UserID, "username": username, "role": acc.Role,
			}); err != nil {
				return err
			}
		}
		if _, err := events.Enqueue(tx, pid, "", events.EventMemberChanged, map[string]any{
			"projectId": pid, "userId": acc.Member.UserID, "action": "left",
		}); err != nil {
			return err
		}
		if _, err := appendSystemMessageTx(tx, pid, username+" 退出了项目"); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, gin.H{"ok": true})
}

// transferProjectOwner POST /api/canvas/projects/:pid/team/transfer-owner
func transferProjectOwner(c *gin.Context) {
	acc, ok := projectRole(c, c.Param("pid"), model.ProjectRoleOwner)
	if !ok {
		return
	}
	var req protocol.TransferOwnershipRequest
	if !jsonBody(c, &req) {
		return
	}
	if req.UserID == 0 || req.UserID == acc.Member.UserID {
		response.FailDef(c, errs.InvalidParam.WithMessage("请选择其他成员作为新所有者"))
		return
	}
	newOwnerRole := strings.TrimSpace(req.NewOwnerRole)
	if newOwnerRole == "" {
		newOwnerRole = model.ProjectRoleAdmin
	}
	if newOwnerRole != model.ProjectRoleAdmin && newOwnerRole != model.ProjectRoleEditor {
		response.FailDef(c, errs.InvalidParam.WithMessage("原所有者保留角色只能是管理员或编辑者"))
		return
	}
	pid := acc.Project.ID
	err := db.DB.Transaction(func(tx *gorm.DB) error {
		var members []model.ProjectMember
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("project_id = ?", pid).Find(&members).Error; err != nil {
			return err
		}
		var actor, target *model.ProjectMember
		for i := range members {
			m := &members[i]
			if m.UserID == acc.Member.UserID && m.Role == model.ProjectRoleOwner {
				actor = m
			}
			if m.UserID == req.UserID {
				target = m
			}
		}
		if actor == nil {
			return errs.Forbidden
		}
		if target == nil {
			return errs.CanvasMemberNotFound
		}
		now := time.Now()
		// 先降级原 owner，再提升新 owner：部分唯一索引 uq_project_members_owner
		// 要求任意时刻每个项目至多一条 role='owner'。
		if err := tx.Model(&model.ProjectMember{}).
			Where("project_id = ? AND user_id = ?", pid, actor.UserID).
			Updates(map[string]any{"role": newOwnerRole, "updated_at": now}).Error; err != nil {
			return err
		}
		if err := tx.Model(&model.ProjectMember{}).
			Where("project_id = ? AND user_id = ?", pid, target.UserID).
			Updates(map[string]any{"role": model.ProjectRoleOwner, "updated_at": now}).Error; err != nil {
			return err
		}
		if _, err := events.CreateActivity(tx, pid, actor.UserID, "owner.transferred", strconv.FormatUint(target.UserID, 10), map[string]any{
			"fromUserId": actor.UserID, "toUserId": target.UserID, "newOwnerRole": newOwnerRole,
		}); err != nil {
			return err
		}
		if _, err := events.CreateNotification(tx, pid, target.UserID, "project_ownership_transferred", map[string]any{
			"projectId": pid, "projectName": acc.Project.Name,
			"previousOwnerId": actor.UserID, "role": model.ProjectRoleOwner,
		}); err != nil {
			return err
		}
		if _, err := events.Enqueue(tx, pid, "", events.EventMemberChanged, map[string]any{
			"projectId": pid, "action": "owner_transferred",
			"fromUserId": actor.UserID, "toUserId": target.UserID, "newOwnerRole": newOwnerRole,
		}); err != nil {
			return err
		}
		actorName, _ := userSummaryTx(tx, actor.UserID)
		targetName, _ := userSummaryTx(tx, target.UserID)
		if _, err := appendSystemMessageTx(tx, pid, actorName+" 将项目所有权转让给 "+targetName); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		failErr(c, err)
		return
	}
	// 重新解析（角色已切换）：旧 owner 现在看到的是 newOwnerRole。
	refreshed, err := acl.Resolve(db.DB, acc.Member.UserID, pid)
	if err != nil {
		failErr(c, err)
		return
	}
	out, err := buildTeamOverview(refreshed)
	if err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, out)
}

type updateMemberGenerationReq struct {
	Enabled *bool           `json:"enabled"`
	Policy  json.RawMessage `json:"policy"`
}

// updateMemberGeneration PATCH /api/canvas/projects/:pid/team/member-generation
func updateMemberGeneration(c *gin.Context) {
	acc, ok := projectRole(c, c.Param("pid"), model.ProjectRoleOwner)
	if !ok {
		return
	}
	var req updateMemberGenerationReq
	if !jsonBody(c, &req) {
		return
	}
	enabled := acc.Project.MemberGenerationEnabled
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	pol := normalizedMemberPolicy(acc.Project.MemberGenerationPolicy)
	if len(req.Policy) > 0 {
		parsed, err := ParseMemberGenerationPolicy(req.Policy)
		if err != nil {
			failErr(c, err)
			return
		}
		pol = parsed
	}
	policyRaw, err := json.Marshal(pol)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	pid := acc.Project.ID
	err = db.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.CanvasProject{}).Where("id = ?", pid).Updates(map[string]any{
			"member_generation_enabled": enabled,
			"member_generation_policy":  model.JSON(policyRaw),
			"updated_at":                time.Now(),
		}).Error; err != nil {
			return err
		}
		if _, err := events.CreateActivity(tx, pid, acc.Member.UserID, "member_generation.updated", "", map[string]any{
			"enabled": enabled, "policy": json.RawMessage(policyRaw),
		}); err != nil {
			return err
		}
		_, err := events.Enqueue(tx, pid, "", events.EventInvitationChanged, map[string]any{
			"projectId": pid, "memberGenerationEnabled": enabled,
			"policy": pol, "payerMode": pol.PayerMode,
		})
		return err
	})
	if err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, gin.H{"enabled": enabled, "policy": pol, "payerMode": pol.PayerMode})
}

// listTeamActivity GET /api/canvas/projects/:pid/team/activity
func listTeamActivity(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapRead)
	if !ok {
		return
	}
	limit := 50
	if raw := strings.TrimSpace(c.Query("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 100 {
			limit = n
		}
	}
	before := strings.TrimSpace(c.Query("before"))
	q := db.DB.Table("project_activity AS a").
		Select("a.id, a.project_id, a.actor_id, a.action, a.target, a.metadata, a.created_at, COALESCE(u.username, '') AS actor_name").
		Joins("LEFT JOIN users u ON u.id = a.actor_id").
		Where("a.project_id = ?", acc.Project.ID)
	if before != "" {
		q = q.Where("a.id < ?", before)
	}
	type row struct {
		ID        string
		ProjectID string
		ActorID   uint64
		Action    string
		Target    string
		Metadata  model.JSON
		CreatedAt time.Time
		ActorName string
	}
	var rows []row
	if err := q.Order("a.id DESC").Limit(limit).Scan(&rows).Error; err != nil {
		failErr(c, err)
		return
	}
	items := make([]protocol.ProjectActivityView, 0, len(rows))
	for _, r := range rows {
		v := protocol.ProjectActivityView{
			ID:        r.ID,
			ProjectID: r.ProjectID,
			ActorID:   r.ActorID,
			ActorName: r.ActorName,
			Action:    r.Action,
			Target:    r.Target,
			CreatedAt: r.CreatedAt.UTC().Format(time.RFC3339),
		}
		if len(r.Metadata) > 0 {
			var meta map[string]any
			if err := json.Unmarshal(r.Metadata, &meta); err == nil {
				v.Metadata = meta
			}
		}
		items = append(items, v)
	}
	response.OK(c, gin.H{"items": items})
}
