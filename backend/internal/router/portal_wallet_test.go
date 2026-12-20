package router_test

// 本文件守「门户（Cookie + CSRF）面补齐的四条端点」：
//
//	POST /api/portal/orders      下单（client_order_no 幂等 + 响应含 status）
//	GET  /api/portal/orders/:id  订单详情（轮询支付结果）
//	GET  /api/portal/redeems     我的兑换记录
//	GET  /api/portal/apps        我已接入的应用（托管密钥元数据）
//
// 四条与 `/api/user/*` 是**同一个 handler**，差别只有凭证面：浏览器手里只有
// httpOnly 会话 Cookie，打 `/api/user/*`（只认 Bearer、刻意不读 Cookie）必然 401，
// 而 401 在前端的语义是「会话失效」，一次读接口失败就会被放大成「登录后立刻退出」。
// 这里锁的是门户这一侧的接线：Cookie 会话可达、缺 CSRF 的写请求被拒、匿名 401、
// 以及跨用户数据不可读。

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/router"
	"lingdong-api/internal/service/payment"
	"lingdong-api/internal/service/session"
)

// portalWalletCfg 写入一份能真正下单的配置：一个启用的易支付渠道（零网络依赖）、
// 站点地址（支付回调地址的来源）与打开的自定义金额。
//
// conf.System() 是进程级单例：用例结束必须整体还原，否则同包其它用例会随机红。
func portalWalletCfg(t *testing.T) {
	t.Helper()
	prev := conf.System().All()
	t.Cleanup(func() { conf.System().Reload(prev) })
	raw := func(v any) json.RawMessage { b, _ := json.Marshal(v); return b }
	conf.System().SetMany(map[string]json.RawMessage{
		"pay_channels": raw([]payment.Channel{{
			ID: "epay", Name: "易支付", Protocol: "epay", Enabled: true,
			Methods: []string{"wechat"},
			Params:  payment.ChannelParams{PayAddress: "https://pay.example.com", PID: "1001", Key: "secret"},
		}}),
		"site": raw(map[string]any{
			"api_base_urls": []string{"https://api.example.com"},
			"site_url":      "https://www.example.com",
		}),
		"custom_topup_enabled": raw(true),
	})
}

// portalWalletEngine 准备门户钱包用例的引擎：DB/Redis/验证码/支付配置就位，
// 并补迁兑换码表（认证链路的脚手架里没有它）。
func portalWalletEngine(t *testing.T) *gin.Engine {
	t.Helper()
	// 托管密钥明文要 AES-GCM 加密落库（key_cipher），少了这个密钥签发直接 500。
	t.Setenv("APP_ENCRYPTION_KEY", "0123456789abcdef0123456789abcdef")
	authFlowDB(t)
	authFlowRedis(t)
	setupTestCaptcha(t) // 内含 LD_APP_ENV / LD_CAPTCHA_TEST_CODE + conf.Load()
	portalWalletCfg(t)
	gin.SetMode(gin.TestMode)
	r := router.New()
	if err := db.DB.AutoMigrate(&model.RedeemCode{}); err != nil {
		t.Fatalf("迁移兑换码表失败: %v", err)
	}
	return r
}

// portalLogin 走门户注册 + 登录，返回会话 Cookie 与 CSRF 票（浏览器唯一的凭证形态）。
func portalLogin(t *testing.T, r *gin.Engine, name string) (sess, csrf *http.Cookie) {
	t.Helper()
	seedUser(t, r, name, true)
	login := postJSON(t, r, "/api/portal/auth/login", map[string]any{
		"account": name, "password": portalTestPassword,
	}, nil, "")
	if login.Code != http.StatusOK {
		t.Fatalf("%s 登录失败：%d %s", name, login.Code, login.Body.String())
	}
	sess = cookieOf(login, session.CookieName)
	csrf = cookieOf(login, session.CSRFCookieName)
	if sess == nil || csrf == nil {
		t.Fatalf("%s 登录必须同时种会话票与 CSRF 票", name)
	}
	return sess, csrf
}

// TestPortalWalletCookieFace 覆盖四条端点在 Cookie 会话下的可达性与写面防护。
func TestPortalWalletCookieFace(t *testing.T) {
	r := portalWalletEngine(t)
	sess, csrf := portalLogin(t, r, "wallet_face")
	cookies := []*http.Cookie{sess, csrf}

	// ① 下单：Cookie + CSRF → 200，响应必须带 status（幂等重放要靠它回答
	//    「上次那笔现在什么状态」）与订单 id。
	rec := postJSON(t, r, "/api/portal/orders", map[string]any{
		"amount": "10", "method": "wechat", "client_order_no": "portal-face-1",
	}, cookies, csrf.Value)
	if rec.Code != http.StatusOK {
		t.Fatalf("门户下单应 200，实际 %d %s", rec.Code, rec.Body.String())
	}
	created := dataOf(t, rec)
	if s, _ := created["status"].(string); s == "" {
		t.Fatalf("下单响应必须带 status: %s", rec.Body.String())
	}
	orderID, _ := created["id"].(float64)
	if orderID == 0 {
		t.Fatalf("下单响应必须带订单 id: %s", rec.Body.String())
	}

	// ② 缺 CSRF 的写请求 → 403（组级 CSRF 生效，而不是逐个端点补）。
	noCSRF := postJSON(t, r, "/api/portal/orders", map[string]any{
		"amount": "10", "method": "wechat", "client_order_no": "portal-face-2",
	}, []*http.Cookie{sess}, "")
	if noCSRF.Code != http.StatusForbidden {
		t.Fatalf("缺 CSRF 的写请求必须 403，实际 %d %s", noCSRF.Code, noCSRF.Body.String())
	}
	if code := decodeEnv(t, noCSRF).ErrorCode; code != "csrf_rejected" {
		t.Fatalf("错误码应为 csrf_rejected，实际 %q", code)
	}

	// ③ 未登录 → 401（鉴权在 CSRF 之前，不是 403）。
	anon := postJSON(t, r, "/api/portal/orders", map[string]any{
		"amount": "10", "method": "wechat",
	}, nil, "")
	if anon.Code != http.StatusUnauthorized {
		t.Fatalf("匿名下单必须 401，实际 %d %s", anon.Code, anon.Body.String())
	}

	// ④ 订单详情 → 200，且是刚才那一单。
	detail := adminGET(t, r, "/api/portal/orders/"+strconv.FormatUint(uint64(orderID), 10), sess)
	if detail.Code != http.StatusOK {
		t.Fatalf("订单详情应 200，实际 %d %s", detail.Code, detail.Body.String())
	}
	if id, _ := dataOf(t, detail)["id"].(float64); id != orderID {
		t.Fatalf("详情应回同一张单: %s", detail.Body.String())
	}

	// ⑤ 兑换记录 → 200；无记录时 items 必须是空数组（null 会让前端 forEach 直接炸）。
	redeems := adminGET(t, r, "/api/portal/redeems", sess)
	if redeems.Code != http.StatusOK {
		t.Fatalf("兑换记录应 200，实际 %d %s", redeems.Code, redeems.Body.String())
	}
	if items, ok := dataOf(t, redeems)["items"].([]any); !ok || len(items) != 0 {
		t.Fatalf("无兑换记录时 items 应为空数组: %s", redeems.Body.String())
	}

	// ⑥ 应用清单 → 200，且只返回本人已持有托管密钥的应用（平台拓扑不外泄）。
	app := seedApp(t, "portal-face-app")
	issue := postJSON(t, r, "/api/portal/apps/"+app.Slug+"/hosted-key", map[string]any{}, cookies, csrf.Value)
	if issue.Code != http.StatusOK {
		t.Fatalf("门户签发托管密钥应 200，实际 %d %s", issue.Code, issue.Body.String())
	}
	apps := adminGET(t, r, "/api/portal/apps", sess)
	if apps.Code != http.StatusOK {
		t.Fatalf("应用清单应 200，实际 %d %s", apps.Code, apps.Body.String())
	}
	items, _ := dataOf(t, apps)["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("应只有 1 个已接入应用，实际 %d: %s", len(items), apps.Body.String())
	}
	if row, _ := items[0].(map[string]any); row["slug"] != app.Slug {
		t.Fatalf("slug 应为 %q，实际 %v", app.Slug, row["slug"])
	}
}

// TestPortalWalletCrossUserIsolation 断言门户面不因为「换了凭证面」而丢掉归属校验：
// 别人的订单读不到（404，不给订单号枚举留口子），别人的兑换记录不在列表里。
func TestPortalWalletCrossUserIsolation(t *testing.T) {
	r := portalWalletEngine(t)
	sessA, _ := portalLogin(t, r, "wallet_owner_a")
	portalLogin(t, r, "wallet_owner_b")

	var userB model.User
	if err := db.DB.Where("username = ?", "wallet_owner_b").First(&userB).Error; err != nil {
		t.Fatalf("读取 B 用户失败: %v", err)
	}

	now := time.Now()
	orderB := model.Order{
		UserID: userB.ID, OutTradeNo: "PORTAL-B-1", AmountCent: 100,
		Currency: "CNY", Status: model.OrderPending, CreatedAt: now,
	}
	if err := db.DB.Create(&orderB).Error; err != nil {
		t.Fatalf("插入 B 的订单失败: %v", err)
	}
	usedBy := userB.ID
	codeB := model.RedeemCode{
		Code: "LD-PORTALB0000000000000001", Amount: 1000, Batch: "b",
		UsedBy: &usedBy, UsedAt: &now, CreatedAt: now, UpdatedAt: now,
	}
	if err := db.DB.Create(&codeB).Error; err != nil {
		t.Fatalf("插入 B 的兑换记录失败: %v", err)
	}

	// ① 订单详情：不是本人订单一律 404（与「不存在」同码）。
	rec := adminGET(t, r, "/api/portal/orders/"+strconv.FormatUint(orderB.ID, 10), sessA)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("读别人的订单必须 404，实际 %d %s", rec.Code, rec.Body.String())
	}
	if code := decodeEnv(t, rec).ErrorCode; code != "order_not_found" {
		t.Fatalf("错误码应为 order_not_found，实际 %q", code)
	}

	// ② 兑换记录：只看得到自己的（A 一条都没有）。
	redeems := adminGET(t, r, "/api/portal/redeems", sessA)
	if redeems.Code != http.StatusOK {
		t.Fatalf("兑换记录应 200，实际 %d %s", redeems.Code, redeems.Body.String())
	}
	if total, _ := dataOf(t, redeems)["total"].(float64); total != 0 {
		t.Fatalf("不得看到别人的兑换记录: %s", redeems.Body.String())
	}
}
