package pricing

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	dbpkg "lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/testutil"
)

const pricingTestSchema = "ld_test_pricing_catalog"

func openPricingDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := testutil.DSN(t)
	silent := &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)}
	admin, err := gorm.Open(postgres.Open(dsn), silent)
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	if err := admin.Exec("CREATE SCHEMA IF NOT EXISTS " + pricingTestSchema).Error; err != nil {
		t.Fatalf("创建测试 schema 失败: %v", err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+pricingTestSchema), silent)
	if err != nil {
		t.Fatalf("连接测试 schema 失败: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + pricingTestSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	if err := gdb.AutoMigrate(&model.Channel{}, &model.Model{}, &model.ModelBinding{}, &model.Vendor{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	return gdb
}

func TestCatalogUsesEffectiveBillingForMedia(t *testing.T) {
	gdb := openPricingDB(t)
	prev := dbpkg.DB
	dbpkg.DB = gdb
	InvalidatePricingCache()
	t.Cleanup(func() {
		dbpkg.DB = prev
		InvalidatePricingCache()
	})

	tier := int64(1_000_000)
	id := fmt.Sprintf("pricing-effective-image-%d", time.Now().UnixNano())
	ch := model.Channel{Name: "pricing-effective-ch-" + id, AdapterID: "openai", Status: 1}
	ch.Keys = model.JSON(`[]`)
	ch.Groups = model.JSON(`["default"]`)
	if err := gdb.Create(&ch).Error; err != nil {
		t.Fatal(err)
	}
	m := model.Model{ID: id, DisplayName: id, Modality: "image", BillingMode: model.BillingModeTokens, Enabled: true}
	m.SpecPrices = model.SpecPrices{Kind: "per_image", TierPrice: map[string]int64{"1K": tier}}
	if err := gdb.Create(&m).Error; err != nil {
		t.Fatal(err)
	}
	if err := gdb.Create(&model.ModelBinding{ModelID: id, ChannelID: ch.ID, Enabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = gdb.Where("model_id = ?", id).Delete(&model.ModelBinding{}).Error
		_ = gdb.Where("id = ?", id).Delete(&model.Model{}).Error
		_ = gdb.Where("id = ?", ch.ID).Delete(&model.Channel{}).Error
	})

	snap, err := Get()
	if err != nil {
		t.Fatal(err)
	}
	var found *ModelItem
	for i := range snap.Models {
		if snap.Models[i].ID == id {
			found = &snap.Models[i]
			break
		}
	}
	if found == nil {
		t.Fatal("on-sale model missing")
	}
	if found.BillingMode != model.BillingModeSpec || found.SpecPrices.TierPrice["1K"] != tier {
		t.Fatalf("catalog did not apply effective spec: %+v", found)
	}
}
