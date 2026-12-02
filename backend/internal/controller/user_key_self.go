package controller

// 本文件是**托管密钥自举**（凭证操作它自己）的两条端点：
//
//	POST /api/user/key/rotate   用当前有效的托管密钥换一把新明文
//	GET  /api/user/key/health   自检：这把钥现在什么状态、还剩多久、为什么用不了
//
// 两者都只认 API KEY（会话票一律 401、自建 KEY 一律 403）。目标行由鉴权时
// 命中的那把钥决定，**不接受任何入参指定** —— 这是"不存在越权面"的结构性保证，
// 而不是靠 handler 里再判一次权限。
//
// 为什么需要它们：轮换端点原先只认会话票，而接入方后端没有会话票，于是
// "密钥需要换新"必然需要真人介入 —— 一个本该自动化的运维动作变成了人工工单，
// 中间还可能拖到窗口结束、应用彻底断服。

import (
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/db"
	"lingdong-api/internal/middleware"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/service/apikey"
	"lingdong-api/internal/service/authevent"
)

// UserKeySelfRotate 处理 POST /api/user/key/rotate。
//
// 非幂等：每次调用都生成新明文，旧明文**立即失效**（2026-12-02 起无重叠窗口）。
// 重复调用由 CAS 挡住，返回 409 key_rotate_busy —— 语义是"有并发轮换在跑，
// 稍后重试"。
func UserKeySelfRotate(c *gin.Context) {
	k, ok := middleware.HostedKeyFromCtx(c)
	if !ok {
		response.FailDef(c, errs.Unauthorized)
		return
	}
	res, err := apikey.RotateSelf(c.Request.Context(), k.ID)
	if err != nil {
		// 这里带的就是那把钥，`key_disabled` 语义正确（401：换凭证或等人工）。
		response.FailDef(c, apikey.DefOr(err, errs.Internal))
		return
	}

	// 无人值守的换钥必须留痕：事后追溯"凌晨三点密钥被换了三次"时，
	// 这条事件是唯一能区分"应用自愈"与"有人登进来操作"的凭据。
	recordKeyEvent(c, authevent.EventKeySelfRotate, res.Key.ID, map[string]any{
		"kind": model.KeyKindHosted, "app_id": res.Key.AppID,
	})
	response.OK(c, gin.H{
		"key":       newHostedKeyView(res.Key),
		"plaintext": res.Plaintext,
	})
}

// hostedKeyHealth 是自检响应里的 key 段。
type hostedKeyHealth struct {
	ID     uint64 `json:"id"`
	Prefix string `json:"prefix"`
	// Status / DisabledReason 在这里是**真实可读**的：自检走"只验明文"的鉴权
	// （middleware.HostedKeyInspectAuth），被禁、过期、IP 不符的钥也能进来问原因。
	// 若自检也要求"先能用"，这两个字段就永远是 1 / 空串 —— 挂诊断的名义、
	// 拿不到诊断的信息。
	Status int `json:"status"`
	// DisabledReason：2026-12-02（M66）起唯一成因是 admin_block（平台封禁，
	// 轮换不会解除，需联系平台）；空串 = 启用中。闲置超期机制已移除。
	DisabledReason string `json:"disabled_reason"`
	// ViaPrevious 恒为 false：重叠窗口机制已随 M66 移除。字段保留为兼容
	// （旧接入方的解析代码不必改）。
	ViaPrevious bool `json:"via_previous"`
	// ExpiredAt 恒为 null：托管密钥永不过期。字段保留为兼容。
	ExpiredAt *time.Time `json:"expired_at"`
	// ExpiresInSeconds 恒为 null（ExpiredAt 恒 null）。字段保留为兼容。
	ExpiresInSeconds         *int64     `json:"expires_in_seconds"`
	PreviousExpiresAt        *time.Time `json:"previous_expires_at"`
	PreviousExpiresInSeconds *int64     `json:"previous_expires_in_seconds"`
	Scopes                   []string   `json:"scopes"`
	// AllowIPs 是 IP 白名单。被 401 key_ip_denied 拒绝时应用进不来自检 ——
	// 这条端点**不校验 IP**，正是为了让它能回答"是不是 IP 的问题"。
	AllowIPs      []string   `json:"allow_ips"`
	AmountLimit   int64      `json:"amount_limit"`
	Used          int64      `json:"used"`
	RPMLimit      int        `json:"rpm_limit"`
	CreatedAt     time.Time  `json:"created_at"`
	ResetSecretAt *time.Time `json:"reset_secret_at"`
}

// UserKeyHealth 处理 GET /api/user/key/health。
//
// 它回答三个问题，且**只**回答这三个：
//  1. 这把钥是什么状态（status + disabled_reason）
//  2. 有效期状态（expired_at/expires_in_seconds，2026-12-02 起恒 null ——
//     字段保留为兼容，旧接入方解析代码不必改）
//  3. 账号是否被停用（account.status；2 = 所有调用都会被 403 拒绝）
//
// **刻意没有 `healthy` 布尔**：它是 status / account.status 两个事实的再组合，
// 多一个派生字段就多一处会与事实漂移的地方。
// 判定"能不能用"仍然只有 apikey.Authenticate 一处。
//
// 也**不返回**余额，不返回"能否调模型"：那由 billing 判据决定（欠费闸
// billing.ArrearsBlock、KEY 顶额还要算本次金额）。健康端点拿不到本次金额，
// 任何布尔都会变成与 billing 并行的第二套真相源 —— 一处今天对、明天改价就错。
func UserKeyHealth(c *gin.Context) {
	k, ok := middleware.HostedKeyFromCtx(c)
	if !ok {
		response.FailDef(c, errs.Unauthorized)
		return
	}
	now := time.Now()
	var u model.User
	if err := db.DB.WithContext(c.Request.Context()).Select("id", "status").
		First(&u, k.UserID).Error; err != nil {
		// 用户已被拆除：这把钥没有归属了，按无效凭证处理（不是 500）。
		response.FailDef(c, errs.InvalidAPIKey)
		return
	}
	response.OK(c, gin.H{
		// 让应用对表时间不必依赖本机时钟（容器时钟漂移很常见）。
		"server_time": now,
		"key": hostedKeyHealth{
			ID: k.ID, Prefix: k.KeyPrefix,
			Status: int(k.Status), DisabledReason: k.DisabledReason,
			ViaPrevious: false,
			ExpiredAt:   nil,
			// 与 ExpiredAt 一样恒 null：托管密钥永不过期（M66 起）。
			ExpiresInSeconds:         nil,
			PreviousExpiresAt:        nil,
			PreviousExpiresInSeconds: nil,
			Scopes:                   apikey.DecodeStrings(k.Scopes),
			AllowIPs:                 apikey.DecodeStrings(k.AllowIPs),
			AmountLimit:              k.AmountLimit, Used: k.Used, RPMLimit: k.RPMLimit,
			CreatedAt: k.CreatedAt, ResetSecretAt: k.ResetSecretAt,
		},
		// 账号状态必须下发：它决定 403 forbidden，而这把钥本身完全正常。
		// 不返回它，应用就会拿"钥是好的"去解释一次 403，排错方向直接跑偏。
		"account": gin.H{"status": int(u.Status)},
	})
}
