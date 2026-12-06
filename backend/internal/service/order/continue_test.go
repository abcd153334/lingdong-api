package order

import (
	"context"
	"testing"
	"time"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
)

// TestContinuePackageIgnoresCustomTopupSwitch 套餐续付只受套餐可用性约束，
// 不应被“自定义充值开关”误拦；自定义续付仍必须受该开关约束。
func TestContinuePackageIgnoresCustomTopupSwitch(t *testing.T) {
	gdb := withTestDB(t)
	ctx := context.Background()
	setupXunhuChannel()
	setCfg("site", map[string]any{
		"api_base_urls": []string{"https://api.example.com"},
		"site_url":      "https://example.com",
	})
	setCfg("custom_topup_enabled", false)

	u := seedUser(t, gdb, 0)
	pkg := model.Package{Name: "套餐续付", PriceCent: 1000, Bonus: 0}
	if err := gdb.Create(&pkg).Error; err != nil {
		t.Fatalf("造套餐失败: %v", err)
	}
	exp := time.Now().Add(-time.Hour)
	pkgOrder := model.Order{
		UserID: u.ID, OutTradeNo: "LDEXPPKG" + time.Now().Format("150405.000000"),
		AmountCent: 1000, Credited: 10_000_000, Status: model.OrderExpired,
		PackageID: pkg.ID, PayChannelID: "xunhupay", PayProtocol: "xunhupay", ExpireAt: &exp,
	}
	if err := gdb.Create(&pkgOrder).Error; err != nil {
		t.Fatalf("造套餐过期单失败: %v", err)
	}
	if _, err := New(gdb).Continue(ctx, u.ID, pkgOrder.ID); isErr(err, errs.CustomTopupDisabled) {
		t.Fatal("套餐续付不应被 custom_topup_enabled 拦截")
	}

	customOrder := model.Order{
		UserID: u.ID, OutTradeNo: "LDEXPCUSTOM" + time.Now().Format("150405.000000"),
		AmountCent: 1000, Credited: 10_000_000, Status: model.OrderExpired,
		PayChannelID: "xunhupay", PayProtocol: "xunhupay", ExpireAt: &exp,
	}
	if err := gdb.Create(&customOrder).Error; err != nil {
		t.Fatalf("造自定义过期单失败: %v", err)
	}
	if _, err := New(gdb).Continue(ctx, u.ID, customOrder.ID); !isErr(err, errs.CustomTopupDisabled) {
		t.Fatalf("自定义续付应被 custom_topup_enabled 拦截，实际 %v", err)
	}
}
