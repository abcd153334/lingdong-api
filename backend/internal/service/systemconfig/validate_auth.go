package systemconfig

import (
	"context"
	"encoding/json"

	"gorm.io/gorm"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/money"
)

// validateAuth 校验认证策略键（auth_captcha / auth_login / auth_session /
// auth_register / auth_mfa / auth_event_retention_days）。
//
// 为什么单独一个函数而不是平铺在 validate 里：这些约束彼此相关
// （退避阶梯与阈值、渠道就绪与 contact_verify、绝对有效期与空闲超时），
// 放在一起才能一眼看出「哪些组合是不允许的」。
func validateAuth(ctx context.Context, gdb *gorm.DB, adminID uint64, next map[string]json.RawMessage) error {
	bad := func(msg string) error { return errs.InvalidParam.WithMessage(msg) }

	if raw, ok := next["auth_session"]; ok {
		var v struct {
			AbsoluteTTLSec   int `json:"absolute_ttl_sec"`
			IdleTTLSec       int `json:"idle_ttl_sec"`
			MaxActive        int `json:"max_active"`
			TouchIntervalSec int `json:"touch_interval_sec"`
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			return bad("会话策略格式不合法")
		}
		if v.IdleTTLSec < 300 {
			return bad("会话空闲超时不得低于 300 秒")
		}
		// 绝对有效期 <= 空闲超时等于「空闲超时永不生效」：会话到期前一直是活跃的，
		// 于是「闲置 12 小时自动退出」这条策略被静默取消。
		if v.AbsoluteTTLSec <= v.IdleTTLSec {
			return bad("会话绝对有效期必须大于空闲超时")
		}
		if v.MaxActive < 1 || v.MaxActive > 50 {
			return bad("单用户活跃会话上限必须在 1–50 之间")
		}
		if v.TouchIntervalSec < 0 || v.TouchIntervalSec > 3600 {
			return bad("活跃时间写入间隔必须在 0–3600 秒之间")
		}
	}

	if raw, ok := next["auth_login"]; ok {
		var v struct {
			FailThreshold   int   `json:"fail_threshold"`
			BackoffSeconds  []int `json:"backoff_seconds"`
			IPFailLimit     int   `json:"ip_fail_limit"`
			IPFailWindowSec int   `json:"ip_fail_window_sec"`
			DelayMaxMS      int   `json:"delay_max_ms"`
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			return bad("登录失败策略格式不合法")
		}
		if v.FailThreshold < 3 || v.FailThreshold > 20 {
			return bad("转验证码的失败次数阈值必须在 3–20 之间")
		}
		if v.IPFailLimit < 5 || v.IPFailLimit > 200 {
			return bad("单 IP 失败次数上限必须在 5–200 之间")
		}
		if v.IPFailWindowSec < 60 || v.IPFailWindowSec > 86400 {
			return bad("单 IP 失败统计窗口必须在 60–86400 秒之间")
		}
		if v.DelayMaxMS < 0 || v.DelayMaxMS > 3000 {
			return bad("退避延迟上限必须在 0–3000 毫秒之间")
		}
		if len(v.BackoffSeconds) == 0 {
			return bad("退避阶梯不能为空")
		}
		prev := 0
		for _, s := range v.BackoffSeconds {
			if s < 1 {
				return bad("退避阶梯的每一档都必须大于 0 秒")
			}
			if s <= prev {
				return bad("退避阶梯必须严格递增（例如 60, 300, 900）")
			}
			prev = s
		}
		if v.BackoffSeconds[len(v.BackoffSeconds)-1] > 3600 {
			return bad("退避阶梯的最大档不得超过 3600 秒")
		}
	}

	if raw, ok := next["auth_captcha"]; ok {
		var v struct {
			Scenes map[string]string `json:"scenes"`
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			return bad("人机验证策略格式不合法")
		}
		// 只有登录可配。注册与找回恒为 always（代码常量），配置里出现它们
		// 也不读——写进来只会让人以为"配了这个键就生效"。
		switch v.Scenes["login"] {
		case "always", "after_fails", "off":
		case "":
			return bad("人机验证的登录策略不能为空")
		default:
			return bad("人机验证的登录策略只能是 always / after_fails / off")
		}
	}

	if raw, ok := next["auth_register"]; ok {
		var v struct {
			Mode            string   `json:"mode"`
			ContactVerify   string   `json:"contact_verify"`
			ContactChannels []string `json:"contact_channels"`
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			return bad("注册策略格式不合法")
		}
		switch v.Mode {
		case "open", "invite_only", "closed":
		default:
			return bad("注册模式只能是 open / invite_only / closed")
		}
		switch v.ContactVerify {
		case "required", "off":
		default:
			return bad("联系方式验证只能是 required 或 off")
		}
		seen := make(map[string]bool, len(v.ContactChannels))
		channels := make([]string, 0, len(v.ContactChannels))
		for _, ch := range v.ContactChannels {
			switch ch {
			case "email", "sms":
			default:
				return bad("联系方式渠道只能是 email 或 sms")
			}
			if seen[ch] {
				continue
			}
			seen[ch] = true
			channels = append(channels, ch)
		}
		if v.ContactVerify == "required" && len(channels) == 0 {
			return bad("开启联系方式验证时必须至少选择一个渠道")
		}
		// 「要求验证」但渠道没就绪 = 注册入口必然 500/发不出码。
		// 这里必须拒绝保存，不能等到用户点注册才发现。
		if v.ContactVerify == "required" {
			ready := false
			for _, ch := range channels {
				if channelReady(next, ch) {
					ready = true
					break
				}
			}
			if !ready {
				return bad("所选联系方式渠道尚未启用：请先在「通知」里配置并启用，再开启联系方式验证")
			}
		}
	}

	if raw, ok := next["auth_mfa"]; ok {
		var v struct {
			Policy string `json:"policy"`
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			return bad("二次验证策略格式不合法")
		}
		switch v.Policy {
		case "off", "optional":
		case "required_for_admin":
			// 开启前必须确认「操作者本人已绑定」：策略一保存就立刻对全部管理员生效，
			// 若他自己还没绑，点下「保存」的瞬间就把整个管理台关在门外
			// （唯一后门是服务器上的 cmd/implant，多数部署没有交互式 shell）。
			var cnt int64
			if err := gdb.WithContext(ctx).Model(&model.UserMFA{}).
				Where("uid = ? AND enabled = ?", adminID, true).Count(&cnt).Error; err != nil {
				return err
			}
			if cnt == 0 {
				return bad("请先为当前管理员开启二次验证，再启用「管理员强制二次验证」")
			}
		default:
			return bad("二次验证策略只能是 off / optional / required_for_admin")
		}
	}

	if raw, ok := next["auth_event_retention_days"]; ok {
		var v int
		if err := json.Unmarshal(raw, &v); err != nil {
			return bad("认证日志保留天数必须是整数")
		}
		if v < 7 || v > 730 {
			return bad("认证日志保留天数必须在 7–730 之间")
		}
	}
	return nil
}

// channelReady 判断某个通知渠道是否已启用。
//
// 取值优先用本次提交的 next（运营可能同一次保存里既打开 email 又开验证），
// 否则回落到内存配置（上一次保存后的生效值）。
func channelReady(next map[string]json.RawMessage, channel string) bool {
	raw, ok := next[channel]
	if !ok {
		raw, ok = conf.System().Get(channel)
		if !ok {
			return false
		}
	}
	var v struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return false
	}
	return v.Enabled
}

// checkNum 校验数值键的下限（存在才校验）。
func checkNum(next map[string]json.RawMessage, key string, min float64) error {
	raw, ok := next[key]
	if !ok {
		return nil
	}
	var v float64
	if err := json.Unmarshal(raw, &v); err != nil {
		return errs.InvalidParam.WithMessage(key + " 格式不合法")
	}
	if v < min {
		return errs.InvalidParam.WithMessage(key + " 取值不合法")
	}
	return nil
}

// microLabel 是金额类配置键的中文名（错误文案用）。
var microLabel = map[string]string{
	"balance_limit":  "余额上限",
	"min_topup":      "最低充值金额",
	"register_bonus": "注册赠送金额",
}

// checkMicro 校验金额类配置键：必须是**整数微**，非负且不越界。
//
// 为什么必须是整数而不是小数：读取端 conf.System().Int() 对小数会静默回落默认值，
// 于是「后台显示 0.5 元、实际按默认值生效」且全程没有任何报错。
// 前端输入的是元，提交前必须换算成微（scale 由定价快照下发）。
func checkMicro(next map[string]json.RawMessage, key string) error {
	raw, ok := next[key]
	if !ok {
		return nil
	}
	var v int64
	if err := json.Unmarshal(raw, &v); err != nil {
		return errs.InvalidParam.WithMessage(microLabel[key] + "必须是整数（单位：微，1 元 = 1000000 微）")
	}
	if v < 0 {
		return errs.InvalidParam.WithMessage(microLabel[key] + "不能为负数")
	}
	if err := money.Check(v); err != nil {
		return errs.InvalidParam.WithMessage(microLabel[key] + "超出可表示范围")
	}
	return nil
}

// confIntOf 取本次提交值，缺省回落当前生效值。
func confIntOf(next, prev map[string]json.RawMessage, key string) int64 {
	if raw, ok := next[key]; ok {
		var v int64
		if json.Unmarshal(raw, &v) == nil {
			return v
		}
	}
	if raw, ok := prev[key]; ok {
		var v int64
		if json.Unmarshal(raw, &v) == nil {
			return v
		}
	}
	return 0
}
