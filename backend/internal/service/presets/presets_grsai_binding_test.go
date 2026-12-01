package presets

import (
	"testing"

	"lingdong-api/internal/model"
	"lingdong-api/internal/service/modelcfg"
	// 绑定校验按 adapter_id 查能力矩阵：不注册内置适配器，任何绑定都会被判"不支持"。
	_ "lingdong-api/internal/relay/adapters"
)

// TestGrsaiModelsAcceptBinding 用出厂定义驱动，把本组模型逐个绑到本组渠道。
//
// 这是运营在管理台的真实动作（模型行的「绑定设置」→ 保存）。它比单模型用例更有价值：
// 出厂清单里任何一个模型的端点声明与适配器能力对不上、或模型缺端点，这里都会红。
// 不写死模型名单，以后加模型自动纳入。
func TestGrsaiModelsAcceptBinding(t *testing.T) {
	gdb := withPresetDB(t)
	enablePresets(t)
	if err := Seed(gdb); err != nil {
		t.Fatalf("Seed 失败: %v", err)
	}

	var g presetGroup
	for _, x := range presetGroups() {
		if x.Channel.AdapterID == "grsai" {
			g = x
			break
		}
	}
	if g.MarkerKey == "" {
		t.Fatal("没有找到 grsai 出厂组")
	}

	var ch model.Channel
	if err := gdb.Where("preset_group = ?", g.RowGroup()).Take(&ch).Error; err != nil {
		t.Fatalf("本组渠道应已创建: %v", err)
	}

	for _, m := range g.Models {
		var row model.Model
		if err := gdb.Where("id = ?", m.ID).Take(&row).Error; err != nil {
			t.Fatalf("模型 %s 应已创建: %v", m.ID, err)
		}
		// 绑定面板的提交：上游名留空（= 同名）、启用（整组写入口 ApplyBindingsTx）。
		if _, _, err := modelcfg.ApplyBindingsTx(gdb, &row, row.Version, []modelcfg.Binding{
			{ChannelID: ch.ID, Weight: 10, Priority: 1, Enabled: true},
		}); err != nil {
			t.Fatalf("模型 %s 绑定到本渠道失败：%v", m.ID, err)
		}
		var b model.ModelBinding
		if err := gdb.Where("model_id = ? AND channel_id = ?", m.ID, ch.ID).
			Take(&b).Error; err != nil {
			t.Fatalf("模型 %s 的绑定没有落库: %v", m.ID, err)
		}
		if !b.Enabled {
			t.Fatalf("模型 %s 的绑定应已启用", m.ID)
		}
	}
}
