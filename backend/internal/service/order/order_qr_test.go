package order

import (
	"context"
	"sync"
	"testing"

	"gorm.io/gorm"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
)

// TestQRCodeForCachesPayloadAndServesFromCache 守二维码载荷缓存：
// 首次解析后写入 orders.qr_payload，后续即使 qr_ref 已不可解析也直接命中缓存。
func TestQRCodeForCachesPayloadAndServesFromCache(t *testing.T) {
	gdb := withTestDB(t)
	ctx := context.Background()
	setupWalletConfig(t)
	u := seedUser(t, gdb, 0)
	o := seedClientOrder(t, gdb, u.ID, "qr-cache-1", "pending", "")
	if err := gdb.Model(&model.Order{}).Where("id = ?", o.ID).Updates(map[string]any{
		"pay_protocol": "wxpay",
		"qr_ref":       "weixin://wxpay/bizpayurl?pr=cache123",
	}).Error; err != nil {
		t.Fatalf("设置二维码字段失败: %v", err)
	}
	svc := New(gdb)
	p, left, err := svc.QRCodeFor(ctx, u.ID, 0, o.ID)
	if err != nil {
		t.Fatalf("首次取码失败: %v", err)
	}
	if p.Mode != "content" || p.Content != "weixin://wxpay/bizpayurl?pr=cache123" || left <= 0 {
		t.Fatalf("首次取码结果异常: %+v left=%d", p, left)
	}
	var stored model.Order
	if err := gdb.Select("qr_payload").First(&stored, o.ID).Error; err != nil {
		t.Fatalf("读取缓存失败: %v", err)
	}
	if len(stored.QRPayload) == 0 || string(stored.QRPayload) == "null" {
		t.Fatalf("首次解析后应写入 qr_payload，实际 %q", string(stored.QRPayload))
	}
	// 改成不可解析的地址：若第二次仍解析上游会返回 410/503；命中缓存则返回原内容。
	if err := gdb.Model(&model.Order{}).Where("id = ?", o.ID).Updates(map[string]any{
		"pay_protocol": "xunhupay",
		"qr_ref":       "http://127.0.0.1:9/qrcode",
	}).Error; err != nil {
		t.Fatalf("更新字段失败: %v", err)
	}
	p2, _, err := svc.QRCodeFor(ctx, u.ID, 0, o.ID)
	if err != nil {
		t.Fatalf("二次取码应命中缓存而非重新解析: %v", err)
	}
	if p2.Content != "weixin://wxpay/bizpayurl?pr=cache123" {
		t.Fatalf("命中缓存应返回原内容，实际 %+v", p2)
	}
}

// TestQRCodeForBlockedURLIs410AndNotCached 守地址非法映射 410 且失败不写缓存。
func TestQRCodeForBlockedURLIs410AndNotCached(t *testing.T) {
	gdb := withTestDB(t)
	ctx := context.Background()
	u := seedUser(t, gdb, 0)
	o := seedClientOrder(t, gdb, u.ID, "qr-blocked-1", "pending", "")
	if err := gdb.Model(&model.Order{}).Where("id = ?", o.ID).Updates(map[string]any{
		"pay_protocol": "xunhupay",
		"qr_ref":       "http://127.0.0.1:9/qrcode",
	}).Error; err != nil {
		t.Fatalf("设置二维码字段失败: %v", err)
	}
	svc := New(gdb)
	_, _, err := svc.QRCodeFor(ctx, u.ID, 0, o.ID)
	if !isErr(err, errs.PayQRUnavailable) {
		t.Fatalf("非法地址应映射 410 pay_qr_unavailable，实际 %v", err)
	}
	var got model.Order
	if err := gdb.Select("qr_payload").First(&got, o.ID).Error; err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	if len(got.QRPayload) != 0 && string(got.QRPayload) != "null" {
		t.Fatalf("解析失败不得写缓存，实际 %q", string(got.QRPayload))
	}
}

// TestQRCodeForConcurrentRequestsAreConsistent 守并发取码结果一致且只落一份缓存。
func TestQRCodeForConcurrentRequestsAreConsistent(t *testing.T) {
	gdb := withTestDB(t)
	ctx := context.Background()
	u := seedUser(t, gdb, 0)
	o := seedClientOrder(t, gdb, u.ID, "qr-conc-1", "pending", "")
	if err := gdb.Model(&model.Order{}).Where("id = ?", o.ID).Updates(map[string]any{
		"pay_protocol": "wxpay",
		"qr_ref":       "weixin://wxpay/bizpayurl?pr=conc123",
	}).Error; err != nil {
		t.Fatalf("设置字段失败: %v", err)
	}
	svc := New(gdb)
	const n = 8
	var wg sync.WaitGroup
	errsCh := make(chan error, n)
	contents := make(chan string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, _, err := svc.QRCodeFor(ctx, u.ID, 0, o.ID)
			if err != nil {
				errsCh <- err
				return
			}
			contents <- p.Content
		}()
	}
	wg.Wait()
	close(errsCh)
	close(contents)
	for err := range errsCh {
		t.Fatalf("并发取码不应失败: %v", err)
	}
	count := 0
	for c := range contents {
		count++
		if c != "weixin://wxpay/bizpayurl?pr=conc123" {
			t.Fatalf("并发返回内容不一致: %q", c)
		}
	}
	if count != n {
		t.Fatalf("成功数应为 %d，实际 %d", n, count)
	}
	var rows int64
	if err := gdb.Model(&model.Order{}).Where("id = ? AND qr_payload IS NOT NULL", o.ID).Count(&rows).Error; err != nil {
		t.Fatalf("统计缓存失败: %v", err)
	}
	if rows != 1 {
		t.Fatalf("缓存应落库，实际 %d", rows)
	}
}

// TestCreateForClientReplaysBeforeQuotaCheck 守入口幂等重放先于额度/锁校验：
// 原单已把在途额度占满时，同号重发必须返回原单而不是 BalanceLimitExceeded。
func TestCreateForClientReplaysBeforeQuotaCheck(t *testing.T) {
	gdb := withTestDB(t)
	ctx := context.Background()
	setupWalletConfig(t)
	u := seedUser(t, gdb, 0)
	if err := gdb.Model(&model.User{}).Where("id = ?", u.ID).
		Update("balance_limit", 10_000_000).Error; err != nil {
		t.Fatalf("设置上限失败: %v", err)
	}
	o := seedClientOrder(t, gdb, u.ID, "idem-quota-1", "pending", "https://pay.example.com/cashier/1")
	if err := gdb.Model(&model.Order{}).Where("id = ?", o.ID).
		Update("credited", int64(10_000_000)).Error; err != nil {
		t.Fatalf("设置到账额失败: %v", err)
	}
	// 同号重发：原单已占满额度，若走正常下单会在额度闸被拒；入口回放必须直接命中原单。
	res, err := New(gdb).CreateForClient(ctx, CreateInput{
		UserID: u.ID, Amount: 10_000_000, ChannelID: "epay", Method: "微信支付",
		ClientOrderNo: "idem-quota-1",
	})
	if err != nil {
		t.Fatalf("同号重放应命中入口回放，实际报错: %v", err)
	}
	if res.ID != o.ID {
		t.Fatalf("应返回原单 id=%d，实际 %d", o.ID, res.ID)
	}
	if res.PayURL != "https://pay.example.com/cashier/1" {
		t.Fatalf("应带回原支付信息，实际 %+v", res)
	}
}

// TestCreateForClientReplayFailedOrderExposesFlags 守重放失败单的脱敏布尔字段：
// 内部保留 pay_error，用户端投影只给 pay_failed/pay_retryable，不含原始错误文本。
func TestCreateForClientReplayFailedOrderExposesFlags(t *testing.T) {
	gdb := withTestDB(t)
	ctx := context.Background()
	setupWalletConfig(t)
	u := seedUser(t, gdb, 0)
	o := seedClientOrder(t, gdb, u.ID, "idem-failed-1", "pending", "")
	if err := gdb.Model(&model.Order{}).Where("id = ?", o.ID).Updates(map[string]any{
		"pay_attempts": maxPayAttempts,
		"pay_error":    "支付网关请求失败: secret-merchant-detail",
	}).Error; err != nil {
		t.Fatalf("设置失败态失败: %v", err)
	}
	res, err := New(gdb).CreateForClient(ctx, CreateInput{
		UserID: u.ID, Amount: 10_000_000, ChannelID: "epay", Method: "微信支付",
		ClientOrderNo: "idem-failed-1",
	})
	if err != nil {
		t.Fatalf("重放失败单仍应返回 200 语义结果（保持既有契约）: %v", err)
	}
	if res.ID != o.ID || res.PayError == "" {
		t.Fatalf("应返回原单并带内部 pay_error: %+v", res)
	}
	if res.PayRetryable {
		t.Fatalf("尝试次数耗尽时 pay_retryable 必须为 false: %+v", res)
	}
	portal := PortalCreateResultOf(res)
	if !portal.PayFailed || portal.PayRetryable {
		t.Fatalf("用户端投影应为 pay_failed=true/pay_retryable=false: %+v", portal)
	}
}

// TestFailedPendingOrderDoesNotOccupyQuota 守已失败单不占在途额度（只排除 pay_error 非空）。
func TestFailedPendingOrderDoesNotOccupyQuota(t *testing.T) {
	gdb := withTestDB(t)
	ctx := context.Background()
	setupWalletConfig(t)
	setCfg("custom_topup_enabled", true)
	const unit = int64(1_000_000)
	const capLimit = 100 * unit
	u := seedUser(t, gdb, 0)
	if err := gdb.Model(&model.User{}).Where("id = ?", u.ID).
		Update("balance_limit", capLimit).Error; err != nil {
		t.Fatalf("设置上限失败: %v", err)
	}
	failed := &model.Order{
		UserID: u.ID, OutTradeNo: "LDFAILED1", AmountCent: 8000, Credited: 80 * unit,
		Status: "pending", PayChannelID: "epay", PayProtocol: "epay",
		PayError: "支付网关请求失败: timeout",
	}
	if err := gdb.Create(failed).Error; err != nil {
		t.Fatalf("造失败单失败: %v", err)
	}
	svc := New(gdb)
	res, err := svc.Create(ctx, CreateInput{
		UserID: u.ID, Amount: 30 * unit, ChannelID: "epay", Method: "微信支付",
	})
	if err != nil {
		t.Fatalf("失败单不应占用在途额度，新下单应放行，实际: %v", err)
	}
	if res == nil || res.PayURL == "" {
		t.Fatalf("epay 下单应返回支付地址: %+v", res)
	}
}

// TestConcurrentCreateForClientSameNumberSingleOrder 守同号并发重试最终只有一张订单。
func TestConcurrentCreateForClientSameNumberSingleOrder(t *testing.T) {
	gdb := withTestDB(t)
	ctx := context.Background()
	setupWalletConfig(t)
	setCfg("custom_topup_enabled", true)
	u := seedUser(t, gdb, 0)
	svc := New(gdb)
	const n = 4
	var wg sync.WaitGroup
	ids := make(chan uint64, n)
	errsCh := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := svc.CreateForClient(ctx, CreateInput{
				UserID: u.ID, Amount: 10 * 1_000_000, ChannelID: "epay", Method: "微信支付",
				ClientOrderNo: "idem-conc-1",
			})
			if err != nil {
				errsCh <- err
				return
			}
			ids <- res.ID
		}()
	}
	wg.Wait()
	close(ids)
	close(errsCh)
	for err := range errsCh {
		t.Fatalf("同号并发重试不应失败: %v", err)
	}
	var first uint64
	for id := range ids {
		if first == 0 {
			first = id
		} else if id != first {
			t.Fatalf("同号并发应返回同一订单，出现 %d 与 %d", first, id)
		}
	}
	var count int64
	if err := gdb.Model(&model.Order{}).
		Where("user_id = ? AND client_order_no = ?", u.ID, "idem-conc-1").
		Count(&count).Error; err != nil {
		t.Fatalf("统计订单失败: %v", err)
	}
	if count != 1 {
		t.Fatalf("同号并发只能建一张订单，实际 %d", count)
	}
}

var _ = gorm.ErrRecordNotFound
