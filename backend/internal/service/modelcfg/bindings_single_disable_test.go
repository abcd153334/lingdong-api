package modelcfg

import (
	"strings"
	"testing"

	"lingdong-api/internal/model"
)

// TestSetBindingEnabledRejectsLastUsable 锁住 AI 停用绑定的入口。
//
// `SetBindingEnabledTx` 是 AI 提案 OpDisable 的唯一落点。它以前只做 UPDATE，
// 不做任何校验 —— 于是 AI 可以把一个在售模型的最后一条启用绑定停掉，
// 模型 enabled 仍为 true、目录消失、管理台显示"已启用"。
// 人工路径（UpsertBindingTx）一直有这条保护，两条入口不能给不同答案。
func TestSetBindingEnabledRejectsLastUsable(t *testing.T) {
	gdb := withCfgDB(t)
	m := mkModel(t, gdb, "m-last", true)
	chID := mkChannel(t, gdb, "c1", "openai", 1)
	if err := DiffBindingsTx(gdb, "m-last", []Binding{
		{ChannelID: chID, Weight: 1, Priority: 1, Enabled: true},
	}); err != nil {
		t.Fatalf("种绑定失败: %v", err)
	}

	// 在售模型的唯一可用绑定：必须拒绝。
	err := SetBindingEnabledTx(gdb, "m-last", chID, false)
	if err == nil {
		t.Fatal("在售模型的最后一条可用绑定不该被停用")
	}
	if !strings.Contains(err.Error(), "至少保留一条") {
		t.Fatalf("文案应指向「至少保留一条」，实际 %v", err)
	}
	var b model.ModelBinding
	if err := gdb.Where("model_id = ? AND channel_id = ?", "m-last", chID).Take(&b).Error; err != nil {
		t.Fatalf("读取绑定失败: %v", err)
	}
	if !b.Enabled {
		t.Fatal("被拒绝后绑定必须保持启用")
	}

	// 模型已停用：零可用是合法状态，必须放行（与人工路径的规则 ⑥ 一致）。
	if err := gdb.Model(&model.Model{}).Where("id = ?", "m-last").Update("enabled", false).Error; err != nil {
		t.Fatalf("停用模型失败: %v", err)
	}
	if err := SetBindingEnabledTx(gdb, "m-last", chID, false); err != nil {
		t.Fatalf("模型已停用时应允许停用绑定，实际 %v", err)
	}
	if err := gdb.Where("model_id = ? AND channel_id = ?", "m-last", chID).Take(&b).Error; err != nil {
		t.Fatalf("读取绑定失败: %v", err)
	}
	if b.Enabled {
		t.Fatal("停用模型后绑定应已停用")
	}
	_ = m
}
