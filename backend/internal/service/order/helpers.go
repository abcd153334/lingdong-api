package order

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/money"
	"lingdong-api/internal/pkg/sitecfg"
)

// 订单相关 Redis 短锁的 TTL。
const (
	// topupLockTTL 覆盖「同一用户并发下新单」的整段处理（前置校验 + 锁内额度事务）。
	topupLockTTL = 30 * time.Second
	// orderPayCreateLockTTL 覆盖「同一订单向上游创建支付」：RetryPay 最多 查单 3s + 建单 5s + DB。
	orderPayCreateLockTTL = 20 * time.Second
	// orderPlaceJobTimeout 是下单进入落单/上游/回写后的固定预算（与客户端连接解耦）。
	orderPlaceJobTimeout = 15 * time.Second
	// orderRetryPayJobTimeout 是重试支付的固定预算（查单 3s + 建单 5s + DB）。
	orderRetryPayJobTimeout = 15 * time.Second
	// qrResolveTimeout 是单次二维码解析（含一次重试）的预算。
	qrResolveTimeout = 12 * time.Second
)

// acquireRedisLock 尝试获取短锁；Redis 不可用或出错时放行（noop, true）。
//
// 释放一律使用与调用方无关的后台上下文：请求被取消时若沿用请求 ctx，
// DEL 会失败并把锁留到 TTL 过期，后续重试会被误判为「处理中」。
func acquireRedisLock(ctx context.Context, key string, ttl time.Duration) (func(), bool) {
	noop := func() {}
	if !db.RedisReady() {
		return noop, true
	}
	ok, err := db.RDB.SetNX(ctx, key, "1", ttl).Result()
	if err != nil {
		return noop, true
	}
	if !ok {
		return nil, false
	}
	return func() {
		rctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = db.RDB.Del(rctx, key).Err()
	}, true
}

// lockTopup 下单并发保护：同一用户同时只允许一笔新单进入额度校验。
func lockTopup(ctx context.Context, userID uint64) (func(), bool) {
	return acquireRedisLock(ctx, fmt.Sprintf("topup:%d", userID), topupLockTTL)
}

// lockOrderPayCreate 是「同一订单向上游创建支付」的唯一锁。
//
// 为什么必须订单级且两处共用：placeOrder 持 lockTopup(user)、RetryPay 若另用
// 别的锁，同一 client_order_no 的并发请求（首个建单在途 + 重放触发 RetryPay）
// 就会同时调用 payment.Create，在上游留下同号重复订单。
func lockOrderPayCreate(ctx context.Context, orderID uint64) (func(), bool) {
	return acquireRedisLock(ctx, fmt.Sprintf("paycreate:%d", orderID), orderPayCreateLockTTL)
}

// clientIPOf 取请求来源 IP（写审计与风控用；为空时返回空串）。
func clientIPOf(ctx context.Context) string {
	if v, ok := ctx.Value(clientIPKey{}).(string); ok {
		return v
	}
	return ""
}

// clientIPKey 是 clientIPOf 的上下文键。
type clientIPKey struct{}

// WithClientIP 把来源 IP 放进上下文（由 controller 调用）。
func WithClientIP(ctx context.Context, ip string) context.Context {
	return context.WithValue(ctx, clientIPKey{}, ip)
}

// returnURLKey 是浏览器支付完成回跳基址的上下文键。
type returnURLKey struct{}

// WithReturnURL 把受信浏览器回跳基址放进上下文（由门户/Web 下单类 handler 调用）。
func WithReturnURL(ctx context.Context, url string) context.Context {
	return context.WithValue(ctx, returnURLKey{}, url)
}

// returnURLOf 取受信浏览器回跳基址；非浏览器/门户根路径场景返回空串。
func returnURLOf(ctx context.Context) string {
	if v, ok := ctx.Value(returnURLKey{}).(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

// 唯一约束冲突的判据只有 pkg/pgerr 一份（见该包注释：三种呈现必须一起认）。

// containsString 判断切片是否包含给定值。
func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// balanceLimit 返回全局余额上限（微）。0 表示不限。
func balanceLimit() int64 { return configAmount("balance_limit", 0) }

// balanceLimitByID 按 userID 查「生效的余额上限」（微，0 = 不限）。
//
// 查不到用户或用户级未设置时回落全局；查询失败也回落全局而不是报错 ——
// 上限是「防超发」的兜底，不是主流程，DB 抖动时宁可按全局值放行也不能挡掉一笔
// 已经付了钱的入账（否则钱收了、钱不到账）。
func (s *Service) balanceLimitByID(ctx context.Context, tx *gorm.DB, userID uint64) int64 {
	var u model.User
	if err := tx.WithContext(ctx).Select("balance_limit").First(&u, userID).Error; err != nil {
		return balanceLimit()
	}
	return conf.BalanceLimitFor(u.BalanceLimit)
}

// minTopup 返回最低充值金额（微）。
func minTopup() int64 { return configAmount("min_topup", money.Scale) }

func customTopupEnabled() bool { return configBool("custom_topup_enabled", false) }

// siteURLs 返回「机器面基址」与「浏览器面站点地址」。
//
// 两者的分工不可互换：回调/产物只能落在 API 地址上（那条域名才把
// /api/pay 与 /f 转发到后端），而支付完成后的跳回是浏览器行为，用站点地址。
func siteURLs() (api, site string) {
	s := sitecfg.Load()
	return s.PrimaryBase(), s.SiteURL
}

// configAmount 读取金额类配置（微）。0 是合法值（= 不限），因此不能像
// configInt 那样把 0 当「没配」回落默认值。
func configAmount(key string, def int64) int64 {
	raw, ok := conf.System().Get(key)
	if !ok {
		return def
	}
	var v int64
	if err := json.Unmarshal(raw, &v); err != nil || v < 0 {
		return def
	}
	return v
}

func configBool(key string, def bool) bool {
	raw, ok := conf.System().Get(key)
	if !ok {
		return def
	}
	var v bool
	if err := json.Unmarshal(raw, &v); err != nil {
		return def
	}
	return v
}
