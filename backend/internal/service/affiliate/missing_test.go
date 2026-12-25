package affiliate

import (
	"context"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"lingdong-api/internal/model"
)

var bfTestSeq atomic.Int64

func mkBackfillOrder(t *testing.T, gdb *gorm.DB, userID uint64, amountCent int64, withTxn bool) model.Order {
	t.Helper()
	ord := model.Order{
		UserID: userID, OutTradeNo: "BF" + strconv.FormatInt(time.Now().UnixNano(), 36) + "-" + strconv.FormatInt(bfTestSeq.Add(1), 10),
		AmountCent: amountCent, Credited: amountCent * 10_000, Currency: "CNY", Status: model.OrderPaid,
	}
	if err := gdb.Create(&ord).Error; err != nil {
		t.Fatalf("建补发测试订单失败: %v", err)
	}
	if withTxn {
		if err := gdb.Create(&model.Transaction{UserID: userID, Type: model.TxnRecharge,
			Amount: amountCent * 10_000, RefType: "order", RefID: strconv.FormatUint(ord.ID, 10)}).Error; err != nil {
			t.Fatalf("建补发测试流水失败: %v", err)
		}
	}
	return ord
}

func TestBackfillMissingUsesSharedEligibility(t *testing.T) {
	gdb := withTestDB(t)
	migrateAffTables(t, gdb)
	setAff(t, baseCfg())
	ctx := context.Background()
	s := New(gdb)
	since := time.Now().Add(-time.Hour)

	inv := seedUser(t, gdb)
	inviteeA := invite(t, gdb, inv)
	ordA := mkBackfillOrder(t, gdb, inviteeA.ID, 10_000, true) // 真缺口：应补发

	noInv := seedUser(t, gdb)
	mkBackfillOrder(t, gdb, noInv.ID, 10_000, true) // 无邀请人：不扫入 Scanned

	maxed := invite(t, gdb, inv)
	for i := 0; i < 3; i++ {
		oidOrd := mkBackfillOrder(t, gdb, maxed.ID, 10_000, true)
		reward(t, gdb, maxed.ID, oidOrd.ID, 10_000)
	}
	mkBackfillOrder(t, gdb, maxed.ID, 10_000, true) // 第 4 笔复购：正常不发，不扫入

	mkBackfillOrder(t, gdb, inviteeA.ID, 0, true)       // 0 元单：不扫入
	mkBackfillOrder(t, gdb, inviteeA.ID, 10_000, false) // 未入账：不扫入

	dryRep, err := s.BackfillMissing(ctx, since, 500, true)
	if err != nil {
		t.Fatalf("dryRun 补发失败: %v", err)
	}
	if dryRep.Scanned != 1 || dryRep.Rewarded != 0 || dryRep.Skipped != 0 {
		t.Fatalf("dryRun 应只扫到 1 笔真缺口，实际 %+v", dryRep)
	}
	if n := countRewards(t, gdb, "order_id = ?", ordA.ID); n != 0 {
		t.Fatalf("dryRun 不得写入返利行，实际 %d 行", n)
	}

	rep, err := s.BackfillMissing(ctx, since, 500, false)
	if err != nil {
		t.Fatalf("正式补发失败: %v", err)
	}
	if rep.Scanned != 1 || rep.Rewarded != 1 || rep.Skipped != 0 {
		t.Fatalf("正式补发应补到 1 笔真缺口，实际 %+v", rep)
	}
	if n := countRewards(t, gdb, "order_id = ?", ordA.ID); n != 2 {
		t.Fatalf("100 元单应落邀请人/被邀请人两行返利，实际 %d 行", n)
	}

	// 收敛后再次试算与执行都应为 0（幂等）。
	again, err := s.BackfillMissing(ctx, since, 500, false)
	if err != nil || again.Scanned != 0 || again.Rewarded != 0 {
		t.Fatalf("已补齐后不应重复扫描补发: %+v err=%v", again, err)
	}

	// 新增一笔真缺口后关闭返利开关：无论试算还是执行都返回全 0 且不落行。
	ordC := mkBackfillOrder(t, gdb, inviteeA.ID, 10_000, true)
	off := baseCfg()
	off.Settings.Enabled = false
	setAff(t, off)
	offDry, err := s.BackfillMissing(ctx, since, 500, true)
	if err != nil || offDry != (BackfillResult{}) {
		t.Fatalf("关闭返利时 dryRun 应全 0: %+v err=%v", offDry, err)
	}
	offRun, err := s.BackfillMissing(ctx, since, 500, false)
	if err != nil || offRun != (BackfillResult{}) {
		t.Fatalf("关闭返利时正式补发应全 0: %+v err=%v", offRun, err)
	}
	if n := countRewards(t, gdb, "order_id = ?", ordC.ID); n != 0 {
		t.Fatalf("关闭返利期间不得补发行，实际 %d 行", n)
	}
}
