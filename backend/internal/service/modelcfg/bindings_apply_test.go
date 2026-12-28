package modelcfg

import (
	"strings"
	"testing"

	"lingdong-api/internal/model"
)

// TestApplyBindingsTxDiffPreservesRowIdentity 守 D4 的钉子：差量落库不重建未变化行。
//
// 改造前 ReplaceBindingsTx 硬删重建，created_at 与自增 id 全变，任何基于行身份的
// CAS 立即失效。ApplyBindingsTx 必须做到：未变化的行一个字节都不动（含 id/created_at）。
func TestApplyBindingsTxDiffPreservesRowIdentity(t *testing.T) {
	gdb := withCfgDB(t)
	m := mkModel(t, gdb, "m-diff", true)
	chA := mkChannel(t, gdb, "cA", "openai", 1)
	chB := mkChannel(t, gdb, "cB", "openai", 1)

	// 先落一条绑定 A，作为"存量行"。
	if err := DiffBindingsTx(gdb, m.ID, []Binding{{ChannelID: chA, UpstreamModel: "u", Weight: 1, Priority: 1, Enabled: true}}); err != nil {
		t.Fatalf("种子绑定失败: %v", err)
	}
	var before model.ModelBinding
	if err := gdb.Where("model_id = ? AND channel_id = ?", m.ID, chA).Take(&before).Error; err != nil {
		t.Fatalf("读取初始行失败: %v", err)
	}
	beforeID := before.ID
	beforeCreated := before.CreatedAt

	// 换渠道：保留 A（改权重）、新增 B。A 的权重变化 → 只有 A 的权重被 UPDATE，
	// 但 id/created_at 必须保持不变。
	out, notes, err := ApplyBindingsTx(gdb, m, m.Version, []Binding{
		{ChannelID: chA, UpstreamModel: "u", Weight: 5, Priority: 1, Enabled: true},
		{ChannelID: chB, UpstreamModel: "", Weight: 1, Priority: 1, Enabled: true},
	})
	if err != nil {
		t.Fatalf("ApplyBindingsTx 失败: %v", err)
	}
	if len(out) != 2 {
		t.Fatalf("应返回 2 条绑定，实际 %d", len(out))
	}
	if notes == nil {
		t.Fatal("notes 不能是 nil（前端取 .length）")
	}

	var afterA model.ModelBinding
	if err := gdb.Where("model_id = ? AND channel_id = ?", m.ID, chA).Take(&afterA).Error; err != nil {
		t.Fatalf("读取 A 行失败: %v", err)
	}
	if afterA.ID != beforeID {
		t.Fatalf("未变化行的自增 id 变了：%d → %d（差量落库退化成硬删重建）", beforeID, afterA.ID)
	}
	if !afterA.CreatedAt.Equal(beforeCreated) {
		t.Fatalf("未变化行的 created_at 变了：%v → %v", beforeCreated, afterA.CreatedAt)
	}
	if afterA.Weight != 5 {
		t.Fatalf("A 的权重应更新为 5，实际 %d", afterA.Weight)
	}
}

// TestApplyBindingsTxCAS 守 CAS：版本不匹配 → 409（ErrVersionConflict）。
func TestApplyBindingsTxCAS(t *testing.T) {
	gdb := withCfgDB(t)
	m := mkModel(t, gdb, "m-cas", true)
	chA := mkChannel(t, gdb, "cA", "openai", 1)

	if err := DiffBindingsTx(gdb, m.ID, []Binding{{ChannelID: chA, UpstreamModel: "u", Weight: 1, Priority: 1, Enabled: true}}); err != nil {
		t.Fatalf("种子绑定失败: %v", err)
	}
	// 用过期版本（-1）提交 → 必须 ErrVersionConflict。
	if _, _, err := ApplyBindingsTx(gdb, m, m.Version-1, []Binding{
		{ChannelID: chA, UpstreamModel: "u", Weight: 1, Priority: 1, Enabled: true},
	}); err == nil || !strings.Contains(err.Error(), ErrVersionConflict.Error()) {
		t.Fatalf("过期版本应报 ErrVersionConflict，实际 %v", err)
	}
}

// TestApplyBindingsTxClearsAndAutoDisablesOnSale 守在售模型清空全部绑定时自动停用（同一 CAS 落库）。
func TestApplyBindingsTxClearsAndAutoDisablesOnSale(t *testing.T) {
	gdb := withCfgDB(t)
	m := mkModel(t, gdb, "m-onsale2", true)
	chA := mkChannel(t, gdb, "cA", "openai", 1)

	if err := DiffBindingsTx(gdb, m.ID, []Binding{{ChannelID: chA, UpstreamModel: "u", Weight: 1, Priority: 1, Enabled: true}}); err != nil {
		t.Fatalf("种子绑定失败: %v", err)
	}
	// 在售模型清空 → 允许，但必须同时把模型停用并推进版本（防止目录仍显示在售却无可用绑定）。
	if _, _, err := ApplyBindingsTx(gdb, m, m.Version, nil); err != nil {
		t.Fatalf("清空绑定应放行并自动停用，实际 %v", err)
	}
	var after model.Model
	if err := gdb.Where("id = ?", m.ID).Take(&after).Error; err != nil {
		t.Fatalf("读取模型失败: %v", err)
	}
	if after.Enabled {
		t.Fatal("清空全部绑定后模型应自动停用")
	}
	if after.Version != m.Version+1 {
		t.Fatalf("版本应推进 1（%d → %d），实际 %d", m.Version, m.Version+1, after.Version)
	}
	var n int64
	if err := gdb.Model(&model.ModelBinding{}).Where("model_id = ?", m.ID).Count(&n).Error; err != nil {
		t.Fatalf("计数失败: %v", err)
	}
	if n != 0 {
		t.Fatalf("清空后应无绑定，实际 %d 条", n)
	}
}
