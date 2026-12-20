package canvasapi

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"lingdong-api/internal/collab/acl"
	"lingdong-api/internal/collab/policy"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
)

// 本文件收敛画布生成类入口的统一授权与配额前置校验。
// 权限真相是 project_members（acl）+ 项目成员生成策略（policy.Authorize）；
// 各 handler 不再自己拼角色/开关判断，也不再用 CapGenerate 做粗粒度拦截。

// normalizedMemberPolicy 解析并归一化项目成员生成策略；坏数据回退显式默认值。
func normalizedMemberPolicy(raw model.JSON) policy.MemberGenerationPolicy {
	pol, err := policy.Parse(raw)
	if err != nil {
		return policy.MemberGenerationPolicy{}.Normalize()
	}
	return pol
}

// authorizeProjectGeneration 统一生成授权（不扣配额）：返回归一化策略与实际付费主体。
// 调用方必须已通过 projectAccess(CapRead) 取得 acc。
func authorizeProjectGeneration(c *gin.Context, acc *acl.Access) (policy.Decision, bool) {
	pol := normalizedMemberPolicy(acc.Project.MemberGenerationPolicy)
	ownerID, err := acl.OwnerUserID(db.DB, acc.Project.ID)
	if err != nil {
		failErr(c, err)
		return policy.Decision{}, false
	}
	decision, err := policy.Authorize(acc.Role, acc.Project.MemberGenerationEnabled, pol, acc.Member.UserID, ownerID)
	if err != nil {
		failErr(c, err)
		return policy.Decision{}, false
	}
	return decision, true
}

// checkGenerationQuota 复用任务内核的成员/项目配额口径（含项目总额对所有角色生效）。
func checkGenerationQuota(c *gin.Context, acc *acl.Access, decision policy.Decision, count int, amount int64) bool {
	if err := taskService().CheckQuota(c.Request.Context(), acc.Project.ID, acc.Member.UserID, acc.Role, decision.Policy, count, amount); err != nil {
		failErr(c, err)
		return false
	}
	return true
}

// maybeEnableTeamMemberGenerationTx 在项目首次成为团队项目（新增成员）且从未配置过
// 成员生成策略时默认开启（D1）。owner 显式保存过策略后会写入归一化 JSON，不再命中。
func maybeEnableTeamMemberGenerationTx(tx *gorm.DB, projectID string) error {
	var project model.CanvasProject
	if err := tx.Select("id", "member_generation_enabled", "member_generation_policy").
		Where("id = ?", projectID).First(&project).Error; err != nil {
		return err
	}
	if project.MemberGenerationEnabled {
		return nil
	}
	raw := strings.TrimSpace(string(project.MemberGenerationPolicy))
	if raw != "" && raw != "{}" && raw != "null" {
		return nil
	}
	encoded, err := json.Marshal(policy.MemberGenerationPolicy{}.Normalize())
	if err != nil {
		return err
	}
	return tx.Model(&model.CanvasProject{}).Where("id = ?", projectID).Updates(map[string]any{
		"member_generation_enabled": true,
		"member_generation_policy":  model.JSON(encoded),
		"updated_at":                time.Now(),
	}).Error
}
