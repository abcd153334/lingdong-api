package modelcfg

import (
	"errors"
	"testing"

	"lingdong-api/internal/model"
)

// TestSetEnabledAutoEnablesPresetBinding 锁住「显式启用内置模型 → 自动启用出厂绑定」。
//
// 背景：种子期为 C1 安全不打开认领渠道上的绑定；但运营点启用模型是明确放流意图。
// 若仍要求先去绑定抽屉勾选，就会反复报「已启用模型至少需要一条可用绑定」。
func TestSetEnabledAutoEnablesPresetBinding(t *testing.T) {
	gdb := withCfgDB(t)
	modelID := "m-preset"
	m := model.Model{
		ID: modelID, DisplayName: modelID, Vendor: "openai", Modality: "image",
		BillingMode: model.BillingModeSpec, SpecPrices: pricedImageSpec(),
		PresetGroup: "builtin.volcengine_ark", Enabled: false,
	}
	if err := gdb.Select("*").Create(&m).Error; err != nil {
		t.Fatalf("造内置模型失败: %v", err)
	}
	if err := gdb.Model(&model.Model{}).Where("id = ?", modelID).Update("enabled", false).Error; err != nil {
		t.Fatalf("置模型停用失败: %v", err)
	}
	ch := model.Channel{
		Name: "ark", AdapterID: "volcengine-ark", BaseURL: "https://ark.example.com",
		Keys: model.MustJSON([]string{"enc"}), Groups: model.MustJSON([]string{"default"}),
		Weight: 1, Priority: 1, Status: model.ChannelStatusEnabled,
		PresetGroup: "builtin.volcengine_ark",
	}
	if err := gdb.Select("*").Create(&ch).Error; err != nil {
		t.Fatalf("造渠道失败: %v", err)
	}
	if err := gdb.Model(&model.Channel{}).Where("id = ?", ch.ID).
		Update("status", model.ChannelStatusEnabled).Error; err != nil {
		t.Fatalf("置渠道启用失败: %v", err)
	}
	b := model.ModelBinding{ModelID: modelID, ChannelID: ch.ID, Weight: 1, Priority: 1, Enabled: false}
	if err := gdb.Select("*").Create(&b).Error; err != nil {
		t.Fatalf("造绑定失败: %v", err)
	}
	if err := gdb.Model(&model.ModelBinding{}).Where("id = ?", b.ID).Update("enabled", false).Error; err != nil {
		t.Fatalf("置绑定停用失败: %v", err)
	}

	if err := SetEnabledTx(gdb, modelID, true); err != nil {
		t.Fatalf("内置模型启用应自动打开出厂绑定，实际：%v", err)
	}
	var got model.ModelBinding
	if err := gdb.First(&got, "id = ?", b.ID).Error; err != nil {
		t.Fatalf("读绑定失败: %v", err)
	}
	if !got.Enabled {
		t.Fatal("启用模型后绑定仍为停用")
	}
	var mm model.Model
	if err := gdb.First(&mm, "id = ?", modelID).Error; err != nil || !mm.Enabled {
		t.Fatalf("模型应已启用：enabled=%v err=%v", mm.Enabled, err)
	}
}

func TestSetEnabledDoesNotAutoEnableOperatorModel(t *testing.T) {
	gdb := withCfgDB(t)
	modelID := "m-operator"
	m := model.Model{
		ID: modelID, DisplayName: modelID, Vendor: "openai", Modality: "image",
		BillingMode: model.BillingModeSpec, SpecPrices: pricedImageSpec(), Enabled: false,
	}
	if err := gdb.Select("*").Create(&m).Error; err != nil {
		t.Fatalf("造模型失败: %v", err)
	}
	if err := gdb.Model(&model.Model{}).Where("id = ?", modelID).Update("enabled", false).Error; err != nil {
		t.Fatalf("置模型停用失败: %v", err)
	}
	ch := model.Channel{
		Name: "c", AdapterID: "openai", BaseURL: "https://api.example.com",
		Keys: model.MustJSON([]string{"enc"}), Groups: model.MustJSON([]string{"default"}),
		Weight: 1, Priority: 1, Status: model.ChannelStatusEnabled,
	}
	if err := gdb.Select("*").Create(&ch).Error; err != nil {
		t.Fatalf("造渠道失败: %v", err)
	}
	if err := gdb.Model(&model.Channel{}).Where("id = ?", ch.ID).
		Update("status", model.ChannelStatusEnabled).Error; err != nil {
		t.Fatalf("置渠道启用失败: %v", err)
	}
	b := model.ModelBinding{ModelID: modelID, ChannelID: ch.ID, Weight: 1, Priority: 1, Enabled: false}
	if err := gdb.Select("*").Create(&b).Error; err != nil {
		t.Fatalf("造绑定失败: %v", err)
	}
	if err := gdb.Model(&model.ModelBinding{}).Where("id = ?", b.ID).Update("enabled", false).Error; err != nil {
		t.Fatalf("置绑定停用失败: %v", err)
	}

	if err := SetEnabledTx(gdb, modelID, true); !errors.Is(err, ErrNoUsableBinding) {
		t.Fatalf("运营自建模型不应被自动放流，期望 ErrNoUsableBinding，实际：%v", err)
	}
}

func TestSetEnabledPresetChannelDisabledStillFails(t *testing.T) {
	gdb := withCfgDB(t)
	modelID := "m-preset-off"
	m := model.Model{
		ID: modelID, DisplayName: modelID, Vendor: "openai", Modality: "image",
		BillingMode: model.BillingModeSpec, SpecPrices: pricedImageSpec(),
		PresetGroup: "builtin.volcengine_ark", Enabled: false,
	}
	if err := gdb.Select("*").Create(&m).Error; err != nil {
		t.Fatalf("造模型失败: %v", err)
	}
	if err := gdb.Model(&model.Model{}).Where("id = ?", modelID).Update("enabled", false).Error; err != nil {
		t.Fatalf("置模型停用失败: %v", err)
	}
	ch := model.Channel{
		Name: "ark-off", AdapterID: "volcengine-ark", BaseURL: "https://ark.example.com",
		Keys: model.MustJSON([]string{}), Groups: model.MustJSON([]string{"default"}),
		Weight: 1, Priority: 1, Status: model.ChannelStatusDisabled,
		PresetGroup: "builtin.volcengine_ark",
	}
	if err := gdb.Select("*").Create(&ch).Error; err != nil {
		t.Fatalf("造渠道失败: %v", err)
	}
	if err := gdb.Model(&model.Channel{}).Where("id = ?", ch.ID).
		Update("status", model.ChannelStatusDisabled).Error; err != nil {
		t.Fatalf("置渠道停用失败: %v", err)
	}
	b := model.ModelBinding{ModelID: modelID, ChannelID: ch.ID, Weight: 1, Priority: 1, Enabled: false}
	if err := gdb.Select("*").Create(&b).Error; err != nil {
		t.Fatalf("造绑定失败: %v", err)
	}
	if err := gdb.Model(&model.ModelBinding{}).Where("id = ?", b.ID).Update("enabled", false).Error; err != nil {
		t.Fatalf("置绑定停用失败: %v", err)
	}

	if err := SetEnabledTx(gdb, modelID, true); !errors.Is(err, ErrNoUsableBinding) {
		t.Fatalf("渠道停用时应保持不可启用，期望 ErrNoUsableBinding，实际：%v", err)
	}
}

// pricedImageSpec 给“启用预设绑定”用例一个价格完整的图片模型：
// 价格闸门先于绑定自动启用，未定价模型会在更早一步被拒。
func pricedImageSpec() model.SpecPrices {
	return model.SpecPrices{Kind: "per_image", TierPrice: map[string]int64{"1K": 9000}, MaxN: i64p(4)}
}
