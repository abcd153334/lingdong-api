package modelcfg

import (
	"strings"
	"testing"

	"lingdong-api/internal/model"
)

// TestNormalizeBindingsAutoDLWorkflowID 守 AutoDL 绑定保存期的 workflow ID 校验：
// 非法字符集必须在保存时拒绝（否则运行期才拼 URL 报配置错）；空值、旧哨兵、合法 ID 通过。
func TestNormalizeBindingsAutoDLWorkflowID(t *testing.T) {
	gdb := withCfgDB(t)
	seedVendorChannel(t, gdb)
	ch := &model.Channel{
		Name: "AutoDL 渠道", AdapterID: "autodl", BaseURL: "https://api.autodl.art",
		Status: model.ChannelStatusEnabled, MultiKeyMode: "random",
		Weight: 1, Priority: 1, RPMLimit: 60, MaxConcurrency: 10,
	}
	if err := gdb.Create(ch).Error; err != nil {
		t.Fatalf("创建 AutoDL 渠道失败: %v", err)
	}

	for _, v := range []string{"bad id", "a/b", strings.Repeat("x", 65)} {
		_, err := NormalizeBindings(gdb, "video", []Binding{{
			ChannelID: ch.ID, UpstreamModel: v, Weight: 1, Priority: 1, Enabled: true,
		}})
		if err == nil || !strings.Contains(err.Error(), "工作流 ID") {
			t.Fatalf("%q 应被保存期校验拒绝，实际 %v", v, err)
		}
	}
	for _, v := range []string{"", "autodl-video", "my_workflow-1"} {
		out, err := NormalizeBindings(gdb, "video", []Binding{{
			ChannelID: ch.ID, UpstreamModel: v, Weight: 1, Priority: 1, Enabled: true,
		}})
		if err != nil {
			t.Fatalf("%q 应通过保存期校验，实际 %v", v, err)
		}
		if out[0].UpstreamModel != v {
			t.Fatalf("%q 应原样保留，实际 %q", v, out[0].UpstreamModel)
		}
	}
}
