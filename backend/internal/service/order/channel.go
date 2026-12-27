package order

import (
	"context"
	"net/url"
	"strings"
	"time"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/service/payment"
)

// resolveChannel 解析下单渠道与支付方式，返回的 method 一定是归一化后的枚举。
//
// channelID 只是**优先尝试**：渠道被停用/删除时按方式回退到同方式的第一个可用渠道，
// 用户看到的仍然是「微信支付」，结果一致。但有两条硬边界：
//  1. 渠道存在且启用、只是不支持该方式 → 报错，**不静默改道**
//     （静默改道会掩盖前端传错，而且可能把钱导向另一个商户号）；
//  2. 重试支付**不得走本函数**（见 resolveRetryChannel）—— 订单的回调地址与
//     验签密钥绑死原渠道，换渠道建的单永远无法入账。
func resolveChannel(channelID, method string) (payment.Channel, payment.Method, error) {
	channelID = strings.TrimSpace(channelID)
	var m payment.Method
	if raw := strings.TrimSpace(method); raw != "" {
		parsed, ok := payment.ParseMethod(raw)
		if !ok {
			return payment.Channel{}, "", errs.PayMethodUnavailable
		}
		m = parsed
	}

	// 未指定渠道：有明确方式就按方式路由，否则取收银台第一个可用项。
	if channelID == "" {
		opts := payment.Options()
		if len(opts) == 0 {
			return payment.Channel{}, "", errs.PayMethodDisabled
		}
		if m != "" {
			// 只给了方式、没给渠道（例如旧前端缓存只回传了 method）：
			// 必须按方式去找承接渠道，不能盲取第一个 —— 用户选支付宝却拿到微信通道，
			// 是他点了支付宝之后被扣了微信的钱。
			opt, ok := payment.OptionByMethod(m)
			if !ok {
				return payment.Channel{}, "", errs.PayMethodUnavailable
			}
			ch, found := payment.FindChannel(opt.ChannelID)
			if !found || !ch.Enabled {
				return payment.Channel{}, "", errs.PayMethodDisabled
			}
			mm, _ := payment.ParseMethod(opt.Method)
			return ch, mm, nil
		}
		first := opts[0]
		ch, ok := payment.FindChannel(first.ChannelID)
		if !ok {
			return payment.Channel{}, "", errs.PayMethodDisabled
		}
		mm, _ := payment.ParseMethod(first.Method)
		return ch, mm, nil
	}

	ch, found := payment.FindChannel(channelID)
	// ChannelUsable 额外挡掉「启用但必填不全」：这种渠道的回调必然验签失败，
	// 让它建单就是把用户的钱送进一个永远到不了账的黑洞。
	if !found || !ch.Enabled || !payment.ParseProtocol(ch.Protocol).Valid() || !payment.ChannelUsable(ch) {
		// 渠道没了/停了：按方式回退。找不到同方式的渠道才报错。
		if m != "" {
			if opt, ok := payment.OptionByMethod(m); ok {
				if ch2, ok2 := payment.FindChannel(opt.ChannelID); ok2 {
					mm, _ := payment.ParseMethod(opt.Method)
					return ch2, mm, nil
				}
			}
		}
		if len(payment.Options()) == 0 {
			return payment.Channel{}, "", errs.PayMethodDisabled
		}
		return payment.Channel{}, "", errs.PayMethodUnavailable
	}
	// 币种校验：显式传 channel_id 绕过了 Options() 的币种过滤，
	// 必须在这里再拦一道 —— 否则「切了美元却还能用人民币渠道下单」。
	if !ch.SettlesIn(conf.SiteCurrency()) {
		return payment.Channel{}, "", errs.PayMethodUnavailable
	}

	if m != "" {
		// 两道关都要过：
		//  1. SupportsMethod —— 协议层能不能表达这种支付方式（易支付表达不了聚合）；
		//  2. 本渠道有没有勾选这种方式 —— 协议支持不代表运营开通了它。
		// 少了第 2 条，一条只勾了微信的易支付渠道也会接下支付宝订单，
		// 上游若没开通支付宝，用户看到的是「支付失败」，排查时却找不到原因。
		if !ch.SupportsMethod(m) || !channelHasMethod(ch, m) {
			return payment.Channel{}, "", errs.PayMethodUnavailable
		}
		return ch, m, nil
	}

	// 未指定方式：取该渠道第一个具体方式；一个都没有则按聚合处理。
	for _, raw := range ch.Methods {
		if mm, ok := payment.ParseMethod(raw); ok && mm.Specific() {
			return ch, mm, nil
		}
	}
	return ch, payment.MethodAggregate, nil
}

// channelHasMethod 判断渠道是否勾选了某种支付方式（配置原文可能是中文，先归一化）。
//
// 空 methods 视为「未声明」：协议合法的老配置（迁移前只有聚合支付）靠
// Options() 的兜底分支处理，这里不做二次猜测。
func channelHasMethod(ch payment.Channel, m payment.Method) bool {
	if len(ch.Methods) == 0 {
		return false
	}
	for _, raw := range ch.Methods {
		if parsed, ok := payment.ParseMethod(raw); ok && parsed == m {
			return true
		}
	}
	return false
}

// resolveRetryChannel 是**重试支付专用**的渠道解析：锁死订单原渠道，绝不换渠道。
//
// 为什么不能复用 resolveChannel：后者在渠道停用时会按方式回退到别的渠道。
// 但订单的 notify_url（含 channel_id）、验签密钥、上游单号全部绑死原渠道，
// 用另一个渠道 Create 出来的单，用户付款后回调永远验签失败 —— 钱进了别人家，
// 我们这边订单还是 pending。宁可报错让用户重新下单。
func resolveRetryChannel(o *model.Order) (payment.Channel, payment.Method, error) {
	ch, ok := payment.FindChannel(o.PayChannelID)
	if !ok {
		return payment.Channel{}, "", errs.PayMethodDisabled
	}
	// 停用的渠道不再建新支付单：停用往往意味着商户号异常或正在轮换密钥，
	// 继续用它只会得到一串「支付失败」，用户还以为是系统坏了。
	if !ch.Enabled || !payment.ParseProtocol(ch.Protocol).Valid() {
		return payment.Channel{}, "", errs.PayMethodDisabled
	}
	m, ok := payment.ParseMethod(o.PayMethod)
	if !ok {
		return payment.Channel{}, "", errs.PayMethodUnavailable
	}
	if !ch.SupportsMethod(m) {
		return payment.Channel{}, "", errs.PayMethodUnavailable
	}
	return ch, m, nil
}

// payURLs 构造回调与跳转地址。
//
// 只校验「是绝对 URL」与长度，不做 IP 校验：apiBase 来自**管理员配置**（不是我方要请求的目标），
// SSRF 面在于「我方主动请求用户给的地址」，这里恰好相反——是上游来请求我们。
// 强制 IP 校验会让本地开发（127.0.0.1）与内网预发环境完全无法下单。
func payURLs(ctx context.Context, ch payment.Channel) (notify, returnURL string, err error) {
	apiBase, siteBase := siteURLs()
	if apiBase == "" {
		return "", "", errs.PayNotConfigured
	}
	notify = apiBase + "/api/pay/" + ch.ID + "/notify"
	if len(notify) > 128 {
		return "", "", errs.PayNotConfigured
	}
	u, perr := url.Parse(notify)
	if perr != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", "", errs.PayNotConfigured
	}
	// 优先受信 Web 页面注入的浏览器回跳基址（仅独立 Web / 同源 /canvas/），
	// 其次渠道级 return_url，最后回落站点充值页（门户/桌面旧行为）。
	returnURL = returnURLOf(ctx)
	if returnURL == "" {
		returnURL = strings.TrimSpace(ch.Params.ReturnURL)
	}
	if returnURL == "" && siteBase != "" {
		returnURL = siteBase + "/topup"
	}
	return notify, returnURL, nil
}

// resultOf 用订单当前状态构造下单响应（含剩余有效期秒数，前端据此倒计时，
// 不用本地时钟减 expire_at —— 用户本机时间快 10 分钟就会一进页面就超时）。
func resultOf(o *model.Order) *CreateResult {
	return &CreateResult{
		ID: o.ID, OutTradeNo: o.OutTradeNo,
		AmountCent: o.AmountCent, Credited: o.Credited, Status: o.Status,
		Currency:   currencyOf(o),
		PayChannel: o.PayChannel, PayChannelID: o.PayChannelID,
		PayMethod: o.PayMethod, PayMethodLabel: payment.MethodLabel(o.PayMethod), PayProtocol: o.PayProtocol,
		CashierURL: o.PayURL, PayURL: o.PayURL, QRRef: o.QRRef,
		ExpiresIn: expiresIn(o), PayError: o.PayError,
		PayRetryable: o.Status == "pending" && o.PayURL == "" && o.QRRef == "" && o.PayAttempts < maxPayAttempts,
	}
}

// expireAtOf 返回订单的绝对失效时间（喂给 payment.CreateRequest.ExpireAt）。
//
// 必须传绝对时间：`RetryPay` 在第 4 分钟重试时若让协议层按 now+TTL 计算，
// 上游有效期会多活 4 分钟，而本地已经要关单了。
func expireAtOf(o *model.Order) time.Time {
	if o.ExpireAt != nil {
		return *o.ExpireAt
	}
	return time.Now().Add(pendingTTL)
}

// expiresIn 返回剩余有效期秒数。
func expiresIn(o *model.Order) int {
	if o.ExpireAt == nil {
		return int(pendingTTL.Seconds())
	}
	d := time.Until(*o.ExpireAt)
	if d <= 0 {
		return 0
	}
	return int(d.Seconds())
}
