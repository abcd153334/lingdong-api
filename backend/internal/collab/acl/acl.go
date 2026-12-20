// Package acl 是画布项目成员权限的唯一裁决入口。
//
// 硬规则（总方案 §3.2 / §5.2）：
//   - 角色唯一真相是 project_members；
//   - 所有项目资源（HTTP、WS 通道、Worker 任务、Blob、导出）都必须经过本包；
//   - 非成员与项目不存在统一返回 CanvasProjectNotFound，避免 IDOR 探测；
//   - 前端角色判断只用于 UX，不作为安全边界。
package acl

import (
	"errors"
	"strings"

	"gorm.io/gorm"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
)

// 能力集合（显式能力而非简单排序，避免角色扩展时出现隐含越权）。
const (
	CapRead       = "read"
	CapEdit       = "edit"
	CapGenerate   = "generate"
	CapChatSend   = "chat_send"
	CapManageTeam = "manage_team"
	CapSettings   = "settings"
	CapOwnerOnly  = "owner_only"
)

func ValidRole(role string) bool {
	switch role {
	case model.ProjectRoleOwner, model.ProjectRoleAdmin, model.ProjectRoleEditor, model.ProjectRoleViewer:
		return true
	default:
		return false
	}
}

// ValidInviteRole 只能授予 admin/editor/viewer，绝不允许直接授予 owner。
func ValidInviteRole(role string) bool {
	switch role {
	case model.ProjectRoleAdmin, model.ProjectRoleEditor, model.ProjectRoleViewer:
		return true
	default:
		return false
	}
}

func IsOwner(role string) bool { return role == model.ProjectRoleOwner }

// CanRead：所有有效成员都可读项目文档/投影/聊天历史。
func CanRead(role string) bool { return ValidRole(role) }

// CanEdit：owner/admin/editor 可编辑文档、上传素材。
func CanEdit(role string) bool {
	return role == model.ProjectRoleOwner || role == model.ProjectRoleAdmin || role == model.ProjectRoleEditor
}

// CanManageMembers：仅 owner/admin 可邀请与管理成员。
func CanManageMembers(role string) bool {
	return role == model.ProjectRoleOwner || role == model.ProjectRoleAdmin
}

// CanManageSettings：owner/admin 可改项目设置。
func CanManageSettings(role string) bool {
	return role == model.ProjectRoleOwner || role == model.ProjectRoleAdmin
}

// CanSendChat：viewer 默认只读；owner/admin/editor 可发送。
func CanSendChat(role string) bool {
	return role == model.ProjectRoleOwner || role == model.ProjectRoleAdmin || role == model.ProjectRoleEditor
}

// CanGenerate：owner 恒可；其余角色仅在 owner 开启成员生成后按角色允许；
// viewer 永不生成。具体限额在任务创建事务内校验。
func CanGenerate(role string, memberGenerationEnabled bool) bool {
	if role == model.ProjectRoleOwner {
		return true
	}
	if !memberGenerationEnabled {
		return false
	}
	return role == model.ProjectRoleAdmin || role == model.ProjectRoleEditor
}

// CanManageMember 判断 actor 是否可以调整/移除 target 角色。
//   - owner 可管理除自己（owner）外的任何成员；
//   - admin 只能管理 editor/viewer，不能管理 admin/owner；
//   - editor/viewer 不可管理成员。
func CanManageMember(actorRole, targetRole string) bool {
	if targetRole == model.ProjectRoleOwner {
		return false
	}
	if actorRole == model.ProjectRoleOwner {
		return true
	}
	if actorRole == model.ProjectRoleAdmin {
		return targetRole == model.ProjectRoleEditor || targetRole == model.ProjectRoleViewer
	}
	return false
}

// CanGrantRole 判断 actor 是否可以授予/变更为 targetRole。
func CanGrantRole(actorRole, targetRole string) bool {
	if !ValidInviteRole(targetRole) {
		return false
	}
	if actorRole == model.ProjectRoleOwner {
		return true
	}
	if actorRole == model.ProjectRoleAdmin {
		// admin 可授予同级或更低角色，但不得触碰 owner。
		return targetRole == model.ProjectRoleAdmin || targetRole == model.ProjectRoleEditor || targetRole == model.ProjectRoleViewer
	}
	return false
}

// Access 是解析后的项目访问上下文。
type Access struct {
	Project *model.CanvasProject
	Member  *model.ProjectMember
	Role    string
}

func (a *Access) IsOwner() bool { return a != nil && a.Role == model.ProjectRoleOwner }

// Can 判断当前访问上下文是否具备某能力。
func (a *Access) Can(capability string, memberGenerationEnabled bool) bool {
	if a == nil {
		return false
	}
	switch capability {
	case CapRead:
		return CanRead(a.Role)
	case CapEdit:
		return CanEdit(a.Role)
	case CapGenerate:
		return CanGenerate(a.Role, memberGenerationEnabled)
	case CapChatSend:
		return CanSendChat(a.Role)
	case CapManageTeam:
		return CanManageMembers(a.Role)
	case CapSettings:
		return CanManageSettings(a.Role)
	case CapOwnerOnly:
		return IsOwner(a.Role)
	default:
		return false
	}
}

// Resolve 解析用户对项目的成员身份。
//
// 项目不存在/用户非成员统一返回 errs.CanvasProjectNotFound；
// 项目被停用时，成员访问返回 errs.CanvasProjectDisabled。
func Resolve(db *gorm.DB, userID uint64, projectID string) (*Access, error) {
	pid := strings.TrimSpace(projectID)
	if db == nil || userID == 0 || pid == "" || len(pid) > 26 {
		return nil, errs.CanvasProjectNotFound
	}
	var project model.CanvasProject
	if err := db.Select("id", "app_id", "name", "status", "member_generation_enabled", "member_generation_policy").
		Where("id = ?", pid).First(&project).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errs.CanvasProjectNotFound
		}
		return nil, err
	}
	var member model.ProjectMember
	if err := db.Where("project_id = ? AND user_id = ?", pid, userID).First(&member).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errs.CanvasProjectNotFound
		}
		return nil, err
	}
	if !ValidRole(member.Role) {
		return nil, errs.CanvasProjectNotFound
	}
	if project.Status == model.CanvasProjectStatusDisabled {
		return nil, errs.CanvasProjectDisabled
	}
	return &Access{Project: &project, Member: &member, Role: member.Role}, nil
}

// RequireRole 解析并校验成员角色（任一允许角色即通过）。
func RequireRole(db *gorm.DB, userID uint64, projectID string, allowed ...string) (*Access, error) {
	acc, err := Resolve(db, userID, projectID)
	if err != nil {
		return nil, err
	}
	if len(allowed) == 0 {
		return acc, nil
	}
	for _, role := range allowed {
		if acc.Role == role {
			return acc, nil
		}
	}
	return nil, errs.Forbidden
}

// RequireCapability 解析并校验具体能力。
func RequireCapability(db *gorm.DB, userID uint64, projectID, capability string) (*Access, error) {
	acc, err := Resolve(db, userID, projectID)
	if err != nil {
		return nil, err
	}
	if !acc.Can(capability, acc.Project != nil && acc.Project.MemberGenerationEnabled) {
		return nil, errs.Forbidden
	}
	return acc, nil
}

// OwnerUserID 返回项目 owner 的用户 ID。用于计费（payer_user_id）与模型权益解析。
func OwnerUserID(db *gorm.DB, projectID string) (uint64, error) {
	var member model.ProjectMember
	if err := db.Select("user_id").Where("project_id = ? AND role = ?", projectID, model.ProjectRoleOwner).First(&member).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, errs.CanvasProjectNotFound
		}
		return 0, err
	}
	return member.UserID, nil
}
