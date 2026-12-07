// Package systemconfig 是 system_config 的统一读写入口（S10，step-10 §⑤）。
// 职责：全量读取（敏感字段脱敏回显）、全量保存（键集校验 → 值校验 → 落库 → 热更新 → 审计）。
package systemconfig

import (
	"lingdong-api/internal/service/audit"
)

// Mask 是敏感字段的回显占位符；提交时字段值等于该串表示「保持原值不变」。
const Mask = "******"

// Keys 是冻结的键集（33 个）。
//
// 新增/删除键要同时改：seed、前端 AdminConfigValues、e2e config.spec 的键数断言、
// docs/v1.1 的 system_config 键表。历史设计稿已归档到 _workspace/archive/prototype，不参与运行。
//
// 已删除的三个键（不再有对应概念，留痕备查）：
//   - recharge_ratio：额度刻度（qpc）。金额已是绝对微，没有「1 元兑多少额度」这层换算；
//   - recharge_multiplier：充值倍率。到账 = 实付，不再有让利系数；
//   - group_ratios：分组倍率（float）。改为 group_discount（微比例整数，1e6 = 不打折）。
var Keys = []string{
	// portal_enabled 是运营模式总开关（关闭 = 纯服务端：门户站点不可用，仅管理员可登录）。
	// 放第一位：它决定「这套部署对外提供什么」，比任何业务参数都靠前。
	"portal_enabled",
	"site", "group_discount", "group_tiers", "cny_per_usd", "balance_limit",
	"min_topup", "register_bonus", "custom_topup_enabled", "pay_channels", "retry_times",
	"file_retention_days", "poll_deadline_min", "logs_retention_days",
	"archive_retention_days", "audit_retention_days", "rate_limit_defaults",
	"auth_captcha", "auth_login", "auth_session", "auth_register",
	"auth_mfa", "auth_event_retention_days",
	"storage", "uploads", "email",
	"sms", "aff", "monitor", "announcements", "about_content", "agreement_content",
	"modality_defaults",
	// 发布清单地址：一键更新据此判断"有没有新版本"。放通用页签（与站点品牌同屏，
	// 因为它们都属于"这套部署对外是什么样子"）。
	"release_manifest_url",
	// 云端模型目录开关：运行时可改，避免 LD_CLOUD_MANIFEST 必须重启。
	"cloud_manifest_enabled",
}

// 审计子动作映射：键变化时追加对应审计动作（G18 枚举）。
var auditByKey = map[string]string{
	// 门户开关改的是「谁能登录」，与 auth_* 同域；出事时同样要回答「什么时候被谁关的」。
	"portal_enabled": audit.ActionConfigAuth,
	"pay_channels":   audit.ActionConfigPay,
	"storage":        audit.ActionConfigStorage,
	"uploads":        audit.ActionConfigFiles,
	"email":          audit.ActionConfigNotify,
	"sms":            audit.ActionConfigNotify,
	// 认证策略改动会直接改变「谁能注册、能被爆破多久、会话活多久」，
	// 必须留痕：出事时第一个要回答的问题就是「这个阈值什么时候被谁改的」。
	"auth_captcha":              audit.ActionConfigAuth,
	"auth_login":                audit.ActionConfigAuth,
	"auth_session":              audit.ActionConfigAuth,
	"auth_register":             audit.ActionConfigAuth,
	"register_bonus":            audit.ActionConfigAuth,
	"auth_mfa":                  audit.ActionConfigAuth,
	"auth_event_retention_days": audit.ActionConfigAuth,
}

var keySet = func() map[string]bool {
	m := make(map[string]bool, len(Keys))
	for _, k := range Keys {
		m[k] = true
	}
	return m
}()
