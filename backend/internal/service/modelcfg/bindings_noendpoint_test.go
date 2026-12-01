package modelcfg

import (
	"testing"

	"lingdong-api/internal/model"
)

// TestModelWithoutEndpointsCanBeBoundAndEnabled 复现并钉住「管理台建模型 → 保存绑定 → 启用」。
//
// 背景（真实故障）：管理台的模型表单**没有端点项**，所以运营建的模型 `endpoints` 恒为 NULL。
// 绑定保存曾经要求「模型必须声明端点」，于是这类模型的绑定抽屉永远 400
// （文案指向一个界面上改不了的字段），新建模型勾了绑定也直接失败。
//
// 根因不是文案，是**同一份数据被两种语义解释**：
//   - 运行期 relay/modality.go 的 modalityAllows：空声明 → 按模态兜底（能用）；
//   - 提案层 schema：留空则按模态派生（能用）；
//   - 只有绑定校验把空声明判死。
//
// 端点声明的真正语义是**增量承诺**（在模态默认之外还支持什么），空 = 不加承诺。
// 所以这里守三件事：建模型能带绑定、绑定能重存、能停再能启。
func TestModelWithoutEndpointsCanBeBoundAndEnabled(t *testing.T) {
	gdb := withCfgDB(t)
	ch := seedVendorChannel(t, gdb)

	in := Input{
		ID: "m-noep", DisplayName: sp("无端点模型"), Vendor: "v1", Modality: "chat",
		BillingMode: model.BillingModeTokens, BillingModeSet: true,
		Prices: model.Prices{Input: i64p(1)},
	}
	m, err := CreateTx(gdb, in, []Binding{{ChannelID: ch.ID, Weight: 10, Priority: 1, Enabled: true}})
	if err != nil {
		t.Fatalf("未声明端点的模型必须能带着绑定创建（表单没有端点项），实际：%v", err)
	}
	if len(decodeStrings(m.Endpoints)) != 0 {
		t.Fatalf("没有端点声明时不能被凭空补上端点，实际 %s", string(m.Endpoints))
	}

	// 绑定抽屉走的是整体替换（UpsertBindingTx → NormalizeReplace）。
	if _, _, err := NormalizeReplace(gdb, m, []Binding{
		{ChannelID: ch.ID, Weight: 10, Priority: 2, Enabled: true},
	}); err != nil {
		t.Fatalf("未声明端点的模型必须能重存绑定，实际：%v", err)
	}

	if err := SetEnabledTx(gdb, m.ID, false); err != nil {
		t.Fatalf("下架不该被端点声明挡住，实际：%v", err)
	}
	if err := SetEnabledTx(gdb, m.ID, true); err != nil {
		t.Fatalf("再上架不该被端点声明挡住，实际：%v", err)
	}
}
