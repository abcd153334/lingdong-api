// Package policy 统一解析与校验项目级成员生成策略（Owner 在团队页签配置）。
//
// 策略是「成员能否生成 + 额度上限 + 付费主体」的唯一数据结构：团队 API 写入、
// 任务创建校验、聊天/助手授权、前端展示都必须读同一份定义，禁止在多处各写一套字段解析。
package policy

import (
	"encoding/json"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
)

const (
	PayerModeOwner  = "owner"
	PayerModeMember = "member"
)

// MemberGenerationPolicy 是成员生成策略。
type MemberGenerationPolicy struct {
	AllowedRoles            []string `json:"allowedRoles,omitempty"`
	DailyAmountMicro        int64    `json:"dailyAmountMicro,omitempty"`
	MonthlyAmountMicro      int64    `json:"monthlyAmountMicro,omitempty"`
	DailyCount              int      `json:"dailyCount,omitempty"`
	MonthlyCount            int      `json:"monthlyCount,omitempty"`
	ProjectTotalAmountMicro int64    `json:"projectTotalAmountMicro,omitempty"`
	// PayerMode：member=操作成员自付（默认）；owner=项目所有者付费。
	PayerMode string `json:"payerMode,omitempty"`
}

// Normalize 输出显式默认值：空 allowedRoles 归一为 admin+editor，空 payerMode 归一为 member（成员自付）。
func (p MemberGenerationPolicy) Normalize() MemberGenerationPolicy {
	if len(p.AllowedRoles) == 0 {
		p.AllowedRoles = []string{model.ProjectRoleAdmin, model.ProjectRoleEditor}
	}
	if p.PayerMode == "" {
		p.PayerMode = PayerModeMember
	}
	return p
}

// Parse 解析并校验成员生成策略；空输入返回归一化后的默认策略（不限额度、成员自付）。
func Parse(raw []byte) (MemberGenerationPolicy, error) {
	var p MemberGenerationPolicy
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return p, errs.InvalidParam.WithMessage("成员生成策略格式不正确")
		}
	}
	if err := p.Validate(); err != nil {
		return p, err
	}
	return p.Normalize(), nil
}

// Validate 校验字段边界与允许角色集合。
func (p MemberGenerationPolicy) Validate() error {
	if p.DailyAmountMicro < 0 || p.MonthlyAmountMicro < 0 || p.ProjectTotalAmountMicro < 0 ||
		p.DailyCount < 0 || p.MonthlyCount < 0 {
		return errs.InvalidParam.WithMessage("成员生成额度不能为负数")
	}
	for _, role := range p.AllowedRoles {
		if role != model.ProjectRoleAdmin && role != model.ProjectRoleEditor {
			return errs.InvalidParam.WithMessage("成员生成仅可授权给管理员或编辑者")
		}
	}
	if p.PayerMode != "" && p.PayerMode != PayerModeOwner && p.PayerMode != PayerModeMember {
		return errs.InvalidParam.WithMessage("成员生成付费方式仅支持 owner 或 member")
	}
	return nil
}

// RoleAllowed 判断某非 owner 角色是否被策略允许生成。
// 空列表按默认（admin/editor 均允许）处理；owner 由调用方单独放行。
func (p MemberGenerationPolicy) RoleAllowed(role string) bool {
	if role == model.ProjectRoleOwner {
		return true
	}
	if role != model.ProjectRoleAdmin && role != model.ProjectRoleEditor {
		return false
	}
	if len(p.AllowedRoles) == 0 {
		return true
	}
	for _, r := range p.AllowedRoles {
		if r == role {
			return true
		}
	}
	return false
}

// Decision 是统一生成授权结果。
type Decision struct {
	Policy      MemberGenerationPolicy
	PayerUserID uint64
}

// Authorize 是画布生成授权的唯一入口：
//   - owner 恒允许，付费人恒为 owner；
//   - 非 owner 需开关开启 + 角色在 allowedRoles 内；
//   - payerMode=owner 由项目 owner 付费；payerMode=member 由操作成员自付。
//
// 配额/余额校验由调用方在定价/冻结前完成；这里只做角色/开关/付费主体判定。
func Authorize(role string, enabled bool, raw MemberGenerationPolicy, actorID, ownerID uint64) (Decision, error) {
	pol := raw.Normalize()
	if role == model.ProjectRoleOwner {
		payer := ownerID
		if payer == 0 {
			payer = actorID
		}
		return Decision{Policy: pol, PayerUserID: payer}, nil
	}
	if !enabled {
		return Decision{Policy: pol}, errs.CanvasMemberGenerationDisabled
	}
	if !pol.RoleAllowed(role) {
		return Decision{Policy: pol}, errs.Forbidden.WithMessage("当前角色未被允许发起生成")
	}
	payer := ownerID
	if pol.PayerMode == PayerModeMember {
		payer = actorID
	}
	if payer == 0 {
		payer = ownerID
	}
	return Decision{Policy: pol, PayerUserID: payer}, nil
}
