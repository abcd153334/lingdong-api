package systemconfig

import (
	"context"
	"encoding/json"

	"gorm.io/gorm"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/money"
	"lingdong-api/internal/service/authcfg"
)

// validateAuth 校验认证策略键（auth_captcha / auth_login / auth_session /
// auth_register / auth_mfa / auth_event_retention_days）。
//
// 具体规则统一收口在 authcfg.ValidateCandidate（与启动期 authcfg.Validate 共用同一套），
// 本层只负责：把候选提交值覆盖到当前配置之上，以及检查「改 required_for_admin 前
// 当前管理员必须已绑定 MFA」这一依赖数据库的管理台专属规则。
func validateAuth(ctx context.Context, gdb *gorm.DB, adminID uint64, next, prev map[string]json.RawMessage) error {
	// required_for_admin 的管理台专属前置检查（依赖当前操作者数据库状态）。
	if raw, ok := next["auth_mfa"]; ok {
		var v struct {
			Policy string `json:"policy"`
		}
		if err := json.Unmarshal(raw, &v); err == nil && v.Policy == "required_for_admin" {
			var cnt int64
			if err := gdb.WithContext(ctx).Model(&model.UserMFA{}).
				Where("uid = ? AND enabled = ?", adminID, true).Count(&cnt).Error; err != nil {
				return err
			}
			if cnt == 0 {
				return errs.InvalidParam.WithMessage("请先为当前管理员开启二次验证，再启用「管理员强制二次验证」")
			}
		}
	}

	get := func(key string) (json.RawMessage, bool) {
		if raw, ok := next[key]; ok {
			return raw, true
		}
		if raw, ok := prev[key]; ok {
			return raw, true
		}
		return conf.System().Get(key)
	}
	err := authcfg.ValidateCandidate(get, authcfg.CandidateOptions{
		ChannelReady: func(channel string) bool { return channelReady(next, prev, channel) },
	})
	if err != nil {
		return errs.InvalidParam.WithMessage(err.Error())
	}
	return nil
}

// channelReady 判断某个通知渠道是否已启用。
//
// 取值优先用本次提交的 next（运营可能同一次保存里既打开 email 又开验证），
// 否则回落到内存配置（上一次保存后的生效值）。
func channelReady(next, prev map[string]json.RawMessage, channel string) bool {
	raw, ok := next[channel]
	if !ok {
		raw, ok = prev[channel]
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
