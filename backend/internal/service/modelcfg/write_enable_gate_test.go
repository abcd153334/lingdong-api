package modelcfg

import (
	"errors"
	"testing"

	"lingdong-api/internal/model"
)

// TestUpdateTxEnableRequiresUsableBinding 守住 PUT / AI apply 的启用闸门：
// 停用模型被改成启用时，必须至少有一条「启用绑定 + 启用渠道」。
func TestUpdateTxEnableRequiresUsableBinding(t *testing.T) {
	gdb := withCfgDB(t)
	m := mkModel(t, gdb, "m-enable-gate", false)
	if err := gdb.Model(&model.Model{}).Where("id = ?", m.ID).
		Update("price_input", 1_000_000).Error; err != nil {
		t.Fatalf("补价格失败: %v", err)
	}

	on := true
	if _, err := UpdateTx(gdb, Input{ID: m.ID, Enabled: &on}, 0); !errors.Is(err, ErrNoUsableBinding) {
		t.Fatalf("零可用绑定启用应返回 ErrNoUsableBinding，实际 %v", err)
	}

	ch := mkChannel(t, gdb, "c-enable-gate", "openai", 1)
	if err := DiffBindingsTx(gdb, m.ID, []Binding{{
		ChannelID: ch, UpstreamModel: "u", Weight: 1, Priority: 1, Enabled: true,
	}}); err != nil {
		t.Fatalf("造可用绑定失败: %v", err)
	}
	if _, err := UpdateTx(gdb, Input{ID: m.ID, Enabled: &on}, 0); err != nil {
		t.Fatalf("有可用绑定时启用应通过，实际 %v", err)
	}
	var got model.Model
	if err := gdb.Select("enabled").Where("id = ?", m.ID).First(&got).Error; err != nil {
		t.Fatalf("读取模型失败: %v", err)
	}
	if !got.Enabled {
		t.Fatal("模型应已启用")
	}
}

// TestUpdateTxEnableRejectsUnpriced 守住未定价草稿不能借 PUT 上架。
func TestUpdateTxEnableRejectsUnpriced(t *testing.T) {
	gdb := withCfgDB(t)
	m := mkModel(t, gdb, "m-unpriced-gate", false)

	on := true
	_, err := UpdateTx(gdb, Input{ID: m.ID, Enabled: &on}, 0)
	if !errors.Is(err, ErrPriceMissing) {
		t.Fatalf("未定价模型启用应返回 ErrPriceMissing，实际 %v", err)
	}
}
