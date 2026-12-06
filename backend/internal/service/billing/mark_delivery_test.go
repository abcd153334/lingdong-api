package billing

import (
	"context"
	"testing"

	"lingdong-api/internal/model"
)

func TestMarkDeliveryPersistsEvidenceWithoutTerminalState(t *testing.T) {
	gdb := withTestDB(t)
	u := model.Usage{UserID: 1, KeyID: 1, Status: model.UsageStatusPending, Charge: 0, Frozen: 100}
	if err := gdb.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	svc := New(gdb)
	if err := svc.MarkDelivery(context.Background(), u.ID, "upstream-1", "upstream", 200); err != nil {
		t.Fatal(err)
	}
	var got model.Usage
	if err := gdb.First(&got, u.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.UpstreamRequestID != "upstream-1" || got.Status != model.UsageStatusPending {
		t.Fatalf("evidence/status mismatch: %+v", got)
	}
	// 已终态不能被改写：避免回收/迟到结算互相覆盖。
	if err := gdb.Model(&model.Usage{}).Where("id = ?", u.ID).Update("status", model.UsageStatusSettled).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.MarkDelivery(context.Background(), u.ID, "late", "upstream", 200); err != nil {
		t.Fatal(err)
	}
	if err := gdb.First(&got, u.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.UpstreamRequestID != "upstream-1" {
		t.Fatalf("terminal row was mutated: %+v", got)
	}
}
