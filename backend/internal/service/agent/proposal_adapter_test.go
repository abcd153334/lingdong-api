package agent

import (
	"encoding/json"
	"testing"

	"lingdong-api/internal/model"
)

// TestBuildReversePlanKeepsBindingAdapter 守住回滚的协议选择：
// 快照里的绑定适配器必须在反向提案里原样带回，否则显式 OpenAI 兜底会被
// ResolveBindingAdapter 重新解析成渠道原生，界面却显示“回滚成功”。
func TestBuildReversePlanKeepsBindingAdapter(t *testing.T) {
	rows, err := json.Marshal([]model.ModelBinding{{
		ModelID: "m", ChannelID: 7, AdapterID: "openai",
		UpstreamModel: "u", Weight: 2, Priority: 1, Enabled: true,
	}})
	if err != nil {
		t.Fatalf("序列化快照失败: %v", err)
	}
	snap := newSnapshot()
	snap.Bindings["m"] = rows

	rev, err := buildReversePlan(&Plan{
		Summary: "改绑定",
		Operations: []Operation{{
			Op: OpReplace, Entity: EntityModelBindings, Key: "m",
		}},
	}, snap)
	if err != nil {
		t.Fatalf("生成反向提案失败: %v", err)
	}
	if len(rev.Operations) != 1 {
		t.Fatalf("应生成 1 条反向操作，实际 %d", len(rev.Operations))
	}
	var data BindingData
	if err := json.Unmarshal(rev.Operations[0].Data, &data); err != nil {
		t.Fatalf("解析反向绑定数据失败: %v", err)
	}
	if len(data.Bindings) != 1 || data.Bindings[0].AdapterID != "openai" {
		t.Fatalf("回滚必须保留 adapter_id=openai，实际 %+v", data.Bindings)
	}
}
