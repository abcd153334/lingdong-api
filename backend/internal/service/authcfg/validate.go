package authcfg

import (
	"encoding/json"
	"fmt"

	"lingdong-api/internal/conf"
)

// GetRaw 读取一个系统配置键的原始 JSON；启动校验传 conf.System().Get，
// 管理台保存校验传「本次提交值优先、否则当前生效值」。
type GetRaw func(key string) (json.RawMessage, bool)

// CandidateOptions 是配置候选校验的注入项。
type CandidateOptions struct {
	ChannelReady func(channel string) bool
	// AdminMFAEnabled 仅管理台保存 required_for_admin 时需要校验；启动校验传 nil 跳过该条。
	AdminMFAEnabled func() (bool, error)
}

// ValidateCandidate 是认证策略配置值的唯一规则集（启动校验与管理台保存共用）。
//
// 返回普通 error（中文原因）；HTTP 层负责映射为 invalid_param。缺失的键跳过，
// 由启动的 requiredKeys 检查或管理台的分片保存语义负责。
func ValidateCandidate(get GetRaw, opt CandidateOptions) error {
	if get == nil {
		return fmt.Errorf("authcfg: 缺少配置读取器")
	}
	if raw, ok := get("auth_session"); ok {
		var v struct {
			AbsoluteTTLSec   int `json:"absolute_ttl_sec"`
			IdleTTLSec       int `json:"idle_ttl_sec"`
			MaxActive        int `json:"max_active"`
			TouchIntervalSec int `json:"touch_interval_sec"`
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("会话策略格式不合法")
		}
		if v.IdleTTLSec < 300 {
			return fmt.Errorf("会话空闲超时不得低于 300 秒")
		}
		if v.AbsoluteTTLSec <= v.IdleTTLSec {
			return fmt.Errorf("会话绝对有效期必须大于空闲超时")
		}
		if v.MaxActive < 1 || v.MaxActive > 50 {
			return fmt.Errorf("单用户活跃会话上限必须在 1–50 之间")
		}
		if v.TouchIntervalSec < 0 || v.TouchIntervalSec > 3600 {
			return fmt.Errorf("活跃时间写入间隔必须在 0–3600 秒之间")
		}
	}

	if raw, ok := get("auth_login"); ok {
		var v struct {
			FailThreshold   int   `json:"fail_threshold"`
			BackoffSeconds  []int `json:"backoff_seconds"`
			IPFailLimit     int   `json:"ip_fail_limit"`
			IPFailWindowSec int   `json:"ip_fail_window_sec"`
			DelayMaxMS      int   `json:"delay_max_ms"`
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("登录失败策略格式不合法")
		}
		if v.FailThreshold < 3 || v.FailThreshold > 20 {
			return fmt.Errorf("转验证码的失败次数阈值必须在 3–20 之间")
		}
		if v.IPFailLimit < 5 || v.IPFailLimit > 200 {
			return fmt.Errorf("单 IP 失败次数上限必须在 5–200 之间")
		}
		if v.IPFailWindowSec < 60 || v.IPFailWindowSec > 86400 {
			return fmt.Errorf("单 IP 失败统计窗口必须在 60–86400 秒之间")
		}
		if v.DelayMaxMS < 0 || v.DelayMaxMS > 3000 {
			return fmt.Errorf("退避延迟上限必须在 0–3000 毫秒之间")
		}
		if len(v.BackoffSeconds) == 0 {
			return fmt.Errorf("退避阶梯不能为空")
		}
		prev := 0
		for _, s := range v.BackoffSeconds {
			if s < 1 {
				return fmt.Errorf("退避阶梯的每一档都必须大于 0 秒")
			}
			if s <= prev {
				return fmt.Errorf("退避阶梯必须严格递增（例如 60, 300, 900）")
			}
			prev = s
		}
		if v.BackoffSeconds[len(v.BackoffSeconds)-1] > 3600 {
			return fmt.Errorf("退避阶梯的最大档不得超过 3600 秒")
		}
	}

	if raw, ok := get("auth_captcha"); ok {
		var v struct {
			Scenes map[string]string `json:"scenes"`
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("人机验证策略格式不合法")
		}
		switch v.Scenes["login"] {
		case "always", "after_fails", "off":
		case "":
			return fmt.Errorf("人机验证的登录策略不能为空")
		default:
			return fmt.Errorf("人机验证的登录策略只能是 always / after_fails / off")
		}
	}

	if raw, ok := get("auth_register"); ok {
		var v struct {
			Mode            string   `json:"mode"`
			ContactVerify   string   `json:"contact_verify"`
			ContactChannels []string `json:"contact_channels"`
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("注册策略格式不合法")
		}
		switch v.Mode {
		case "open", "invite_only", "closed":
		default:
			return fmt.Errorf("注册模式只能是 open / invite_only / closed")
		}
		switch v.ContactVerify {
		case "required", "off":
		default:
			return fmt.Errorf("联系方式验证只能是 required 或 off")
		}
		seen := make(map[string]bool, len(v.ContactChannels))
		channels := make([]string, 0, len(v.ContactChannels))
		for _, ch := range v.ContactChannels {
			switch ch {
			case "email", "sms":
			default:
				return fmt.Errorf("联系方式渠道只能是 email 或 sms")
			}
			if seen[ch] {
				continue
			}
			seen[ch] = true
			channels = append(channels, ch)
		}
		if v.ContactVerify == "required" {
			if len(channels) == 0 {
				return fmt.Errorf("开启联系方式验证时必须至少选择一个渠道")
			}
			ready := false
			for _, ch := range channels {
				if opt.ChannelReady != nil && opt.ChannelReady(ch) {
					ready = true
					break
				}
			}
			if !ready {
				return fmt.Errorf("所选联系方式渠道尚未启用：请先在「通知」里配置并启用，再开启联系方式验证")
			}
		}
	}

	if raw, ok := get("auth_mfa"); ok {
		var v struct {
			Policy string `json:"policy"`
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("二次验证策略格式不合法")
		}
		switch v.Policy {
		case "off", "optional":
		case "required_for_admin":
			if opt.AdminMFAEnabled != nil {
				ok, err := opt.AdminMFAEnabled()
				if err != nil {
					return err
				}
				if !ok {
					return fmt.Errorf("请先为当前管理员开启二次验证，再启用「管理员强制二次验证」")
				}
			}
		default:
			return fmt.Errorf("二次验证策略只能是 off / optional / required_for_admin")
		}
	}

	if raw, ok := get("auth_event_retention_days"); ok {
		var v int
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("认证日志保留天数必须是整数")
		}
		if v < 7 || v > 730 {
			return fmt.Errorf("认证日志保留天数必须在 7–730 之间")
		}
	}
	return nil
}

// CurrentConfigGetter 以当前生效的内存配置读取 raw（启动校验用）。
func CurrentConfigGetter() GetRaw {
	return func(key string) (json.RawMessage, bool) {
		raw, ok := conf.System().Get(key)
		if !ok {
			return nil, false
		}
		return raw, true
	}
}
