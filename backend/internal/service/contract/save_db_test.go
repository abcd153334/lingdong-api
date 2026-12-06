package contract

import (
	"errors"
	"testing"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/service/billing"
	"lingdong-api/internal/testutil"
)

// 覆盖 Save 的 version 乐观锁与 FactsOf 读取口；无 LD_TEST_DSN 时跳过。
func TestSaveVersionAndFactsDB(t *testing.T) {
	gdb := testutil.Open(t)
	if err := gdb.AutoMigrate(&model.Model{}, &model.ModelContract{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	prev := db.DB
	db.DB = gdb
	cleanup := func() {
		// Model 带软删除；必须 Unscoped，否则主键仍在，下一次 seed 会撞 models_pkey。
		gdb.Unscoped().Where("model_id = ?", "db-image").Delete(&model.ModelContract{})
		gdb.Unscoped().Where("id = ?", "db-image").Delete(&model.Model{})
	}
	cleanup()
	t.Cleanup(func() {
		db.DB = prev
		cleanup()
	})

	perImage := int64(100000)
	m := model.Model{
		ID: "db-image", DisplayName: "DB Image", Modality: "image",
		BillingMode: model.BillingModeSpec, Enabled: true,
	}
	m.SpecPrices = model.SpecPrices{
		Kind:      billing.SpecKindPerImage,
		TierPrice: map[string]int64{"1K": perImage},
	}
	if err := gdb.Create(&m).Error; err != nil {
		t.Fatalf("seed model: %v", err)
	}

	raw := []byte(`{
		"capability": "image",
		"capabilities": {"features": ["t2i"]},
		"params": [{"key":"prompt","label":"提示词","type":"string","control":"textarea","target":{"in":"body","name":"prompt"}}],
		"operations": [{"shape":"image.generate"}],
		"limits": {}
	}`)

	base := uint64(0)
	row, err := Save(gdb, "db-image", raw, 7, &base)
	if err != nil {
		t.Fatalf("首次保存失败: %v", err)
	}
	if row.Version != 1 || row.ContractHash == "" {
		t.Fatalf("保存结果错误: %+v", row)
	}

	stale := uint64(0)
	if _, err := Save(gdb, "db-image", raw, 7, &stale); err == nil {
		t.Fatal("陈旧 base_version 必须冲突")
	} else {
		var conflict *ErrVersionConflict
		if !errors.As(err, &conflict) {
			t.Fatalf("期望版本冲突，实际 %v", err)
		}
	}

	facts, err := FactsOf(gdb, "db-image")
	if err != nil {
		t.Fatalf("读取契约事实失败: %v", err)
	}
	if facts.Capability != "image" || len(facts.Features) != 1 || facts.Features[0] != "t2i" {
		t.Fatalf("契约事实错误: %+v", facts)
	}
	if len(facts.Operations) != 1 || facts.Operations[0] != "image.generate" {
		t.Fatalf("operations 错误: %+v", facts.Operations)
	}
}
