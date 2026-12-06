package app

import (
	"context"
	"strings"
	"time"

	"gorm.io/gorm"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/tiercfg"
	"lingdong-api/internal/service/grouptier"
	"lingdong-api/internal/service/pricing"
)

// 自定义本地模型使用策略。
//
// 唯一真相源是本文件的判定逻辑 + apps.local_models_mode / apps.local_models_min_group。
// 桌面端只消费「allowed 布尔值」，不再保留任何构建期环境变量开关。
const (
	// LocalModelsOff 完全不启用：任何用户都不可用。
	LocalModelsOff = "off"
	// LocalModelsAll 全部开放：登录用户均可使用。
	LocalModelsAll = "all"
	// LocalModelsGroup 按用户组开放：用户当前分组阈值 ≥ 门槛分组阈值时可用。
	LocalModelsGroup = "group"
)

// 判定原因（对外可见，用于终端解释“为什么不可用”）。
const (
	LocalModelsReasonDisabled        = "disabled"
	LocalModelsReasonAll             = "all"
	LocalModelsReasonGroupReached    = "group_reached"
	LocalModelsReasonGroupNotReached = "group_not_reached"
	LocalModelsReasonConfigInvalid   = "config_invalid"
)

// LocalModelsPolicy 是某个用户针对某个应用计算出的最终策略。
type LocalModelsPolicy struct {
	AppSlug      string `json:"app_slug"`
	Mode         string `json:"mode"`
	MinGroup     string `json:"min_group"`
	Allowed      bool   `json:"allowed"`
	CurrentGroup string `json:"current_group"`
	Reason       string `json:"reason"`
	// UpdatedAt 是应用行的最后更新时间；前端只用于展示配置新鲜度。
	UpdatedAt string `json:"updated_at,omitempty"`
	// Unlock 是营销解锁数据：仅 group 模式且未达标时下发。
	Unlock *LocalModelsUnlock `json:"unlock,omitempty"`
}

// LocalModelsUnlockLevel 是解锁进度条上的一个用户组档位。
type LocalModelsUnlockLevel struct {
	Group string `json:"group"`
	// Threshold 是累计充值门槛（微）。
	Threshold int64 `json:"threshold"`
	// Discount 是该分组的计费折扣（微比例，1e6 = 不打折）。
	Discount int64 `json:"discount"`
	Reached  bool  `json:"reached"`
	Current  bool  `json:"current"`
}

// LocalModelsUnlock 是终端遮罩展示的“还差多少解锁”数据。
type LocalModelsUnlock struct {
	RequiredGroup     string                   `json:"required_group"`
	RequiredThreshold int64                    `json:"required_threshold"`
	TotalPaid         int64                    `json:"total_paid"`
	Remaining         int64                    `json:"remaining"`
	Percent           int                      `json:"percent"`
	Levels            []LocalModelsUnlockLevel `json:"levels"`
}

// LocalModelsGroupOption 是运营页可选的最低用户组档位。
type LocalModelsGroupOption struct {
	Name      string `json:"name"`
	Threshold int64  `json:"threshold"`
}

// LocalModelsAdminView 是运营页读取的配置 + 可选分组。
type LocalModelsAdminView struct {
	Mode                string                   `json:"mode"`
	MinGroup            string                   `json:"min_group"`
	GroupUpgradeEnabled bool                     `json:"group_upgrade_enabled"`
	Groups              []LocalModelsGroupOption `json:"groups"`
}

// activeTierConfig 返回通过「分组注册表 + 阈值策略」双重校验的配置。
//
// 与 grouptier.effective 同口径：仅 Active 不够，引用的分组必须真实存在。
// 未开启或非法时 ok=false —— 调用方必须 fail-closed，不能退回“全部开放”。
func activeTierConfig() (tiercfg.Config, bool) {
	cfg := tiercfg.Normalize(tiercfg.Load())
	if !tiercfg.Active(cfg) {
		return cfg, false
	}
	names := make(map[string]struct{}, 8)
	for _, g := range pricing.GroupNames() {
		names[g] = struct{}{}
	}
	if err := tiercfg.Validate(cfg, names); err != nil {
		return cfg, false
	}
	return cfg, true
}

// thresholdOf 在活跃档位中查分组阈值。
//
// 不在活跃档位（auto=false 或分组根本不存在）返回 false：此时不能按
// “阈值 0”处理，否则任何自定义分组都会意外越权。
func thresholdOf(levels []tiercfg.Level, group string) (int64, bool) {
	for _, l := range levels {
		if l.Group == group {
			return l.Threshold, true
		}
	}
	return 0, false
}

// EvaluateLocalModels 计算策略。纯函数，便于单测覆盖 off/all/group 各分支。
func EvaluateLocalModels(a *model.App, currentGroup string) LocalModelsPolicy {
	p := LocalModelsPolicy{
		AppSlug:      a.Slug,
		Mode:         NormalizeLocalModelsMode(a.LocalModelsMode),
		MinGroup:     a.LocalModelsMinGroup,
		CurrentGroup: currentGroup,
	}
	if !a.UpdatedAt.IsZero() {
		p.UpdatedAt = a.UpdatedAt.UTC().Format(time.RFC3339)
	}

	switch p.Mode {
	case LocalModelsAll:
		p.Allowed = true
		p.Reason = LocalModelsReasonAll
	case LocalModelsGroup:
		cfg, ok := activeTierConfig()
		if !ok {
			p.Reason = LocalModelsReasonConfigInvalid
			return p
		}
		levels := tiercfg.Levels(cfg)
		minThreshold, ok := thresholdOf(levels, p.MinGroup)
		// 门槛必须是非 default 的活跃档位（阈值 > 0）。
		// 指向 default 等于“人人可用”，应让运营直接选“全部开放”，
		// 而不是用一个看起来像限制、实际不限制的配置。
		if !ok || minThreshold <= 0 {
			p.Reason = LocalModelsReasonConfigInvalid
			return p
		}
		currentThreshold, ok := thresholdOf(levels, currentGroup)
		if !ok {
			// 用户分组不在活跃档位（如手工设置的自定义组）：按不满足处理。
			p.Reason = LocalModelsReasonGroupNotReached
			return p
		}
		if currentThreshold >= minThreshold {
			p.Allowed = true
			p.Reason = LocalModelsReasonGroupReached
			return p
		}
		p.Reason = LocalModelsReasonGroupNotReached
	default:
		// 未知值一律按关闭处理（含历史行/人工改库）。
		p.Mode = LocalModelsOff
		p.Reason = LocalModelsReasonDisabled
	}
	return p
}

// BuildLocalModelsView 在策略之外补齐营销解锁进度。
//
// 只有 group 模式且未达标时才查累计充值：off/all 与已解锁用户不产生额外查询。
func BuildLocalModelsView(
	ctx context.Context,
	gdb *gorm.DB,
	a *model.App,
	u *model.User,
) (LocalModelsPolicy, error) {
	p := EvaluateLocalModels(a, u.Group)
	if p.Mode != LocalModelsGroup || p.Allowed {
		return p, nil
	}
	progress, err := grouptier.BuildProgress(ctx, gdb, u)
	if err != nil {
		return p, err
	}
	ApplyLocalModelsProgress(&p, progress)
	return p, nil
}

// ApplyLocalModelsProgress 把分组升级进度写进解锁信息（纯函数，便于单测）。
func ApplyLocalModelsProgress(p *LocalModelsPolicy, progress grouptier.Progress) {
	if p == nil || p.Mode != LocalModelsGroup || p.Allowed || !progress.Enabled {
		return
	}
	required := int64(0)
	for _, l := range progress.Levels {
		if l.Group == p.MinGroup {
			required = l.Threshold
			break
		}
	}
	if required <= 0 {
		return
	}
	remaining := required - progress.TotalPaid
	if remaining < 0 {
		remaining = 0
	}
	percent := 0
	if progress.TotalPaid > 0 {
		percent = int(progress.TotalPaid * 100 / required)
	}
	if percent > 100 {
		percent = 100
	}
	levels := make([]LocalModelsUnlockLevel, 0, len(progress.Levels))
	for _, l := range progress.Levels {
		// default 是兜底档（门槛 0），不作为需要“到达”的里程碑。
		if l.Threshold <= 0 {
			continue
		}
		levels = append(levels, LocalModelsUnlockLevel{
			Group:     l.Group,
			Threshold: l.Threshold,
			Discount:  l.Discount,
			Reached:   l.Reached,
			Current:   l.Current,
		})
	}
	p.Unlock = &LocalModelsUnlock{
		RequiredGroup:     p.MinGroup,
		RequiredThreshold: required,
		TotalPaid:         progress.TotalPaid,
		Remaining:         remaining,
		Percent:           percent,
		Levels:            levels,
	}
}

// AdminLocalModelsOf 组装运营页读取结果。
func AdminLocalModelsOf(a *model.App) LocalModelsAdminView {
	mode := NormalizeLocalModelsMode(a.LocalModelsMode)
	minGroup := a.LocalModelsMinGroup
	if mode != LocalModelsGroup {
		// 非 group 模式不保留门槛，避免前端回填出“隐藏但已选”的脏值。
		minGroup = ""
	}
	cfg := tiercfg.Normalize(tiercfg.Load())
	_, enabled := activeTierConfig()
	levels := tiercfg.Levels(cfg)
	groups := make([]LocalModelsGroupOption, 0, len(levels))
	for _, l := range levels {
		// default 是兜底档（阈值 0）。把它作为“最低用户组”等于不限，
		// 所以选项里不出现；要全开放请选“全部开放”。
		if l.Group == "default" || l.Threshold <= 0 {
			continue
		}
		groups = append(groups, LocalModelsGroupOption{Name: l.Group, Threshold: l.Threshold})
	}
	return LocalModelsAdminView{
		Mode:                mode,
		MinGroup:            minGroup,
		GroupUpgradeEnabled: enabled,
		Groups:              groups,
	}
}

// NormalizeLocalModelsMode 归一模式字面量；未知值回落到 off。
func NormalizeLocalModelsMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case LocalModelsAll:
		return LocalModelsAll
	case LocalModelsGroup:
		return LocalModelsGroup
	default:
		return LocalModelsOff
	}
}

// NormalizeLocalModelsInput 校验并归一运营提交的配置。
//
// 返回 (落库的 min_group, 错误提示)；错误提示非空时调用方回 400。
// 只有 group 模式保留 min_group，其它模式一律清空。
func NormalizeLocalModelsInput(mode, minGroup string) (string, string) {
	raw := strings.ToLower(strings.TrimSpace(mode))
	minGroup = strings.TrimSpace(minGroup)
	switch raw {
	case LocalModelsOff, LocalModelsAll:
		if minGroup != "" {
			// 不报错，直接清空：前端在切换模式时可能残留旧值。
			minGroup = ""
		}
		return minGroup, ""
	case LocalModelsGroup:
		cfg, ok := activeTierConfig()
		if !ok {
			return "", "未开启用户分组升级，无法选择按用户组开放"
		}
		if minGroup == "" {
			return "", "请选择最低用户组"
		}
		threshold, found := thresholdOf(tiercfg.Levels(cfg), minGroup)
		if !found || threshold <= 0 {
			return "", "所选最低用户组不在启用自动升级的档位中"
		}
		return minGroup, ""
	default:
		return "", "使用范围取值非法"
	}
}
