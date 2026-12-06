package pricing

import (
	"fmt"
	"testing"
	"time"

	dbpkg "lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/testutil"
)

func TestCatalogUsesEffectiveBillingForMedia(t *testing.T) {
	gdb := testutil.Open(t)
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
