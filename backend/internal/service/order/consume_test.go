package order

import (
	"context"
	"strconv"
	"testing"
	"time"

	"lingdong-api/internal/model"
)

func TestConsumeTransactionsUsesUsageChargeAndFinalBalance(t *testing.T) {
	gdb := withTestDB(t)
	ctx := context.Background()
	u := model.User{Username: "consume-user", Balance: 100}
	if err := gdb.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	k := model.APIKey{UserID: u.ID, Name: "k", Status: 1}
	if err := gdb.Create(&k).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	usage := model.Usage{
		UserID: u.ID, KeyID: k.ID, Model: "m", Modality: "chat", Kind: "relay",
		Status: model.UsageStatusSettled, Charge: 40_000, Frozen: 50_000, CreatedAt: now,
	}
	if err := gdb.Create(&usage).Error; err != nil {
		t.Fatal(err)
	}
	// charge < frozen：settle 正行是最终余额快照。
	if err := gdb.Create(&model.Transaction{
		UserID: u.ID, Type: model.TxnFreeze, Amount: -50_000,
		BalanceAfter: 100, RefType: model.RefTypeUsage, RefID: strconv.FormatUint(usage.ID, 10),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := gdb.Create(&model.Transaction{
		UserID: u.ID, Type: model.TxnSettle, Amount: 10_000,
		BalanceAfter: 110_000, RefType: model.RefTypeUsage, RefID: strconv.FormatUint(usage.ID, 10),
	}).Error; err != nil {
		t.Fatal(err)
	}

	items, total, err := New(gdb).ConsumeTransactions(ctx, u.ID, 0, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(items) != 1 {
		t.Fatalf("total=%d len=%d", total, len(items))
	}
	got := items[0]
	if got.ID != usage.ID || got.Type != "consume" || got.Amount != -40_000 {
		t.Fatalf("unexpected row: %+v", got)
	}
	if got.BalanceAfter != 110_000 || got.Model != "m" {
		t.Fatalf("balance/model mismatch: %+v", got)
	}
}

func TestConsumeTransactionsExcludesZeroCharge(t *testing.T) {
	gdb := withTestDB(t)
	ctx := context.Background()
	u := model.User{Username: "consume-zero", Balance: 100}
	if err := gdb.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	k := model.APIKey{UserID: u.ID, Name: "k", Status: 1}
	if err := gdb.Create(&k).Error; err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{model.UsageStatusSettled, model.UsageStatusReleased, model.UsageStatusRejected} {
		if err := gdb.Create(&model.Usage{
			UserID: u.ID, KeyID: k.ID, Model: "m", Modality: "chat", Kind: "relay",
			Status: status, Charge: 0, Frozen: 0,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	items, total, err := New(gdb).ConsumeTransactions(ctx, u.ID, 0, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	if total != 0 || len(items) != 0 {
		t.Fatalf("zero/released/rejected must be excluded: total=%d %+v", total, items)
	}
}

func TestWalletTransactionsExcludesUsageRefs(t *testing.T) {
	gdb := withTestDB(t)
	ctx := context.Background()
	u := model.User{Username: "wallet-user", Balance: 100}
	if err := gdb.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	if err := gdb.Create(&model.Transaction{
		UserID: u.ID, Type: model.TxnRecharge, Amount: 100, BalanceAfter: 100,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := gdb.Create(&model.Transaction{
		UserID: u.ID, Type: model.TxnFreeze, Amount: -40, BalanceAfter: 60,
		RefType: model.RefTypeUsage, RefID: "1",
	}).Error; err != nil {
		t.Fatal(err)
	}
	items, total, err := New(gdb).WalletTransactions(ctx, u.ID, 0, "", 0, 20, "id DESC")
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(items) != 1 || items[0].Type != model.TxnRecharge {
		t.Fatalf("usage internal rows must be excluded: total=%d %+v", total, items)
	}
}
