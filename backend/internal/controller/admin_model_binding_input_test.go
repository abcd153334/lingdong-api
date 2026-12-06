package controller

import "testing"

// 人工路径的唯一归一点：无论 DTO 里 enabled 传什么（不传 / true / false），
// 落库的 Binding 都必须是 enabled=true。
//
// 这是"勾选即绑定且启用"的后端保障，也是 C2 修复的关键：归一放在 controller，
// 而不是 NormalizeReplace —— 后者还被 AI 提案的 OpDisable 复用，在那里强制
// true 会让"最后一条绑定"保护失效。
func TestApplyBindingInputToModelBindingForcesEnabled(t *testing.T) {
	yes, no := true, false
	cases := []struct {
		name string
		in   applyBindingInput
	}{
		{"漏传 enabled", applyBindingInput{ChannelID: 7, UpstreamModel: "up", Weight: 3, Priority: 2}},
		{"显式 true", applyBindingInput{ChannelID: 7, UpstreamModel: "up", Weight: 3, Priority: 2, Enabled: &yes}},
		{"旧前端显式 false", applyBindingInput{ChannelID: 7, UpstreamModel: "up", Weight: 3, Priority: 2, Enabled: &no}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.in.toModelBinding()
			if !got.Enabled {
				t.Fatal("人工提交必须归一成启用")
			}
			if got.ChannelID != 7 || got.UpstreamModel != "up" || got.Weight != 3 || got.Priority != 2 {
				t.Fatalf("归一不应改动其它字段: %+v", got)
			}
		})
	}
}
