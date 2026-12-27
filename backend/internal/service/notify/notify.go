// Package notify 是通知通道（SMTP 邮件 / 短信）的统一发送层（S10，step-10 §⑤）。
// 统一语义：通道未启用或参数不完整 → errs.NotifyChannelDisabled（调用方按「未配置即禁用」分支处理）。
package notify

import (
	"context"
	"encoding/json"
	"strings"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/service/storage"
	"lingdong-api/internal/service/systemconfig"
)

// 验证码场景（与 service/auth 的 scene 常量一致；此处为字符串常量，避免反向依赖）。
const (
	SceneEmailBind     = "email_bind"
	ScenePhoneBind     = "phone_bind"
	ScenePasswordReset = "password_reset"
)

// EmailSettings 是 `email` 配置键的结构（v2.0 §4.2.6）。
type EmailSettings struct {
	Enabled    bool              `json:"enabled"`
	SMTPHost   string            `json:"smtp_host"`
	SMTPPort   int               `json:"smtp_port"`
	Encryption string            `json:"encryption"`
	Username   string            `json:"username"`
	Password   string            `json:"password"`
	FromAddr   string            `json:"from_addr"`
	SenderName string            `json:"sender_name"`
	Scenes     map[string]bool   `json:"scenes"`
	Templates  map[string]TplCfg `json:"templates"`
}

// TplCfg 是单场景邮件模板。
type TplCfg struct {
	Subject string `json:"subject"`
	Body    string `json:"body"`
}

// SMSSettings 是 `sms` 配置键的结构（v2.0 §4.2.6）。
type SMSSettings struct {
	Enabled    bool                      `json:"enabled"`
	Active     string                    `json:"active"`
	DailyLimit int64                     `json:"daily_limit"`
	Channels   map[string]map[string]any `json:"channels"`
}

// Email 返回当前生效的邮件配置。
func Email() EmailSettings {
	var s EmailSettings
	_ = conf.System().Unmarshal("email", &s)
	return s
}

// SMS 返回当前生效的短信配置。
func SMS() SMSSettings {
	var s SMSSettings
	_ = conf.System().Unmarshal("sms", &s)
	return s
}

// EmailReady 判断邮件通道是否可用于发送（总闸 + SMTP 关键参数齐备）。
func EmailReady() bool { return emailReady(Email()) }

func emailReady(e EmailSettings) bool {
	if !e.Enabled || strings.TrimSpace(e.SMTPHost) == "" || e.SMTPPort < 1 || e.SMTPPort > 65535 ||
		strings.TrimSpace(e.FromAddr) == "" {
		return false
	}
	// 与 systemconfig.validateEmail 的必填口径一致：启用时认证用户名/密码必须有效，
	// 且不能是脱敏占位符（历史损坏值绝不能当密钥发出去）。
	if strings.TrimSpace(e.Username) == "" || strings.TrimSpace(e.Password) == "" ||
		strings.Contains(e.Password, storage.Mask) {
		return false
	}
	// PlainAuth 只能走加密连接：未加密配置直接判未就绪，避免发送时才报错。
	if e.Encryption != "ssl" && e.Encryption != "starttls" {
		return false
	}
	switch e.Encryption {
	case "", "ssl", "starttls", "none":
		return true
	default:
		return false
	}
}

// SMSReady 判断短信通道是否可用于发送（总闸 + 选中渠道参数齐备）。
func SMSReady() bool { return smsReady(SMS()) }

func smsReady(s SMSSettings) bool {
	if !s.Enabled || s.Channels == nil {
		return false
	}
	ch := s.Channels[s.Active]
	if ch == nil {
		return false
	}
	keys := systemconfig.SmsChannelFieldKeys(s.Active)
	if len(keys) == 0 {
		return false
	}
	for _, key := range keys {
		v, ok := ch[key].(string)
		if !ok || strings.TrimSpace(v) == "" || strings.Contains(v, storage.Mask) {
			return false
		}
	}
	return true
}

// SiteName 读取站点名（邮件模板变量兜底）。
func SiteName() string {
	var site struct {
		SiteName string `json:"site_name"`
	}
	_ = conf.System().Unmarshal("site", &site)
	if site.SiteName == "" {
		return "灵动 API"
	}
	return site.SiteName
}

// SendCode 按场景分发验证码通知：邮箱类场景走 SMTP（reset_password 模板），手机号场景走短信。
// 事务性验证码不受 email.scenes 总闸约束（scenes 仅约束通知类邮件）。
func SendCode(ctx context.Context, scene, target, code string) error {
	switch scene {
	case SceneEmailBind, ScenePasswordReset:
		return sendTemplateMail(ctx, "reset_password", target, map[string]string{"code": code})
	case ScenePhoneBind:
		return sendSMS(ctx, target, code)
	default:
		return errs.NotifyChannelDisabled
	}
}

// SendTestEmail 发送一封测试邮件（管理端「测试发送」；不走 scenes 总闸）。
func SendTestEmail(ctx context.Context, to string) error {
	e := Email()
	if !emailReady(e) {
		return errs.NotifyChannelDisabled
	}
	subject := "【" + SiteName() + "】邮件通道测试"
	body := "这是一封来自 " + SiteName() + " 的测试邮件。\n\n收到本邮件说明 SMTP 通道配置正确。"
	return sendMail(ctx, e, to, subject, body)
}

// SendTestSMS 发送一条测试短信（管理端「测试发送」）。
func SendTestSMS(ctx context.Context, phone string) error {
	s := SMS()
	if !smsReady(s) {
		return errs.NotifyChannelDisabled
	}
	return sendSMSWithSettings(ctx, s, phone, "123456")
}

// sendTemplateMail 渲染指定场景模板并发送；模板缺失或通道未就绪时返回 NotifyChannelDisabled。
func sendTemplateMail(ctx context.Context, scene, to string, vars map[string]string) error {
	e := Email()
	if !emailReady(e) {
		return errs.NotifyChannelDisabled
	}
	tpl, ok := e.Templates[scene]
	if !ok || tpl.Subject == "" || tpl.Body == "" {
		return errs.NotifyChannelDisabled
	}
	vars["site_name"] = SiteName()
	return sendMail(ctx, e, to, render(tpl.Subject, vars), render(tpl.Body, vars))
}

// render 替换模板中的 {{key}} 变量。
func render(tpl string, vars map[string]string) string {
	out := tpl
	for k, v := range vars {
		out = strings.ReplaceAll(out, "{{"+k+"}}", v)
	}
	return out
}

// jsonString 读取渠道参数中的字符串项。
func jsonString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

// marshalJSON 序列化任意值为 JSON 字符串（短信 TemplateParam）。
func marshalJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}
